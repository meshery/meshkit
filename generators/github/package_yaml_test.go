package github

import (
	"encoding/json"
	"testing"
)

// GenerateComponents reads each manifest in the package and writes it back as
// YAML before building a component from it; a description that starts with a
// line break keeps it in the component's schema (meshery/meshkit issue 1320).
func TestGenerateComponents_KeepsLeadingNewline(t *testing.T) {
	const manifest = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    kind: Widget
    listKind: WidgetList
    plural: widgets
    singular: widget
  scope: Namespaced
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            description: "\nWidget settings.\n"
            properties:
              replicas:
                type: integer
`
	gp := GitHubPackage{Name: "widgets", manifest: []byte(manifest), SourceURL: "https://example.com/widgets.yaml"}
	comps, err := gp.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents: %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("got %d components, want 1", len(comps))
	}
	comp := comps[0]
	if comp.Component.Kind != "Widget" || comp.Component.Version != "example.com/v1" {
		t.Errorf("component = %s %s, want Widget example.com/v1", comp.Component.Kind, comp.Component.Version)
	}
	var schema struct {
		Properties struct {
			Spec struct {
				Description string `json:"description"`
			} `json:"spec"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(comp.Component.Schema), &schema); err != nil {
		t.Fatalf("schema is not JSON: %v\n%s", err, comp.Component.Schema)
	}
	if got, want := schema.Properties.Spec.Description, "\nWidget settings.\n"; got != want {
		t.Errorf("spec description = %q, want %q; schema:\n%s", got, want, comp.Component.Schema)
	}
}
