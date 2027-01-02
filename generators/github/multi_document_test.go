package github

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/meshery/meshkit/utils/walker"
)

// A source file can hold several CRDs separated by "---", as rook's
// deploy/examples/crds.yaml does behind a comment header and an empty first
// document. Every CRD in the file must become a component.
func TestProcessContentGeneratesAComponentForEveryCRDInAFile(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	path := filepath.Join(t.TempDir(), "crds.yaml")
	content := "# CRDs\n---\n---\n" + widgetCRD + "---\n" + gadgetCRD
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	var manifest bytes.Buffer
	if err := ProcessContent(&manifest, t.TempDir(), path); err != nil {
		t.Fatalf("ProcessContent: %v", err)
	}

	pkg := GitHubPackage{Name: "widgets", manifest: manifest.Bytes(), version: "v1.0.0"}
	comps, err := pkg.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents: %v", err)
	}

	kinds := []string{}
	for _, comp := range comps {
		kinds = append(kinds, comp.Component.Kind)
	}
	if want := []string{"Widget", "Gadget"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("generated components = %v, want %v", kinds, want)
	}
}

// A file can hold a CRD next to the other objects an operator installs with it,
// such as its webhook configuration. Those objects have no component, and they
// must not fail the components of the CRDs beside them.
func TestProcessContentSkipsKubernetesObjectsThatAreNotCRDs(t *testing.T) {
	tests := []struct {
		name   string
		object string
	}{
		{
			name:   "a namespace",
			object: "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: widgets\n",
		},
		{
			name: "a validating webhook configuration",
			object: `apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: widgets
webhooks:
  - name: validate.widgets.example.com
    admissionReviewVersions: ["v1"]
    sideEffects: None
    clientConfig:
      service:
        name: widgets-webhook
        namespace: widgets
`,
		},
		{
			name: "a mutating webhook configuration",
			object: `apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  name: widgets
webhooks:
  - name: default.widgets.example.com
    admissionReviewVersions: ["v1"]
    sideEffects: None
    clientConfig:
      service:
        name: widgets-webhook
        namespace: widgets
`,
		},
		{
			// Its "openapi" is the path of a schema, not an OpenAPI version.
			name:   "a kustomization with an openapi schema",
			object: "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nopenapi:\n  path: schema.json\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "install.yaml")
			if err := os.WriteFile(path, []byte(widgetCRD+"---\n"+tt.object), 0o600); err != nil {
				t.Fatalf("failed to write source file: %v", err)
			}

			var manifest bytes.Buffer
			if err := ProcessContent(&manifest, t.TempDir(), path); err != nil {
				t.Fatalf("ProcessContent: %v", err)
			}

			pkg := GitHubPackage{Name: "widgets", manifest: manifest.Bytes(), version: "v1.0.0"}
			comps, err := pkg.GenerateComponents("")
			if err != nil {
				t.Fatalf("GenerateComponents: %v", err)
			}

			kinds := []string{}
			for _, comp := range comps {
				kinds = append(kinds, comp.Component.Kind)
			}
			if want := []string{"Widget"}; !reflect.DeepEqual(kinds, want) {
				t.Errorf("generated components = %v, want %v", kinds, want)
			}
		})
	}
}

// A repository walk hands the chart directories and the files it visits to two
// interceptors that write into the same buffer. The output of a chart ends
// without a separator, so the first document of a file read after it must start
// with one, or the two run together and GenerateComponents rejects the source
// with a duplicate key.
func TestInterceptorsKeepAChartAndTheFileAfterItApart(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	repo := t.TempDir()
	files := map[string]string{
		"alpha/Chart.yaml":       widgetChart,
		"alpha/crds/widget.yaml": widgetCRD,
		"bravo.yaml":             gadgetCRD,
	}
	for name, body := range files {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var manifest bytes.Buffer
	if err := dirInterceptor(&manifest, true)(walker.Directory{Name: "alpha", Path: filepath.Join(repo, "alpha")}); err != nil && err != filepath.SkipDir {
		t.Fatalf("dirInterceptor: %v", err)
	}
	if err := fileInterceptor(&manifest, t.TempDir())(walkerFile(filepath.Join(repo, "bravo.yaml"))); err != nil {
		t.Fatalf("fileInterceptor: %v", err)
	}

	comps, err := GitHubPackage{Name: "widgets", manifest: manifest.Bytes(), version: "v1.0.0"}.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents: %v", err)
	}
	kinds := []string{}
	for _, comp := range comps {
		kinds = append(kinds, comp.Component.Kind)
	}
	if want := []string{"Widget", "Gadget"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("generated components = %v, want %v", kinds, want)
	}
}
