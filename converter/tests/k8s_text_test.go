package converter_test

import (
	"encoding/json"
	"testing"

	"github.com/meshery/meshkit/converter"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

// Texts in a design must come out of the exported manifest unchanged, also when
// they start with a line break or, like the recipe lines of a Makefile, with a
// tab.
func TestK8sConverter_KeepsText(t *testing.T) {
	tests := []struct{ name, text string }{
		{"no line break first", "abc\ndef\n"},
		{"line break first", "\nabc\ndef\n"},
		{"two line breaks first", "\n\nabc\n"},
		{"line break and spaces first", "\n  abc\ndef\n"},
		{"line break first, none last", "\nabc"},
		{"only a line break", "\n"},
		{"script", "\n#!/bin/sh\necho hi\n"},
		{"tab first", "\tgo build ./...\n\tgo test ./...\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			design, err := json.Marshal(map[string]any{
				"name":    "demo",
				"version": "0.0.1",
				"components": []any{map[string]any{
					"displayName":   "demo",
					"component":     map[string]any{"kind": "ConfigMap", "version": "v1"},
					"configuration": map[string]any{"data": map[string]any{"text": tt.text}},
				}},
			})
			if err != nil {
				t.Fatalf("failed to build the design: %v", err)
			}

			manifest, err := (&converter.K8sConverter{}).Convert(string(design))
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}

			var cm corev1.ConfigMap
			if err := yaml.Unmarshal([]byte(manifest), &cm); err != nil {
				t.Fatalf("the manifest can't be read: %v\n%s", err, manifest)
			}
			if got := cm.Data["text"]; got != tt.text {
				t.Errorf("text = %q, want %q", got, tt.text)
			}
		})
	}
}
