package encoding

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// Decoding into a *yaml.Node must give the parsed document tree. Unmarshal
// used to decode into the node as YAML and then decode the same bytes into
// the yaml.Node struct again as JSON, so a top-level JSON key that matches a
// yaml.Node field ("content", "kind", "value", ...) overwrote the tree.
func TestUnmarshalYAMLNodeIgnoresNodeFieldNames(t *testing.T) {
	input := []byte(`{"name":"notes","content":null}`)

	var node yaml.Node
	if err := Unmarshal(input, &node); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if node.Kind != yaml.DocumentNode || len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		t.Fatalf("Unmarshal() into yaml.Node = kind %v with %d children, want a document holding one mapping", node.Kind, len(node.Content))
	}

	out, err := ToYaml(input)
	if err != nil {
		t.Fatalf("ToYaml() error = %v", err)
	}
	if want := "name: notes\ncontent: null\n"; string(out) != want {
		t.Fatalf("ToYaml() = %q, want %q", out, want)
	}
}
