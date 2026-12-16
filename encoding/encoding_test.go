package encoding

import (
	"encoding/json"
	"testing"

	"github.com/meshery/meshkit/errors"
	yamlnew "go.yaml.in/yaml/v3"
	yamlv2 "gopkg.in/yaml.v2"
	"gopkg.in/yaml.v3"
)

func TestUnmarshal_JSON(t *testing.T) {
	input := []byte(`{"name":"test","count":42}`)
	var result map[string]interface{}
	err := Unmarshal(input, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result["name"] != "test" {
		t.Errorf("expected name=test, got %v", result["name"])
	}
	if result["count"] != float64(42) {
		t.Errorf("expected count=42, got %v", result["count"])
	}
}

func TestUnmarshal_YAML(t *testing.T) {
	input := []byte("name: test\ncount: 42\n")
	var result map[string]interface{}
	err := Unmarshal(input, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result["name"] != "test" {
		t.Errorf("expected name=test, got %v", result["name"])
	}
	if result["count"] != 42 {
		t.Errorf("expected count=42, got %v", result["count"])
	}
}

func TestUnmarshal_InvalidData(t *testing.T) {
	input := []byte(`{{{invalid}}}`)
	var result map[string]interface{}
	err := Unmarshal(input, &result)
	if err == nil {
		t.Fatal("expected error for invalid data, got nil")
	}
}

func TestUnmarshal_YAMLNode(t *testing.T) {
	input := []byte("key: value\n")
	var node yaml.Node
	err := Unmarshal(input, &node)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if node.Kind != yaml.DocumentNode {
		t.Errorf("expected DocumentNode, got %v", node.Kind)
	}
}

// legacyYAML reads and writes itself through the node type of gopkg.in/yaml.v3,
// as types in the projects that import MeshKit can.
type legacyYAML struct{ text string }

func (l *legacyYAML) UnmarshalYAML(node *yaml.Node) error {
	l.text = "read " + node.Value
	return nil
}

func (l legacyYAML) MarshalYAML() (interface{}, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: l.text}, nil
}

func TestUnmarshal_LegacyYAMLType(t *testing.T) {
	var out map[string]legacyYAML
	if err := Unmarshal([]byte("key: value\n"), &out); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := out["key"].text; got != "read value" {
		t.Errorf("text = %q, want %q", got, "read value")
	}
}

func TestUnmarshal_EmptyJSON(t *testing.T) {
	input := []byte(`{}`)
	var result map[string]interface{}
	err := Unmarshal(input, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 0 {
		t.Errorf("expected empty map, got %v", result)
	}
}

func TestUnmarshal_JSONArray(t *testing.T) {
	input := []byte(`[1,2,3]`)
	var result []int
	err := Unmarshal(input, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 3 || result[0] != 1 || result[2] != 3 {
		t.Errorf("expected [1,2,3], got %v", result)
	}
}

func TestMarshal_JSON(t *testing.T) {
	input := map[string]string{"hello": "world"}
	result, err := Marshal(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should produce indented JSON
	expected := "{\n  \"hello\": \"world\"\n}"
	if string(result) != expected {
		t.Errorf("expected %q, got %q", expected, string(result))
	}
}

// A map with bool keys cannot go through JSON, so Marshal writes it as YAML.
func TestMarshal_LegacyYAMLType(t *testing.T) {
	result, err := Marshal(map[bool]legacyYAML{true: {text: "hello"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := string(result), "true: hello\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// A map with bool keys cannot go through JSON, so Marshal writes it as YAML,
// and a text that starts with a line break keeps it (meshery/meshkit issue 1320).
func TestMarshal_YAMLKeepsLeadingNewline(t *testing.T) {
	for _, text := range []string{"\nx", "\n", "\n\nabc", "\n  abc\ndef\n"} {
		result, err := Marshal(map[bool]string{true: text})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var check map[bool]string
		if err := yamlnew.Unmarshal(result, &check); err != nil {
			t.Fatalf("output is not valid YAML: %v\n%s", err, result)
		}
		if check[true] != text {
			t.Errorf("text = %q, want %q; output:\n%s", check[true], text, result)
		}
	}
}

func TestMarshal_Struct(t *testing.T) {
	type sample struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	input := sample{Name: "test", Count: 5}
	result, err := Marshal(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) == 0 {
		t.Error("expected non-empty result")
	}
}

func TestToYaml_FromJSON(t *testing.T) {
	input := []byte(`{"name":"test","items":["a","b"]}`)
	result, err := ToYaml(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) == 0 {
		t.Error("expected non-empty YAML output")
	}
	// Verify it's valid YAML
	var check map[string]interface{}
	if err := yaml.Unmarshal(result, &check); err != nil {
		t.Fatalf("output is not valid YAML: %v", err)
	}
	if check["name"] != "test" {
		t.Errorf("expected name=test, got %v", check["name"])
	}
}

func TestToYaml_FromYAML(t *testing.T) {
	input := []byte("name: test\ncount: 42\n")
	result, err := ToYaml(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var check map[string]interface{}
	if err := yaml.Unmarshal(result, &check); err != nil {
		t.Fatalf("output is not valid YAML: %v", err)
	}
	if check["name"] != "test" {
		t.Errorf("expected name=test, got %v", check["name"])
	}
}

// Line breaks at the start of a text are part of it.
func TestToYaml_LeadingNewline(t *testing.T) {
	for _, text := range []string{"\nabc\n", "\n\nabc", "\n  abc\ndef\n", "\n"} {
		input, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		result, err := ToYaml(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var check map[string]string
		if err := yamlnew.Unmarshal(result, &check); err != nil {
			t.Fatalf("output is not valid YAML: %v", err)
		}
		if check["text"] != text {
			t.Errorf("text = %q, want %q", check["text"], text)
		}
	}
}

// A text that starts with a tab and spans lines, such as a Makefile recipe
// kept in a ConfigMap, reads back exactly with each YAML library Meshery
// components decode with. Written as a literal block, gopkg.in/yaml.v2 and both
// yaml.v3 modules reject it: "found a tab character where an indentation space
// is expected".
func TestToYaml_LeadingTab(t *testing.T) {
	decoders := map[string]func([]byte, any) error{
		"go.yaml.in/yaml/v3": yamlnew.Unmarshal,
		"gopkg.in/yaml.v3":   yaml.Unmarshal,
		"gopkg.in/yaml.v2":   yamlv2.Unmarshal,
	}
	for _, text := range []string{"\t\nx", "\tgo build ./...\n\tgo test ./...\n", "all:\n\tgo build ./...\n"} {
		input, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		result, err := ToYaml(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for name, decode := range decoders {
			var check map[string]string
			if err := decode(result, &check); err != nil {
				t.Errorf("%s cannot read the output for %q: %v\n%s", name, text, err, result)
				continue
			}
			if check["text"] != text {
				t.Errorf("%s: text = %q, want %q", name, check["text"], text)
			}
		}
	}
}

// Only a leading tab needs quoting: a Makefile whose recipe lines start with a
// tab after its first line still reads back from a literal block, which keeps
// it readable.
func TestToYaml_TabAfterFirstLineKeepsLiteralBlock(t *testing.T) {
	input, err := json.Marshal(map[string]string{"text": "all:\n\tgo build ./...\n"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, err := ToYaml(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var doc yamlnew.Node
	if err := yamlnew.Unmarshal(result, &doc); err != nil {
		t.Fatalf("output is not valid YAML: %v\n%s", err, result)
	}
	value := doc.Content[0].Content[1]
	if value.Style != yamlnew.LiteralStyle {
		t.Errorf("text style = %v, want literal block; output:\n%s", value.Style, result)
	}
}

func TestToYaml_Invalid(t *testing.T) {
	_, err := ToYaml([]byte("a: b: c"))
	if code := errors.GetCode(err); code != ErrDecodeYamlCode {
		t.Errorf("error code = %q, want %q (%v)", code, ErrDecodeYamlCode, err)
	}
}

func TestToYaml_EmptyContent(t *testing.T) {
	input := []byte(``)
	_, err := ToYaml(input)
	if err == nil {
		t.Fatal("expected error for empty content, got nil")
	}
}

func TestUnmarshal_NestedJSON(t *testing.T) {
	input := []byte(`{"outer":{"inner":"value"}}`)
	var result map[string]interface{}
	err := Unmarshal(input, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	outer, ok := result["outer"].(map[string]interface{})
	if !ok {
		t.Fatal("expected outer to be a map")
	}
	if outer["inner"] != "value" {
		t.Errorf("expected inner=value, got %v", outer["inner"])
	}
}
