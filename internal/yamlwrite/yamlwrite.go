// Package yamlwrite writes Go values as YAML for the MeshKit packages that
// accept a value of any type from their callers.
package yamlwrite

import (
	"encoding"
	"io"
	"reflect"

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
func Encode(w io.Writer, in any, indent int) error {
	if holdsLegacyNode(reflect.ValueOf(in)) {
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

// holdsLegacyNode reports whether encoding v reaches a gopkg.in/yaml.v3 Node,
// following the same paths the encoder takes: pointers, interfaces, map keys
// and values, slice elements, the struct fields it writes, and the values
// MarshalYAML methods return.
func holdsLegacyNode(v reflect.Value) bool {
	if !v.IsValid() {
		return false
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return false
		}
	}
	if v.CanInterface() {
		switch value := v.Interface().(type) {
		case legacyyaml.Node, *legacyyaml.Node:
			return true
		case yaml.Node, *yaml.Node:
			return false
		case yaml.Marshaler:
			out, err := value.MarshalYAML()
			if err != nil {
				// The encoder calls MarshalYAML again and reports the error.
				return false
			}
			return holdsLegacyNode(reflect.ValueOf(out))
		case encoding.TextMarshaler:
			return false
		}
	}

	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return holdsLegacyNode(v.Elem())
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			if holdsLegacyNode(iter.Key()) || holdsLegacyNode(iter.Value()) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if holdsLegacyNode(v.Index(i)) {
				return true
			}
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			field := t.Field(i)
			if (!field.IsExported() && !field.Anonymous) || field.Tag.Get("yaml") == "-" {
				continue
			}
			if holdsLegacyNode(v.Field(i)) {
				return true
			}
		}
	}
	return false
}
