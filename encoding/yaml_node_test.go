package encoding

import (
	"testing"

	"github.com/meshery/meshkit/errors"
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

func TestUnmarshalYAMLNodePreservesAllNodeMetadataFields(t *testing.T) {
	input := []byte(`{"kind":99,"style":2,"tag":"!custom","value":"overwritten","anchor":"a","line":50,"column":10,"Content":null,"headComment":"hc","lineComment":"lc","footComment":"fc"}`)

	var node yaml.Node
	if err := Unmarshal(input, &node); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if node.Kind != yaml.DocumentNode || len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		t.Fatalf("Unmarshal() into yaml.Node = kind %v with %d children, want DocumentNode with 1 MappingNode", node.Kind, len(node.Content))
	}
	if node.Value != "" || node.Tag != "" || node.Style != 0 || node.Anchor != "" || node.Line != 1 {
		t.Fatalf("yaml.Node metadata mutated by JSON keys: %+v", node)
	}

	out, err := ToYaml(input)
	if err != nil {
		t.Fatalf("ToYaml() error = %v", err)
	}
	want := "kind: 99\nstyle: 2\ntag: '!custom'\nvalue: overwritten\nanchor: a\nline: 50\ncolumn: 10\nContent: null\nheadComment: hc\nlineComment: lc\nfootComment: fc\n"
	if string(out) != want {
		t.Fatalf("ToYaml() = %q, want %q", out, want)
	}
}

func TestUnmarshalYAMLNodeInvalidSyntax(t *testing.T) {
	var node yaml.Node
	err := Unmarshal([]byte("[unclosed\n\t: :"), &node)
	if err == nil {
		t.Fatal("expected error for invalid YAML/JSON syntax, got nil")
	}
	if got := errors.GetCode(err); got != ErrDecodeYamlCode {
		t.Fatalf("errors.GetCode(err) = %q, want %q", got, ErrDecodeYamlCode)
	}
}
