// Package yamlwrite writes Go values as YAML for MeshKit's writers, in a form
// the YAML parsers MeshKit and its callers use can read back.
package yamlwrite

import (
	"bytes"
	"encoding"
	"io"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"
	legacyyaml "gopkg.in/yaml.v3"
)

// Encode writes in to w as one YAML document indented by indent spaces.
//
// It writes with go.yaml.in/yaml/v3, the maintained continuation of the
// archived gopkg.in/yaml.v3, whose emitter drops the line breaks at the start
// of a string (go-yaml issue 755).
//
// A MarshalYAML method may return a gopkg.in/yaml.v3 Node. go.yaml.in/yaml/v3
// does not know that type and would write the node's fields instead of the
// node, so a value that holds or returns such a node is written with
// gopkg.in/yaml.v3, as before, and keeps that library's emitter.
//
// A text that starts with a tab and spans lines is written double-quoted
// instead of as the literal block both emitters write for it, which no YAML
// parser of this module reads back; see readable.
//
// Write at indent 2. At any other indent, such as the 4 yaml.Marshal uses,
// both emitters give a block scalar inside a sequence item an indentation
// indicator its lines do not follow, so a text in a list that spans lines and
// starts with a space or a line break reads back wrong or not at all; the
// repair here does not cover that.
func Encode(w io.Writer, in any, indent int) error {
	out, err := Marshal(in, indent)
	if err != nil {
		return err
	}
	_, err = w.Write(out)
	return err
}

// Marshal returns in as one YAML document indented by indent spaces, written
// as Encode writes it.
func Marshal(in any, indent int) ([]byte, error) {
	var buf bytes.Buffer
	if err := emit(&buf, in, indent); err != nil {
		return nil, err
	}
	return readable(buf.Bytes(), indent), nil
}

// An Encoder writes a stream of YAML documents, each as Encode writes it.
type Encoder struct {
	w       io.Writer
	indent  int
	written bool
	// writeErr is the first error w returned. The stream may then hold part
	// of a document, so later documents are refused rather than appended to it.
	writeErr error
}

// NewEncoder returns an Encoder that writes to w with indent spaces.
func NewEncoder(w io.Writer, indent int) *Encoder {
	return &Encoder{w: w, indent: indent}
}

// Encode writes in as the next document of the stream. Documents after the
// first start with the "---" line that yaml.Encoder writes between them.
// After w fails once, Encode writes nothing more and returns that error.
func (e *Encoder) Encode(in any) error {
	if e.writeErr != nil {
		return e.writeErr
	}
	out, err := Marshal(in, e.indent)
	if err != nil {
		return err
	}
	if e.written {
		out = append([]byte("---\n"), out...)
	}
	if _, err := e.w.Write(out); err != nil {
		e.writeErr = err
		return err
	}
	e.written = true
	return nil
}

func emit(w io.Writer, in any, indent int) error {
	legacy, err := holdsLegacyNode(reflect.ValueOf(in))
	if err != nil {
		return err
	}
	if legacy {
		enc := legacyyaml.NewEncoder(w)
		enc.SetIndent(indent)
		if err := enc.Encode(in); err != nil {
			return err
		}
		return enc.Close()
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(indent)
	if err := enc.Encode(in); err != nil {
		return err
	}
	return enc.Close()
}

// QuoteTabLedBlock sets n to double-quoted style when the emitter would write
// it as a block scalar that cannot be read back, and reports whether it did.
//
// go.yaml.in/yaml/v3, gopkg.in/yaml.v3 and go.yaml.in/yaml/v4 write a block
// scalar's indentation indicator only when the text starts with a space or a
// line break (yaml/go-yaml issue 383). When it starts with a tab, the parsers
// of gopkg.in/yaml.v2 and both yaml.v3 modules meet the tab while still
// working out the block's indentation and reject the whole document ("found
// a tab character where an indentation space is expected"). A tab already
// rules out plain and single-quoted style, so double-quoted is the style the
// emitter picks whenever a block is not allowed. A text whose tabs come after
// its first character keeps its block.
func QuoteTabLedBlock(n *yaml.Node) bool {
	if n.Kind != yaml.ScalarNode || !strings.HasPrefix(n.Value, "\t") {
		return false
	}
	switch {
	case n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0:
		return false
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
	case !strings.Contains(n.Value, "\n"):
		// Without a style the encoder writes a block only for a text with a
		// line break.
		return false
	}
	n.Style = n.Style&yaml.TaggedStyle | yaml.DoubleQuotedStyle
	return true
}

// readable returns out, one document as an emitter wrote it, in a form the
// YAML parsers read back.
//
// A Go value cannot choose a string's style, so an unreadable block is found
// in the written text. A document that reads back is returned byte for byte.
// Otherwise out is read back as a node tree with its tabs stood in for,
// because they are what the parser rejects; QuoteTabLedBlock quotes those
// blocks and the tree is written again. The stand-in is a character out does
// not contain, and the emitters write tabs only inside scalars and comments,
// so every stand-in read back was a tab.
//
// The tree is trusted only if writing it again, stand-ins and all, gives out
// with the same stand-ins. A document can also be unreadable for another
// reason: at indent 4 the emitter gives a sequence item that starts with a
// space or a line break an indentation indicator its lines do not follow, and
// the stand-ins may then let the parser read a different tree.
//
// Whenever the repair cannot be made, out is returned as the emitter wrote
// it, as before the repair existed, so the repair adds no error.
func readable(out []byte, indent int) []byte {
	if bytes.IndexByte(out, '\t') < 0 {
		return out
	}
	var asWritten yaml.Node
	if err := yaml.Unmarshal(out, &asWritten); err == nil {
		return out
	}
	r, ok := absentRune(out)
	if !ok {
		return out
	}
	standIn := string(r)
	stoodIn := bytes.ReplaceAll(out, []byte("\t"), []byte(standIn))
	var doc yaml.Node
	if err := yaml.Unmarshal(stoodIn, &doc); err != nil {
		return out
	}
	if again, err := encodeNode(&doc, indent); err != nil || !bytes.Equal(again, stoodIn) {
		return out
	}
	if !restoreTabs(&doc, standIn) {
		return out
	}
	repaired, err := encodeNode(&doc, indent)
	if err != nil {
		return out
	}
	return repaired
}

func encodeNode(n *yaml.Node, indent int) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// absentRune returns the first rune of the Unicode private use area
// (U+E000 to U+F8FF) that out does not contain, and false when out holds them
// all. The emitters write such runes as they are, never as an escape, so one
// that is absent from the text is absent from what it reads back as too.
func absentRune(out []byte) (rune, bool) {
	for r := rune(0xE000); r <= 0xF8FF; r++ {
		if !bytes.ContainsRune(out, r) {
			return r, true
		}
	}
	return 0, false
}

// restoreTabs turns standIn back into tabs throughout the tree under n,
// quotes the blocks QuoteTabLedBlock finds, and reports whether it quoted any.
func restoreTabs(n *yaml.Node, standIn string) bool {
	n.Value = strings.ReplaceAll(n.Value, standIn, "\t")
	n.HeadComment = strings.ReplaceAll(n.HeadComment, standIn, "\t")
	n.LineComment = strings.ReplaceAll(n.LineComment, standIn, "\t")
	n.FootComment = strings.ReplaceAll(n.FootComment, standIn, "\t")
	quoted := QuoteTabLedBlock(n)
	for _, child := range n.Content {
		if restoreTabs(child, standIn) {
			quoted = true
		}
	}
	return quoted
}

// holdsLegacyNode reports whether encoding v reaches a gopkg.in/yaml.v3 Node,
// following the same paths the encoder takes: pointers, interfaces, map keys
// and values, slice elements, the struct fields it writes, the fields or
// entries of the fields it inlines, and the values MarshalYAML methods return.
//
// It returns the error a MarshalYAML method returns. The encoder calls that
// method again, so a method that fails once can succeed on the next call; the
// first error is the one the write has to report.
func holdsLegacyNode(v reflect.Value) (bool, error) {
	if !v.IsValid() {
		return false, nil
	}
	// A nil pointer or interface is written as null without a method call. A
	// nil named map or slice still reaches its MarshalYAML method, so it is
	// checked with the other values below.
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return false, nil
		}
	}
	if v.CanInterface() {
		switch value := v.Interface().(type) {
		case legacyyaml.Node, *legacyyaml.Node:
			return true, nil
		case yaml.Node, *yaml.Node:
			return false, nil
		case yaml.Marshaler:
			out, err := value.MarshalYAML()
			if err != nil {
				return false, err
			}
			return holdsLegacyNode(reflect.ValueOf(out))
		case encoding.TextMarshaler:
			return false, nil
		}
	}

	return holdsLegacyNodeChildren(v)
}

// holdsLegacyNodeChildren walks the values the encoder reaches from v without
// calling v's own MarshalYAML method: a map's keys and values, a slice's
// elements, and a struct's written fields.
func holdsLegacyNodeChildren(v reflect.Value) (bool, error) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return false, nil
		}
		return holdsLegacyNode(v.Elem())
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			if found, err := holdsLegacyNode(iter.Key()); found || err != nil {
				return found, err
			}
			if found, err := holdsLegacyNode(iter.Value()); found || err != nil {
				return found, err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if found, err := holdsLegacyNode(v.Index(i)); found || err != nil {
				return found, err
			}
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			field := t.Field(i)
			if !field.IsExported() && !field.Anonymous {
				continue
			}
			if yamlTag(field) == "-" {
				continue
			}
			value := v.Field(i)
			var found bool
			var err error
			if hasYamlOption(field, "inline") {
				// The encoder flattens an inline field and does not apply that
				// field's own omitempty to what it inlines.
				found, err = holdsLegacyNodeInlined(value)
			} else {
				// A field the encoder omits is never marshaled, so neither its
				// MarshalYAML method nor an error from it is reached.
				if isOmitted(field, value) {
					continue
				}
				found, err = holdsLegacyNode(value)
			}
			if found || err != nil {
				return found, err
			}
		}
	}
	return false, nil
}

// holdsLegacyNodeInlined walks a field tagged ",inline" the way the encoder
// inlines it, through the fields of a struct or the entries of a map, without
// calling the inline value's own MarshalYAML method.
func holdsLegacyNodeInlined(v reflect.Value) (bool, error) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return false, nil
		}
		v = v.Elem()
	}
	// A struct whose pointer unmarshals itself is left out of the fields the
	// encoder writes, so nothing inside it is reached. The interface that
	// matters is the maintained package's: a struct that implements only the
	// archived one still inlines its fields here, and when the node inside it
	// picks the archived encoder, that encoder leaves them out on its own.
	if v.Kind() == reflect.Struct {
		if reflect.PointerTo(v.Type()).Implements(unmarshalerType) {
			return false, nil
		}
	}
	return holdsLegacyNodeChildren(v)
}

var unmarshalerType = reflect.TypeOf((*yaml.Unmarshaler)(nil)).Elem()

// yamlTag returns the struct tag the encoder reads for the field: the yaml
// tag when there is one, and otherwise a bare tag that holds no colon.
func yamlTag(field reflect.StructField) string {
	tag := field.Tag.Get("yaml")
	if tag == "" && !strings.Contains(string(field.Tag), ":") {
		tag = string(field.Tag)
	}
	return tag
}

// hasYamlOption reports whether the field's yaml tag carries the option.
func hasYamlOption(field reflect.StructField, option string) bool {
	for _, flag := range strings.Split(yamlTag(field), ",")[1:] {
		if flag == option {
			return true
		}
	}
	return false
}

// isOmitted reports whether the encoder skips the field: it is tagged
// omitempty and holds the zero value for its type.
func isOmitted(field reflect.StructField, v reflect.Value) bool {
	return hasYamlOption(field, "omitempty") && isZero(v)
}

// isZero reports whether v holds the zero value for its type, as the encoder
// decides it for an omitempty field.
func isZero(v reflect.Value) bool {
	kind := v.Kind()
	if v.CanInterface() {
		if zeroer, ok := v.Interface().(yaml.IsZeroer); ok {
			if (kind == reflect.Pointer || kind == reflect.Interface) && v.IsNil() {
				return true
			}
			return zeroer.IsZero()
		}
	}
	switch kind {
	case reflect.String:
		return len(v.String()) == 0
	case reflect.Pointer, reflect.Interface:
		return v.IsNil()
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Struct:
		t := v.Type()
		for i := v.NumField() - 1; i >= 0; i-- {
			if t.Field(i).PkgPath != "" {
				continue
			}
			if !isZero(v.Field(i)) {
				return false
			}
		}
		return true
	}
	return false
}
