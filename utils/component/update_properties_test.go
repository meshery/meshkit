package component

import (
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
)

func specProperties(t *testing.T, schema string) map[string]interface{} {
	t.Helper()
	v := cuecontext.New().CompileString(schema)
	if v.Err() != nil {
		t.Fatal(v.Err())
	}
	got, err := UpdateProperties(v, cue.ParsePath("properties.spec"), "test")
	if err != nil {
		t.Fatal(err)
	}
	return got["properties"].(map[string]interface{})["spec"].(map[string]interface{})["properties"].(map[string]interface{})
}

// The apiextensions.k8s.io CustomResourceDefinition schema describes JSON
// Schema itself, so its properties map has a property *named*
// x-kubernetes-preserve-unknown-fields next to properties named type and
// format. Only real keyword uses must be rewritten.
func TestUpdatePropertiesPropertyNamedPreserveUnknownFields(t *testing.T) {
	props := specProperties(t, `{"properties": {"spec": {"type": "object", "properties": {
		"type": {"type": "string"},
		"format": {"type": "string"},
		"x-kubernetes-preserve-unknown-fields": {"type": "boolean"},
		"config": {"type": "object", "x-kubernetes-preserve-unknown-fields": true}
	}}}}`)

	cfg, ok := props["config"].(map[string]interface{})
	if !ok || cfg["type"] != "string" || cfg["format"] != "textarea" {
		t.Errorf("spec.config should be rewritten to a textarea string, got %#v", props["config"])
	}
	for _, name := range []string{"type", "format", "x-kubernetes-preserve-unknown-fields"} {
		if _, ok := props[name].(map[string]interface{}); !ok {
			t.Errorf("property %q should still be a schema, got %#v", name, props[name])
		}
	}
}

func TestUpdatePropertiesPreserveUnknownFieldsFalse(t *testing.T) {
	props := specProperties(t, `{"properties": {"spec": {"type": "object", "properties": {
		"a": {"type": "object", "x-kubernetes-preserve-unknown-fields": false}
	}}}}`)

	a, ok := props["a"].(map[string]interface{})
	if !ok || a["type"] != "object" || a["format"] != nil {
		t.Errorf("x-kubernetes-preserve-unknown-fields: false should leave the node unchanged, got %#v", props["a"])
	}
}
