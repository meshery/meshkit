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
	properties, ok := got["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("properties should be a map, got %#v", got["properties"])
	}
	spec, ok := properties["spec"].(map[string]interface{})
	if !ok {
		t.Fatalf("spec should be a map, got %#v", properties["spec"])
	}
	props, ok := spec["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("spec properties should be a map, got %#v", spec["properties"])
	}
	return props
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
	for name, wantType := range map[string]string{
		"type":                                 "string",
		"format":                               "string",
		"x-kubernetes-preserve-unknown-fields": "boolean",
	} {
		p, ok := props[name].(map[string]interface{})
		if !ok {
			t.Errorf("property %q should still be a schema, got %#v", name, props[name])
			continue
		}
		if p["type"] != wantType || len(p) != 1 {
			t.Errorf("property %q should be unchanged as {\"type\": %q}, got %#v", name, wantType, p)
		}
	}
}

func TestUpdatePropertiesPreserveUnknownFieldsFalse(t *testing.T) {
	props := specProperties(t, `{"properties": {"spec": {"type": "object", "properties": {
		"a": {"type": "object", "x-kubernetes-preserve-unknown-fields": false}
	}}}}`)

	a, ok := props["a"].(map[string]interface{})
	if !ok || a["type"] != "object" || a["format"] != nil || a["x-kubernetes-preserve-unknown-fields"] != false {
		t.Errorf("x-kubernetes-preserve-unknown-fields: false should leave the node unchanged, got %#v", props["a"])
	}
}

// A node that preserves unknown fields but also declares properties keeps its
// declared fields and their CEL rules, so it must stay an object.
func TestUpdatePropertiesPreserveUnknownFieldsWithProperties(t *testing.T) {
	props := specProperties(t, `{"properties": {"spec": {"type": "object", "properties": {
		"config": {
			"type": "object",
			"x-kubernetes-preserve-unknown-fields": true,
			"properties": {"replicas": {"type": "integer"}},
			"x-kubernetes-validations": [{"rule": "self.replicas <= 10", "message": "replicas must be at most 10"}]
		}
	}}}}`)

	cfg, ok := props["config"].(map[string]interface{})
	if !ok {
		t.Fatalf("spec.config should be a schema, got %#v", props["config"])
	}
	if cfg["type"] != "object" || cfg["format"] != nil {
		t.Errorf("spec.config should stay an object, got %#v", cfg)
	}
	if cfg["x-kubernetes-preserve-unknown-fields"] != true {
		t.Errorf("spec.config should keep x-kubernetes-preserve-unknown-fields, got %#v", cfg)
	}
	declared, ok := cfg["properties"].(map[string]interface{})
	if !ok || declared["replicas"] == nil {
		t.Errorf("spec.config should keep its declared properties, got %#v", cfg["properties"])
	}
	if _, ok := cfg["x-kubernetes-validations"].([]interface{}); !ok {
		t.Errorf("spec.config should keep its CEL rules, got %#v", cfg["x-kubernetes-validations"])
	}
}

// An empty properties map declares nothing, so the node is still free-form.
func TestUpdatePropertiesPreserveUnknownFieldsEmptyProperties(t *testing.T) {
	props := specProperties(t, `{"properties": {"spec": {"type": "object", "properties": {
		"config": {"type": "object", "x-kubernetes-preserve-unknown-fields": true, "properties": {}}
	}}}}`)

	cfg, ok := props["config"].(map[string]interface{})
	if !ok || cfg["type"] != "string" || cfg["format"] != "textarea" {
		t.Errorf("spec.config should be rewritten to a textarea string, got %#v", props["config"])
	}
}
