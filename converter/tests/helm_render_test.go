package converter_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/meshery/meshkit/converter"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"
)

// Text that looks like a Helm template must come back unchanged when the
// exported chart is rendered.
func TestHelmConverter_KeepsTemplateLikeText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	testCases := []struct {
		name string
		text string
	}{
		{"plain text", "hello world"},
		{"prometheus alert", `{{ $labels.device }} has {{ printf "%.2f" $value }}% left`},
		{"argo workflow parameter", "{{inputs.parameters.message}}"},
		{"values reference", "line {{ .Values.x }} end"},
		{"release name", "{{ .Release.Name }}"},
		{"template comment", "a {{/* note */}} b"},
		{"trim markers", "a  {{- .x -}}  b"},
		{"already escaped", `{{ "{{" }} x }}`},
		{"more than two braces", "{{{ a }}} {{{{ b }}}} {{{{{ c"},
		{"unclosed braces", "a {{ b"},
		{"closing braces only", "a }} b"},
		{"several lines", "one {{ .a }}\n  two {{ .b }}\n\n{{- end }}\n"},
		{"CRLF lines", "one {{ .a }}\r\n  two {{ .b }}\r\n"},
		{"quotes and backslashes", "'{{ .a }}' \"{{ .b }}\" \\{{ `c` }}\t"},
		{"long line", strings.Repeat("some words {{ .x }} ", 30)},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			design, err := json.Marshal(map[string]any{
				"name":    "demo",
				"version": "0.0.1",
				"components": []any{map[string]any{
					"displayName": "cm",
					"component":   map[string]any{"kind": "ConfigMap", "version": "v1"},
					"configuration": map[string]any{
						"metadata": map[string]any{"annotations": map[string]any{"note": tc.text}},
						"data":     map[string]any{"text": tc.text, "key " + tc.text: "value"},
					},
				}},
			})
			if err != nil {
				t.Fatalf("failed to build the design: %v", err)
			}

			rendered := renderExportedChart(t, string(design))
			if len(rendered) != 1 {
				t.Fatalf("got %d documents, want 1", len(rendered))
			}
			got := rendered[0]

			if got.Metadata.Annotations["note"] != tc.text {
				t.Errorf("annotation = %q, want %q", got.Metadata.Annotations["note"], tc.text)
			}
			if got.Data["text"] != tc.text {
				t.Errorf("value = %q, want %q", got.Data["text"], tc.text)
			}
			if got.Data["key "+tc.text] != "value" {
				t.Errorf("key %q is missing, got %q", "key "+tc.text, got.Data)
			}
		})
	}
}

// With more than one component the manifest holds several documents, and the
// separators between them must survive too.
func TestHelmConverter_KeepsTemplateLikeTextInEveryDocument(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	want := map[string]string{
		"first":  "{{ $labels.device }} is full",
		"second": "{{ .Values.x }}\n---\n{{- end }}",
	}

	var components []any
	for _, name := range []string{"first", "second"} {
		components = append(components, map[string]any{
			"displayName":   name,
			"component":     map[string]any{"kind": "ConfigMap", "version": "v1"},
			"configuration": map[string]any{"data": map[string]any{"text": want[name]}},
		})
	}
	design, err := json.Marshal(map[string]any{
		"name":       "demo",
		"version":    "0.0.1",
		"components": components,
	})
	if err != nil {
		t.Fatalf("failed to build the design: %v", err)
	}

	rendered := renderExportedChart(t, string(design))
	if len(rendered) != len(want) {
		t.Fatalf("got %d documents, want %d", len(rendered), len(want))
	}

	got := map[string]string{}
	for _, configMap := range rendered {
		got[configMap.Metadata.Name] = configMap.Data["text"]
	}
	for name, text := range want {
		if got[name] != text {
			t.Errorf("%s = %q, want %q", name, got[name], text)
		}
	}
}

func TestHelmConverter_SplitsManifestAfterEscapingTemplateText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	// Both documents fit in one file before escaping. There are enough Helm
	// expressions to put the written template over the limit if left unsplit.
	limit := int(loader.MaxDecompressedFileSize)
	sizeEach := limit/2 - 4096
	expressions := strings.Repeat("{{ .Release.Name }}", 1024)
	payload := strings.Repeat("x", sizeEach-len(expressions)) + expressions
	design := strings.ReplaceAll(largeDesign(2, sizeEach), strings.Repeat("x", sizeEach), strconv.Quote(payload))
	manifest, err := (&converter.K8sConverter{}).Convert(design)
	if err != nil {
		t.Fatalf("failed to export the unescaped manifest: %v", err)
	}
	if len(manifest) >= limit {
		t.Fatalf("the unescaped manifest must be under the limit, got %d bytes (limit %d)", len(manifest), limit)
	}

	rendered := renderExportedChart(t, design)
	if len(rendered) != 2 {
		t.Fatalf("got %d documents, want 2", len(rendered))
	}
	got := make(map[string]string, len(rendered))
	for _, configMap := range rendered {
		got[configMap.Metadata.Name] = configMap.Data["blob"]
	}
	for _, name := range []string{"cm-0", "cm-1"} {
		if got[name] != payload {
			t.Errorf("%s rendered with changed data (got %d bytes, want %d)", name, len(got[name]), len(payload))
		}
	}
}

type renderedConfigMap struct {
	Metadata struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// renderExportedChart exports the design as a Helm chart and renders it the way
// `helm template` does. It returns one ConfigMap per document.
func renderExportedChart(t *testing.T, design string) []renderedConfigMap {
	t.Helper()

	chartData, err := (&converter.HelmConverter{}).Convert(design)
	if err != nil {
		t.Fatalf("failed to export the design: %v", err)
	}
	chart, err := loader.LoadArchive(strings.NewReader(chartData))
	if err != nil {
		t.Fatalf("failed to load the exported chart: %v", err)
	}

	install := action.NewInstall(new(action.Configuration))
	install.ReleaseName = "demo"
	install.Namespace = "default"
	install.DryRun = true
	install.ClientOnly = true
	release, err := install.Run(chart, nil)
	if err != nil {
		t.Fatalf("failed to render the exported chart: %v", err)
	}

	var rendered []renderedConfigMap
	for _, document := range strings.Split(release.Manifest, "\n---\n") {
		var configMap renderedConfigMap
		if err := yaml.Unmarshal([]byte(document), &configMap); err != nil {
			t.Fatalf("rendered manifest is not valid YAML: %v", err)
		}
		rendered = append(rendered, configMap)
	}
	return rendered
}
