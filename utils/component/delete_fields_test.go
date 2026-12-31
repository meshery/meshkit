package component

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// crdWithSchema returns a CRD whose only version has the given
// openAPIV3Schema, written as JSON.
func crdWithSchema(schema string) string {
	return fmt.Sprintf(`
apiVersion: apiextensions.k8s.io/v1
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
    schema:
      openAPIV3Schema: %s
`, schema)
}

func decodeSchema(t *testing.T, schema string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(schema), &m); err != nil {
		t.Fatalf("schema is not valid JSON: %v\n%s", err, schema)
	}
	return m
}

// A schema must not require the fields that generation removes from its
// properties: a design has no way to provide them.
func TestGenerateRequiredFields(t *testing.T) {
	const topLevelProperties = `
		"apiVersion": {"type": "string"},
		"kind": {"type": "string"},
		"metadata": {"type": "object"},
		"status": {"type": "object"}`

	tests := []struct {
		name   string
		schema string
		want   interface{} // nil when the schema should have no required key
	}{
		{
			name: "removed field is dropped and the rest kept",
			schema: `{"type": "object", "required": ["metadata", "spec"], "properties": {
				"spec": {"type": "object"},` + topLevelProperties + `}}`,
			want: []interface{}{"spec"},
		},
		{
			name: "order of the other fields is kept",
			schema: `{"type": "object", "required": ["spec", "status", "data", "kind", "auth"], "properties": {
				"spec": {"type": "object"}, "data": {"type": "string"}, "auth": {"type": "string"},` + topLevelProperties + `}}`,
			want: []interface{}{"spec", "data", "auth"},
		},
		{
			name: "list with only removed fields is deleted",
			schema: `{"type": "object", "required": ["apiVersion", "kind", "metadata"], "properties": {
				"spec": {"type": "object"},` + topLevelProperties + `}}`,
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			comp, err := Generate(crdWithSchema(tt.schema))
			if err != nil {
				t.Fatalf("Generate returned an error: %v", err)
			}
			got, present := decodeSchema(t, comp.Component.Schema)["required"]
			if present != (tt.want != nil) || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("required = %#v (present: %t), want %#v", got, present, tt.want)
			}
		})
	}
}

// Below the top level, a field called metadata or status belongs to the user.
func TestGenerateKeepsNestedRequiredFields(t *testing.T) {
	comp, err := Generate(crdWithSchema(`{"type": "object", "required": ["spec"], "properties": {
		"spec": {"type": "object", "required": ["metadata", "status", "size"], "properties": {
			"metadata": {"type": "object"},
			"status": {"type": "string"},
			"size": {"type": "integer"}
		}}
	}}`))
	if err != nil {
		t.Fatalf("Generate returned an error: %v", err)
	}

	want := decodeSchema(t, `{"type": "object", "required": ["metadata", "status", "size"], "properties": {
		"metadata": {"type": "object"},
		"status": {"type": "string"},
		"size": {"type": "integer"}
	}}`)
	properties, _ := decodeSchema(t, comp.Component.Schema)["properties"].(map[string]interface{})
	if !reflect.DeepEqual(properties["spec"], interface{}(want)) {
		t.Errorf("spec schema = %#v, want %#v", properties["spec"], want)
	}
}

func TestGenerateFromOpenAPIRequiredFields(t *testing.T) {
	comps, err := GenerateFromOpenAPI(`{
		"openapi": "3.0.0",
		"info": {"title": "test", "version": "1.0"},
		"paths": {},
		"components": {"schemas": {"Widget": {
			"type": "object",
			"required": ["metadata", "spec"],
			"properties": {
				"metadata": {"type": "object"},
				"spec": {"type": "object", "properties": {"size": {"type": "integer"}}}
			},
			"x-kubernetes-group-version-kind": [{"group": "example.com", "version": "v1", "kind": "Widget"}]
		}}}
	}`, scopeTestPackage{})
	if err != nil {
		t.Fatalf("GenerateFromOpenAPI returned an error: %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("got %d components, want 1", len(comps))
	}

	got := decodeSchema(t, comps[0].Component.Schema)["required"]
	if want := []interface{}{"spec"}; !reflect.DeepEqual(got, want) {
		t.Errorf("required = %#v, want %#v", got, want)
	}
}

func TestDeleteFieldsPartialSchemas(t *testing.T) {
	tests := []struct {
		name   string
		schema string
		want   string
	}{
		{
			name:   "no properties",
			schema: `{"type": "object", "required": ["metadata", "spec"]}`,
			want:   `{"type": "object", "required": ["spec"]}`,
		},
		{
			name:   "no required",
			schema: `{"type": "object", "properties": {"metadata": {"type": "object"}, "spec": {"type": "object"}}}`,
			want:   `{"type": "object", "properties": {"spec": {"type": "object"}}}`,
		},
		{
			name:   "neither",
			schema: `{"type": "object", "description": "free-form"}`,
			want:   `{"type": "object", "description": "free-form"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decodeSchema(t, tt.schema)
			DeleteFields(got)
			if want := decodeSchema(t, tt.want); !reflect.DeepEqual(got, want) {
				t.Errorf("got %#v, want %#v", got, want)
			}
		})
	}
}
