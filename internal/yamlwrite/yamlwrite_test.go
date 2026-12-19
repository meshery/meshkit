package yamlwrite

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	yamlv2 "gopkg.in/yaml.v2"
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

// The three YAML parsers that read what MeshKit writes.
var decoders = map[string]func([]byte, any) error{
	"go.yaml.in/yaml/v3": yaml.Unmarshal,
	"gopkg.in/yaml.v3":   legacyyaml.Unmarshal,
	"gopkg.in/yaml.v2":   yamlv2.Unmarshal,
}

// A text that starts with a tab and spans lines, such as the recipe lines of
// a Makefile kept in a ConfigMap, reads back exactly with every parser
// wherever it sits in the value (meshery/meshkit, follow-up to the same fix
// in encoding.ToYaml). The emitters write such a text as a literal block that
// all three parsers reject.
func TestEncode_LeadingTab(t *testing.T) {
	const recipe = "\tgo build ./...\n\tgo test ./...\n"
	type configMap struct {
		Data map[string]string `yaml:"data"`
	}
	tests := []struct {
		name string
		in   any
		read func(decode func([]byte, any) error, out []byte) (string, error)
	}{
		{"struct field", configMap{Data: map[string]string{"recipe": recipe}}, func(decode func([]byte, any) error, out []byte) (string, error) {
			var got configMap
			err := decode(out, &got)
			return got.Data["recipe"], err
		}},
		{"sequence item", []string{recipe}, func(decode func([]byte, any) error, out []byte) (string, error) {
			var got []string
			err := decode(out, &got)
			if len(got) != 1 {
				return "", err
			}
			return got[0], err
		}},
		{"map key", map[string]int{recipe: 1}, func(decode func([]byte, any) error, out []byte) (string, error) {
			var got map[string]int
			err := decode(out, &got)
			for key := range got {
				return key, err
			}
			return "", err
		}},
		{"document", recipe, func(decode func([]byte, any) error, out []byte) (string, error) {
			var got string
			err := decode(out, &got)
			return got, err
		}},
		{"gopkg.in/yaml.v3 node beside it", map[string]any{"recipe": recipe, "name": legacyText{text: "build"}}, func(decode func([]byte, any) error, out []byte) (string, error) {
			var got map[string]string
			err := decode(out, &got)
			return got["recipe"], err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Marshal(tt.in, 2)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			for name, decode := range decoders {
				got, err := tt.read(decode, out)
				if err != nil {
					t.Errorf("%s cannot read the output: %v\n%s", name, err, out)
					continue
				}
				if got != recipe {
					t.Errorf("%s: text = %q, want %q; output:\n%s", name, got, recipe, out)
				}
			}
		})
	}
}

// Only the text that starts with a tab changes: a Makefile whose tabs come
// after its first line keeps its literal block in the same document.
func TestEncode_LeadingTabQuotesOnlyThatText(t *testing.T) {
	in := map[string]string{
		"Makefile": "all:\n\tgo build ./...\n",
		"recipe":   "\tgo build ./...\n",
	}
	out, err := Marshal(in, 2)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := "Makefile: |\n  all:\n  \tgo build ./...\nrecipe: \"\\tgo build ./...\\n\"\n"
	if string(out) != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}

// Tabs are stood in for by a character the text does not contain while the
// document is read back, so a text holding the first such candidate keeps it.
func TestEncode_LeadingTabKeepsOtherCharacters(t *testing.T) {
	in := map[string]string{"private": "\ue000\t\ue001", "recipe": "\tgo build ./...\n"}
	out, err := Marshal(in, 2)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got map[string]string
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatalf("output is not valid YAML: %v\n%s", err, out)
	}
	for key, text := range in {
		if got[key] != text {
			t.Errorf("%s = %q, want %q; output:\n%s", key, got[key], text, out)
		}
	}
}

// An Encoder separates its documents as yaml.Encoder does, and repairs each.
func TestEncoder_Documents(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf, 2)
	for _, doc := range []any{map[string]int{"a": 1}, map[string]string{"b": "\tx\ny"}} {
		if err := enc.Encode(doc); err != nil {
			t.Fatalf("Encode: %v", err)
		}
	}
	if got, want := buf.String(), "a: 1\n---\nb: \"\\tx\\ny\"\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// A document that is unreadable for another reason as well is left as the
// emitter wrote it, rather than turned into one that reads back wrong. At
// indent 4 the emitter gives a sequence item that starts with spaces an
// indentation indicator its lines do not follow, so "  \t\n" would read back
// as "\t\n" once the second item's tab no longer stops the parser.
func TestMarshal_OtherUnreadableDocumentUnchanged(t *testing.T) {
	out, err := Marshal([]string{"  \t\n", "\tx\ny"}, 4)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if got, want := string(out), "- |4\n    \t\n- |-\n  \tx\n  y\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// failAfter accepts writes until it has taken limit bytes, then keeps the
// part that fits and fails, like a full disk.
type failAfter struct {
	bytes.Buffer
	limit int
}

var errFull = errors.New("no space left")

func (f *failAfter) Write(p []byte) (int, error) {
	room := f.limit - f.Len()
	if len(p) > room {
		f.Buffer.Write(p[:room])
		return room, errFull
	}
	return f.Buffer.Write(p)
}

// Once a write fails the stream may end inside a document, so the Encoder
// refuses later documents instead of appending them to the broken one
// (review of meshery/meshkit pull request 1328).
func TestEncoder_StopsAfterWriteError(t *testing.T) {
	w := &failAfter{limit: 3}
	enc := NewEncoder(w, 2)
	if err := enc.Encode(map[string]string{"name": "demo"}); !errors.Is(err, errFull) {
		t.Fatalf("first Encode error = %v, want %v", err, errFull)
	}
	w.limit = 1 << 20
	if err := enc.Encode(map[string]string{"kind": "ConfigMap"}); !errors.Is(err, errFull) {
		t.Fatalf("second Encode error = %v, want %v", err, errFull)
	}
	if got, want := w.String(), "nam"; got != want {
		t.Errorf("stream = %q, want only the part written before the failure, %q", got, want)
	}
}

// A text that holds every rune of the private use area leaves no stand-in
// for its tabs, so the document is returned as the emitter wrote it.
func TestMarshal_NoFreeStandIn(t *testing.T) {
	var private strings.Builder
	for r := rune(0xE000); r <= 0xF8FF; r++ {
		private.WriteRune(r)
	}
	in := map[string]string{"private": private.String(), "recipe": "\tgo build ./...\n"}
	out, err := Marshal(in, 2)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var asWritten bytes.Buffer
	enc := yaml.NewEncoder(&asWritten)
	enc.SetIndent(2)
	if err := enc.Encode(in); err != nil {
		t.Fatalf("yaml.Encoder: %v", err)
	}
	if err := enc.Close(); err != nil {
		t.Fatalf("yaml.Encoder: %v", err)
	}
	if !bytes.Equal(out, asWritten.Bytes()) {
		t.Errorf("output ends %q, want the emitter's text, which ends %q", out[len(out)-40:], asWritten.Bytes()[asWritten.Len()-40:])
	}
}

// A nil named map or slice still reaches its MarshalYAML method, so the node it
// returns is written as that node rather than as the node's struct fields
// (meshery/meshkit issue 1326).
type legacyMap map[string]string

func (legacyMap) MarshalYAML() (interface{}, error) {
	return &legacyyaml.Node{Kind: legacyyaml.ScalarNode, Tag: "!!str", Value: "map"}, nil
}

type legacySlice []string

func (legacySlice) MarshalYAML() (interface{}, error) {
	return &legacyyaml.Node{Kind: legacyyaml.ScalarNode, Tag: "!!str", Value: "slice"}, nil
}

func TestEncode_NilLegacyMapAndSlice(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"nil map", map[string]any{"item": legacyMap(nil)}, "item: map\n"},
		{"nil slice", map[string]any{"item": legacySlice(nil)}, "item: slice\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := Encode(&buf, test.in, 2); err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if got := buf.String(); got != test.want {
				t.Errorf("output = %q, want %q", got, test.want)
			}
		})
	}
}

// An inline field is written as its own fields and its MarshalYAML method is
// not called, so a legacy node it holds is still found (issue 1326).
type inlineLegacy struct {
	Inner *legacyyaml.Node `yaml:"inner"`
}

func (inlineLegacy) MarshalYAML() (interface{}, error) {
	return "inline", nil
}

func TestEncode_LegacyNodeInInlineField(t *testing.T) {
	type holder struct {
		Field inlineLegacy `yaml:",inline"`
	}
	scalar := legacyyaml.Node{Kind: legacyyaml.ScalarNode, Tag: "!!str", Value: "hello"}
	var buf bytes.Buffer
	if err := Encode(&buf, holder{Field: inlineLegacy{Inner: &scalar}}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got, want := buf.String(), "inner: hello\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// A marshaler that fails only on its first call fails the write, because the
// walker's call is the first one (issue 1326).
type failFirstCall struct{ calls *int }

func (f failFirstCall) MarshalYAML() (interface{}, error) {
	*f.calls++
	if *f.calls == 1 {
		return nil, errMarshal
	}
	return "ok", nil
}

func TestEncode_MarshalerFailsOnce(t *testing.T) {
	calls := 0
	var buf bytes.Buffer
	err := Encode(&buf, map[string]any{"item": failFirstCall{calls: &calls}}, 2)
	if !errors.Is(err, errMarshal) {
		t.Fatalf("error = %v, want %v; output:\n%s", err, errMarshal, buf.String())
	}
}

// A field the encoder omits is never marshaled, so its marshaler is not called
// and its error does not fail the write (issue 1326).
func TestEncode_OmitsEmptyFieldBeforeMarshaling(t *testing.T) {
	type holder struct {
		Item failFirstCall `yaml:"item,omitempty"`
	}
	var buf bytes.Buffer
	if err := Encode(&buf, holder{}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got, want := buf.String(), "{}\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// An inline field's own omitempty does not reach what the encoder inlines, so a
// zero inline struct that still writes a legacy node is found (issue 1326).
type inlineLegacyMap struct {
	Item legacyMap `yaml:"item"`
}

func (inlineLegacyMap) MarshalYAML() (interface{}, error) {
	return "inline", nil
}

func TestEncode_LegacyNodeInInlineFieldWithOmitEmpty(t *testing.T) {
	type holder struct {
		Field inlineLegacyMap `yaml:",inline,omitempty"`
	}
	var buf bytes.Buffer
	if err := Encode(&buf, holder{Field: inlineLegacyMap{Item: legacyMap{}}}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got, want := buf.String(), "item: map\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// An inline struct whose pointer unmarshals itself is left out of the fields the
// encoder writes, so its children are not walked (issue 1326).
type inlineUnmarshaler struct {
	Item failFirstCall `yaml:"item"`
}

func (*inlineUnmarshaler) UnmarshalYAML(*yaml.Node) error {
	return nil
}

func TestEncode_LegacyNodeInInlineUnmarshalerIsNotWalked(t *testing.T) {
	type holder struct {
		Field inlineUnmarshaler `yaml:",inline"`
	}
	var buf bytes.Buffer
	if err := Encode(&buf, holder{}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got, want := buf.String(), "{}\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// An inline struct that implements only the archived package's UnmarshalYAML is
// still inlined by the maintained encoder, so the legacy node inside it has to
// be found. The archived encoder then leaves those fields out itself, which is
// what the base wrote (issue 1326).
type inlineLegacyUnmarshaler struct {
	Inner *legacyyaml.Node `yaml:"inner"`
}

func (*inlineLegacyUnmarshaler) UnmarshalYAML(*legacyyaml.Node) error {
	return nil
}

func TestEncode_LegacyNodeInInlineLegacyUnmarshaler(t *testing.T) {
	type holder struct {
		Field inlineLegacyUnmarshaler `yaml:",inline"`
	}
	scalar := legacyyaml.Node{Kind: legacyyaml.ScalarNode, Tag: "!!str", Value: "hello"}
	var buf bytes.Buffer
	if err := Encode(&buf, holder{Field: inlineLegacyUnmarshaler{Inner: &scalar}}, 2); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got, want := buf.String(), "{}\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}
