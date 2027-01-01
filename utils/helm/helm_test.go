package helm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"go.yaml.in/yaml/v3"
	"helm.sh/helm/v3/pkg/chart"
)

// A manifest that is not part of a Helm chart is read and written back as
// YAML; a text that starts with a line break keeps it (meshery/meshkit
// issue 1320), and one that starts with a tab still reads back.
func TestConvertToK8sManifest_KeepsLeadingNewline(t *testing.T) {
	const manifest = `apiVersion: v1
kind: ConfigMap
metadata:
  name: scripts
  labels:
    app: demo
data:
  start.sh: "\n#!/bin/sh\necho ready\n"
  banner: |2

    Welcome
  empty-first-line: "\n"
  recipe: "\tgo build ./...\n\tgo test ./...\n"
`
	path := filepath.Join(t.TempDir(), "configmap.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var out bytes.Buffer
	if err := ConvertToK8sManifest(path, "", &out); err != nil {
		t.Fatalf("ConvertToK8sManifest: %v", err)
	}

	type configMap struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name   string            `yaml:"name"`
			Labels map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
		Data map[string]string `yaml:"data"`
	}
	var docs []configMap
	dec := yaml.NewDecoder(&out)
	for {
		var doc configMap
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("output is not valid YAML: %v\n%s", err, out.String())
		}
		if doc.Kind != "" {
			docs = append(docs, doc)
		}
	}
	if len(docs) != 1 {
		t.Fatalf("got %d manifests, want 1", len(docs))
	}
	got := docs[0]
	if got.Kind != "ConfigMap" || got.Metadata.Name != "scripts" || got.Metadata.Labels["app"] != "demo" {
		t.Errorf("manifest = %+v, want the ConfigMap scripts labelled app: demo", got)
	}
	want := map[string]string{
		"start.sh":         "\n#!/bin/sh\necho ready\n",
		"banner":           "\nWelcome\n",
		"empty-first-line": "\n",
		"recipe":           "\tgo build ./...\n\tgo test ./...\n",
	}
	for key, text := range want {
		if got.Data[key] != text {
			t.Errorf("data[%s] = %q, want %q", key, got.Data[key], text)
		}
	}
}

// A text in a list that spans lines and starts with a line break or a space
// reads back as written. At yaml.Marshal's indent of 4 the emitter gives such
// a list item an indentation indicator its lines do not follow, so the
// manifest came out unreadable.
func TestConvertToK8sManifest_KeepsListTexts(t *testing.T) {
	const manifest = `apiVersion: v1
kind: Pod
metadata:
  name: worker
spec:
  containers:
  - name: worker
    image: busybox
    command: ["/bin/sh", "-c", "\nset -e\nexec worker\n"]
    args: ["  --verbose\n--once\n"]
    env:
    - name: BANNER
      value: "\nWelcome\n"
`
	path := filepath.Join(t.TempDir(), "pod.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var out bytes.Buffer
	if err := ConvertToK8sManifest(path, "", &out); err != nil {
		t.Fatalf("ConvertToK8sManifest: %v", err)
	}

	type pod struct {
		Kind string `yaml:"kind"`
		Spec struct {
			Containers []struct {
				Command []string `yaml:"command"`
				Args    []string `yaml:"args"`
				Env     []struct {
					Name  string `yaml:"name"`
					Value string `yaml:"value"`
				} `yaml:"env"`
			} `yaml:"containers"`
		} `yaml:"spec"`
	}
	var docs []pod
	dec := yaml.NewDecoder(&out)
	for {
		var doc pod
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("output is not valid YAML: %v\n%s", err, out.String())
		}
		if doc.Kind != "" {
			docs = append(docs, doc)
		}
	}
	if len(docs) != 1 || len(docs[0].Spec.Containers) != 1 {
		t.Fatalf("got %d manifests, want 1 Pod with 1 container; output:\n%s", len(docs), out.String())
	}
	c := docs[0].Spec.Containers[0]
	if want := []string{"/bin/sh", "-c", "\nset -e\nexec worker\n"}; !slices.Equal(c.Command, want) {
		t.Errorf("command = %q, want %q", c.Command, want)
	}
	if want := []string{"  --verbose\n--once\n"}; !slices.Equal(c.Args, want) {
		t.Errorf("args = %q, want %q", c.Args, want)
	}
	if len(c.Env) != 1 || c.Env[0].Value != "\nWelcome\n" {
		t.Errorf("env = %+v, want BANNER = %q", c.Env, "\nWelcome\n")
	}
}

// chartWithKubeVersion returns a chart whose only template prints the
// Kubernetes version it is rendered for.
func chartWithKubeVersion(constraint string) *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "0.1.0", KubeVersion: constraint},
		Templates: []*chart.File{{
			Name: "templates/pdb.yaml",
			Data: []byte(`apiVersion: {{ if semverCompare ">=1.21-0" .Capabilities.KubeVersion.Version }}policy/v1{{ else }}policy/v1beta1{{ end }}
kind: PodDisruptionBudget
metadata:
  name: demo
  annotations:
    version: {{ .Capabilities.KubeVersion.Version | quote }}
    major: {{ .Capabilities.KubeVersion.Major | quote }}
    minor: {{ .Capabilities.KubeVersion.Minor | quote }}
`),
		}},
	}
}

func TestDryRunHelmChartKubeVersion(t *testing.T) {
	tests := []struct {
		name       string
		constraint string
		requested  string
		want       []string
	}{
		{name: "no constraint renders current APIs", want: []string{"apiVersion: policy/v1\n"}},
		{name: "lower bound is not the target version", constraint: ">=1.16.0-0", want: []string{"apiVersion: policy/v1\n"}},
		{name: "caret lower bound is not the target version", constraint: "^1.8.0-0", want: []string{"apiVersion: policy/v1\n"}},
		{name: "exclusive upper bound still renders", constraint: "< 1.22.0-0", want: []string{`version: "v1.21.0"`, `minor: "21"`}},
		{name: "range uses a version inside it", constraint: ">=1.19.0-0 <1.21.0-0", want: []string{`version: "v1.20.0"`, "policy/v1beta1"}},
		{name: "lower bound without a patch", constraint: ">=1.35", requested: "v1.34.0", want: []string{`version: "v1.35.0"`, `minor: "35"`}},
		{name: "lower bound without a patch with prerelease suffix", constraint: ">=1.35-0", requested: "v1.34.0", want: []string{`version: "v1.35.0"`, `minor: "35"`}},
		{name: "tilde range without a patch", constraint: "~1.35", want: []string{`version: "v1.35.0"`, `minor: "35"`}},
		{name: "wildcard patch", constraint: "1.35.x", want: []string{`version: "v1.35.0"`, `minor: "35"`}},
		{name: "exclusive lower bound without a patch", constraint: ">1.34", requested: "v1.34.0", want: []string{`version: "v1.35.0"`}},
		{name: "exclusive lower bound newer than the default without a patch", constraint: ">1.35", requested: "v1.34.0", want: []string{`version: "v1.36.0"`}},
		{name: "exclusive lower bound above the requested version", constraint: ">1.29", requested: "v1.28.0", want: []string{`version: "v1.30.0"`}},
		{name: "exact patch version", constraint: "1.24.3", want: []string{`version: "v1.24.3"`, `minor: "24"`}},
		{name: "exact prerelease", constraint: "1.31.0-rc.1", want: []string{`version: "v1.31.0-rc.1"`, `major: "1"`, `minor: "31"`}},
		{name: "exact prerelease with prefix", constraint: "v1.31.0-rc.1", want: []string{`version: "v1.31.0-rc.1"`, `major: "1"`, `minor: "31"`}},
		{name: "chart newer than the default", constraint: ">=1.99.0-0", want: []string{`version: "v1.99.0"`}},
		{name: "requested version is used", constraint: ">=1.16.0-0", requested: "v1.27.4", want: []string{`version: "v1.27.4"`, `minor: "27"`}},
		{name: "requested version with a vendor suffix", constraint: ">=1.16.0", requested: "v1.27.4-eks-123", want: []string{`version: "v1.27.4"`}},
		{name: "requested version the chart rejects", constraint: "<1.25.0-0", requested: "v1.27.4", want: []string{`version: "v1.24.0"`}},
		{name: "large allowed request wins", constraint: ">=1.25.0", requested: "v1.300.4", want: []string{`version: "v1.300.4"`}},
		{name: "large rejected request reaches older releases", constraint: "<1.25.0", requested: "v1.300.0", want: []string{`version: "v1.24.0"`, `minor: "24"`}},
		{name: "fallback search skips oversized minors", constraint: "<1.290.0", requested: "v1.300.0", want: []string{`version: "v1.255.0"`}},
		{name: "named patch is newer than an allowed older minor", constraint: "<1.21.0 || 1.30.5", want: []string{`version: "v1.30.5"`, `minor: "30"`, "apiVersion: policy/v1\n"}},
		{name: "named patch is found anywhere in the constraint", constraint: "1.30.5 || <1.21.0", want: []string{`version: "v1.30.5"`}},
		{name: "range inside one minor", constraint: ">=1.24.3 <1.25.0", want: []string{`version: "v1.24.3"`}},
		{name: "range inside one minor rejects its upper bound", constraint: ">=1.30.5 <1.31.0", want: []string{`version: "v1.30.5"`, `minor: "30"`}},
		{name: "range inside one minor excludes its lower bound", constraint: ">1.24.3 <1.25.0", want: []string{`version: "v1.24.4"`, `minor: "24"`}},
		{name: "range skips an excluded patch", constraint: ">1.24.3 !=1.24.4 <1.25.0", want: []string{`version: "v1.24.5"`}},
		{name: "excluded lower bound newer than the default", constraint: ">1.99.3", want: []string{`version: "v1.99.4"`}},
		{name: "unnamed release is preferred over a named prerelease", constraint: ">1.24.3 <=1.25.0-0", want: []string{`version: "v1.24.4"`}},
		{name: "unnamed patch is not preferred over a named version", constraint: "~1.24.3", want: []string{`version: "v1.24.3"`}},
		{name: "bounded range newer than the default", constraint: ">=1.99.0 <1.101.0", want: []string{`version: "v1.99.0"`}},
		{name: "release is preferred over a newer prerelease", constraint: "<=1.33.0-0", want: []string{`version: "v1.32.0"`}},
		{name: "named version newer than the request is not preferred", constraint: "<1.25.0 || 1.30.5", requested: "v1.28.0", want: []string{`version: "v1.24.0"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DryRunHelmChart(chartWithKubeVersion(tt.constraint), tt.requested)
			if err != nil {
				t.Fatalf("DryRunHelmChart() error = %v", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(string(got), want) {
					t.Errorf("manifest does not contain %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestDryRunHelmChartNoUsableKubeVersion(t *testing.T) {
	for _, constraint := range []string{">=1.30.0 <1.30.0", ">1.24.3 <1.24.4"} {
		if _, err := DryRunHelmChart(chartWithKubeVersion(constraint), ""); err == nil {
			t.Errorf("expected an error for %q, which no version satisfies", constraint)
		}
	}
	if _, err := DryRunHelmChart(chartWithKubeVersion(""), "not-a-version"); err == nil {
		t.Error("expected an error for an invalid requested version")
	}
}

func TestKubeVersionOfClientGo(t *testing.T) {
	for version, want := range map[string]string{
		"v0.31.2":                            "v1.31.0",
		"v0.31.2-fork.1":                     "v1.31.0",
		"v0.0.0-20240101000000-abcdefabcdef": fallbackKubeVersion,
		"v11.0.0+incompatible":               fallbackKubeVersion,
		"":                                   fallbackKubeVersion,
	} {
		if got := kubeVersionOfClientGo(version); got != want {
			t.Errorf("kubeVersionOfClientGo(%q) = %q, want %q", version, got, want)
		}
	}
}

func writeTestChart(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	chartYAML := "apiVersion: v2\nname: demo\nversion: 0.1.0\n"
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte(chartYAML), 0o600); err != nil {
		t.Fatalf("write Chart.yaml: %v", err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return dir
}

func TestLoadHelmChart_SkipsInvalidCRDTemplate(t *testing.T) {
	const validCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    kind: Widget
    plural: widgets
  scope: Namespaced
  versions:
  - name: v1
    served: true
    storage: true
`
	tests := []struct {
		name       string
		badFile    string
		badContent string
	}{
		{
			name:    "multiline helm action listed first",
			badFile: "crds/abad.yaml",
			badContent: `{{- if .Values.crds.enabled
  (not .Values.crds.external) }}
` + validCRD + `{{- end }}
`,
		},
		{
			name:    "multiline helm comment at top",
			badFile: "crds/abad.yaml",
			badContent: `{{- /*
  multiline comment
*/ -}}
` + validCRD,
		},
		{
			name:    "with block around list item under versions",
			badFile: "templates/zbad.yaml",
			badContent: `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: bads.example.com
spec:
  group: example.com
  versions:
  - name: v1
    served: true
  {{- with .Values.extraVersion }}
    - name: v2
      served: true
  {{- end }}
`,
		},
		{
			name:       "non-mapping top-level YAML document",
			badFile:    "crds/abad.yaml",
			badContent: "- kind: CustomResourceDefinition\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chartDir := writeTestChart(t, map[string]string{
				tt.badFile:         tt.badContent,
				"crds/widget.yaml": validCRD,
			})

			var logBuf bytes.Buffer
			origOut := logrus.StandardLogger().Out
			logrus.SetOutput(&logBuf)
			t.Cleanup(func() { logrus.SetOutput(origOut) })

			var out bytes.Buffer
			if err := LoadHelmChart(chartDir, &out, true, ""); err != nil {
				t.Fatalf("LoadHelmChart() unexpected error: %v", err)
			}

			var docs []map[string]any
			dec := yaml.NewDecoder(bytes.NewReader(out.Bytes()))
			for {
				var doc map[string]any
				err := dec.Decode(&doc)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("output contains invalid YAML: %v\n%s", err, out.String())
				}
				if len(doc) > 0 {
					docs = append(docs, doc)
				}
			}

			if len(docs) != 1 {
				t.Fatalf("got %d valid CRD docs, want 1\noutput:\n%s", len(docs), out.String())
			}
			meta, _ := docs[0]["metadata"].(map[string]any)
			if meta["name"] != "widgets.example.com" {
				t.Errorf("got CRD %q, want %q", meta["name"], "widgets.example.com")
			}
			if !strings.Contains(logBuf.String(), filepath.Base(tt.badFile)) {
				t.Errorf("expected warning log mentioning %q, got %q", filepath.Base(tt.badFile), logBuf.String())
			}
		})
	}
}

func TestLoadHelmChart_KeepsValidMultiDocumentCRD(t *testing.T) {
	const multiCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: firsts.example.com
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: seconds.example.com
`
	chartDir := writeTestChart(t, map[string]string{
		"crds/multi.yaml": multiCRD,
	})

	var out bytes.Buffer
	if err := LoadHelmChart(chartDir, &out, true, ""); err != nil {
		t.Fatalf("LoadHelmChart() unexpected error: %v", err)
	}

	var names []string
	dec := yaml.NewDecoder(bytes.NewReader(out.Bytes()))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("output contains invalid YAML: %v\n%s", err, out.String())
		}
		if meta, ok := doc["metadata"].(map[string]any); ok {
			if name, ok := meta["name"].(string); ok {
				names = append(names, name)
			}
		}
	}

	want := []string{"firsts.example.com", "seconds.example.com"}
	if !slices.Equal(names, want) {
		t.Errorf("got CRDs %v, want %v", names, want)
	}
}

func TestLoadHelmChart_KeepsBracesInCRDsDir(t *testing.T) {
	const crd = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  versions:
  - name: v1
    schema:
      openAPIV3Schema:
        properties:
          block:
            description: |-
              You can't include values wrapped in
              double brackets {{}} or {{ssm:parameter-name}}
              in a parameter value.
            type: string
          folded:
            type: string
            description: A query that uses {{ .window }} and is
              rendered for each alert
          choice:
            default: '{{ .Name }}'
            enum:
            - '{{ .Name }}'
            - plain
            type: string
`
	wantBraces := map[string]any{
		"block": map[string]any{
			"description": "You can't include values wrapped in\ndouble brackets {{}} or {{ssm:parameter-name}}\nin a parameter value.",
			"type":        "string",
		},
		"folded": map[string]any{
			"description": "A query that uses {{ .window }} and is rendered for each alert",
			"type":        "string",
		},
		"choice": map[string]any{
			"default": "{{ .Name }}",
			"enum":    []any{"{{ .Name }}", "plain"},
			"type":    "string",
		},
	}

	const templated = `{{- if .Values.crds.enabled }}
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
  annotations:
    {{- toYaml .Values.annotations | nindent 4 }}
spec:
  versions:
  - name: v1
    schema:
      openAPIV3Schema:
        properties:
          size:
            type: integer
{{- end }}
`
	wantTemplated := map[string]any{"size": map[string]any{"type": "integer"}}

	tests := []struct {
		name    string
		file    string
		content string
		want    map[string]any
	}{
		{"chart crds", "crds/widget.yaml", crd, wantBraces},
		{"nested directory in crds", "crds/v1/widget.yaml", crd, wantBraces},
		{"subchart crds", "charts/sub/crds/widget.yaml", crd, wantBraces},
		{"templates are still cleaned", "templates/widget.yaml", templated, wantTemplated},
		{"templates/crds is still cleaned", "templates/crds/widget.yaml", templated, wantTemplated},
		{"template in crds is still cleaned", "crds/widget.yaml", templated, wantTemplated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{tt.file: tt.content}
			if strings.HasPrefix(tt.file, "charts/sub/") {
				files["charts/sub/Chart.yaml"] = "apiVersion: v2\nname: sub\nversion: 0.1.0\n"
			}

			var out bytes.Buffer
			if err := LoadHelmChart(writeTestChart(t, files), &out, true, ""); err != nil {
				t.Fatalf("LoadHelmChart() unexpected error: %v", err)
			}

			var got struct {
				Spec struct {
					Versions []struct {
						Schema struct {
							OpenAPIV3Schema struct {
								Properties map[string]any `yaml:"properties"`
							} `yaml:"openAPIV3Schema"`
						} `yaml:"schema"`
					} `yaml:"versions"`
				} `yaml:"spec"`
			}
			if err := yaml.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("output is not valid YAML: %v\n%s", err, out.String())
			}
			if len(got.Spec.Versions) != 1 {
				t.Fatalf("got %d versions, want 1\noutput:\n%s", len(got.Spec.Versions), out.String())
			}
			if props := got.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties; !reflect.DeepEqual(props, tt.want) {
				t.Errorf("properties = %#v\nwant %#v", props, tt.want)
			}
		})
	}
}

func TestIsInCRDsDir(t *testing.T) {
	tests := []struct {
		file string
		want bool
	}{
		{"crds/a.yaml", true},
		{"crds/v1/a.yaml", true},
		{"charts/sub/crds/a.yaml", true},
		{"charts/sub/charts/deep/crds/a.yaml", true},
		{"templates/a.yaml", false},
		{"templates/crds/a.yaml", false},
		{"charts/sub/templates/crds/a.yaml", false},
		{"charts/crds/templates/a.yaml", false},
		{"crds.yaml", false},
	}
	for _, tt := range tests {
		chart := filepath.Join("parent", "crds", "chart")
		if got := isInCRDsDir(chart, filepath.Join(chart, filepath.FromSlash(tt.file))); got != tt.want {
			t.Errorf("isInCRDsDir(%q) = %v, want %v", tt.file, got, tt.want)
		}
	}
}
