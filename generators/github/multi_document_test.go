package github

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
