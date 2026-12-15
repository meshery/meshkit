package yamlwrite

import (
	"bytes"
	"errors"
	"testing"

	"go.yaml.in/yaml/v3"
	legacyyaml "gopkg.in/yaml.v3"
)

// Texts that start with a line break, from meshery/meshkit issue 1320: the
// archived gopkg.in/yaml.v3 emitter writes "\nx" as "|2-" followed by "x",
// which reads back as "x", and "\n" reads back as "".
var leadingNewlineTexts = []string{"\nx", "\n", "\n\nabc", "\n  abc\ndef\n"}

func TestEncode_KeepsLeadingNewline(t *testing.T) {
	for _, text := range leadingNewlineTexts {
		var buf bytes.Buffer
		if err := Encode(&buf, map[string]string{"text": text}, 2); err != nil {
			t.Fatalf("Encode(%q): %v", text, err)
		}
		var got map[string]string
		if err := yaml.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Fatalf("output for %q is not valid YAML: %v\n%s", text, err, buf.String())
		}
		if got["text"] != text {
			t.Errorf("text = %q, want %q; output:\n%s", got["text"], text, buf.String())
		}
	}
}

func TestEncode_Indent(t *testing.T) {
	var buf bytes.Buffer
	if err := Encode(&buf, map[string]map[string]string{"metadata": {"name": "demo"}}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got, want := buf.String(), "metadata:\n  name: demo\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// legacyText writes itself as a node of gopkg.in/yaml.v3, as types in the
// projects that import MeshKit can.
type legacyText struct{ text string }

func (l legacyText) MarshalYAML() (interface{}, error) {
	return &legacyyaml.Node{Kind: legacyyaml.ScalarNode, Tag: "!!str", Value: l.text}, nil
}

// A gopkg.in/yaml.v3 node is written as its value, wherever the encoder
// reaches it; go.yaml.in/yaml/v3 alone would write the node's fields.
func TestEncode_LegacyNode(t *testing.T) {
	type wrapper struct {
		Item legacyText `yaml:"item"`
	}
	scalar := legacyyaml.Node{Kind: legacyyaml.ScalarNode, Tag: "!!str", Value: "hello"}
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"node value", scalar, "hello\n"},
		{"node pointer in a map", map[string]*legacyyaml.Node{"item": &scalar}, "item: hello\n"},
		{"marshaler in a struct field", wrapper{Item: legacyText{text: "hello"}}, "item: hello\n"},
		{"marshaler in a slice behind a pointer", &[]legacyText{{text: "hello"}}, "- hello\n"},
		{"marshaler as a map key", map[legacyText]int{{text: "hello"}: 1}, "hello: 1\n"},
		{"marshaler in an interface", map[string]any{"item": legacyText{text: "hello"}}, "item: hello\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := Encode(&buf, tt.in, 2); err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

// A node of go.yaml.in/yaml/v3 is written with that library, so its text
// keeps its leading line break.
func TestEncode_NodeKeepsLeadingNewline(t *testing.T) {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "\nx"}
	var buf bytes.Buffer
	if err := Encode(&buf, map[string]*yaml.Node{"text": node}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	var got map[string]string
	if err := yaml.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("output is not valid YAML: %v\n%s", err, buf.String())
	}
	if got["text"] != "\nx" {
		t.Errorf("text = %q, want %q", got["text"], "\nx")
	}
}

type failingMarshaler struct{}

func (failingMarshaler) MarshalYAML() (interface{}, error) {
	return nil, errMarshal
}

var errMarshal = errors.New("marshal failed")

// Looking for legacy nodes calls MarshalYAML too; its error still reaches the
// caller.
func TestEncode_MarshalerError(t *testing.T) {
	var buf bytes.Buffer
	err := Encode(&buf, map[string]any{"item": failingMarshaler{}}, 2)
	if !errors.Is(err, errMarshal) {
		t.Fatalf("error = %v, want %v; output:\n%s", err, errMarshal, buf.String())
	}
}
