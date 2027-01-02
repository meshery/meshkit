package github

import (
	"encoding/json"
	"testing"
)

func TestGenerateComponents_MapsCRDGroupToModel(t *testing.T) {
	const crd = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: storageaccounts.monitor.azure.com
spec:
  group: monitor.azure.com
  names:
    kind: StorageAccount
    plural: storageaccounts
    singular: storageaccount
  scope: Resource
  versions:
  - name: v1api20210401
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
`
	gp := GitHubPackage{Name: "azure-service-operator", manifest: []byte(crd)}
	comps, err := gp.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents: %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("got %d components, want 1", len(comps))
	}
	comp := comps[0]
	if comp.Model == nil {
		t.Fatal("generated component has no model")
	}
	if got, want := comp.Model.Name, "monitor.azure.com"; got != want {
		t.Errorf("model name = %q, want %q", got, want)
	}
	if got, want := comp.Model.DisplayName, "Monitor Azure"; got != want {
		t.Errorf("model display name = %q, want %q", got, want)
	}
}

// GenerateComponents reads each manifest in the package and writes it back as
// YAML before building a component from it; a description that starts with a
// line break keeps it in the component's schema (meshery/meshkit issue 1320),
// and one that starts with a tab still reads back.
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
                description: "\tNumber of widgets.\nDefaults to 1.\n"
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
				Properties  struct {
					Replicas struct {
						Description string `json:"description"`
					} `json:"replicas"`
				} `json:"properties"`
			} `json:"spec"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(comp.Component.Schema), &schema); err != nil {
		t.Fatalf("schema is not JSON: %v\n%s", err, comp.Component.Schema)
	}
	if got, want := schema.Properties.Spec.Description, "\nWidget settings.\n"; got != want {
		t.Errorf("spec description = %q, want %q; schema:\n%s", got, want, comp.Component.Schema)
	}
	if got, want := schema.Properties.Spec.Properties.Replicas.Description, "\tNumber of widgets.\nDefaults to 1.\n"; got != want {
		t.Errorf("replicas description = %q, want %q; schema:\n%s", got, want, comp.Component.Schema)
	}
}

// A text in a list that spans lines and starts with a line break or a space
// keeps it in the component's schema. At yaml.Marshal's indent of 4 the
// emitter gives such a list item an indentation indicator its lines do not
// follow, so the manifest it wrote back could not be read.
func TestGenerateComponents_KeepsListTexts(t *testing.T) {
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
            x-kubernetes-validations:
            - rule: "\nself.replicas >= 0\n"
              message: "  replicas must not be negative\nset replicas to 0 or more\n"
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
	var schema struct {
		Properties struct {
			Spec struct {
				Validations []struct {
					Rule    string `json:"rule"`
					Message string `json:"message"`
				} `json:"x-kubernetes-validations"`
			} `json:"spec"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(comps[0].Component.Schema), &schema); err != nil {
		t.Fatalf("schema is not JSON: %v\n%s", err, comps[0].Component.Schema)
	}
	got := schema.Properties.Spec.Validations
	if len(got) != 1 {
		t.Fatalf("got %d validations, want 1; schema:\n%s", len(got), comps[0].Component.Schema)
	}
	if want := "\nself.replicas >= 0\n"; got[0].Rule != want {
		t.Errorf("rule = %q, want %q", got[0].Rule, want)
	}
	if want := "  replicas must not be negative\nset replicas to 0 or more\n"; got[0].Message != want {
		t.Errorf("message = %q, want %q", got[0].Message, want)
	}
}
