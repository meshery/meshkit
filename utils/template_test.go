package utils

import (
	"bytes"
	"testing"
)

func TestSimplestTemplate(t *testing.T) {
	template := []byte("{{.namespace}}")
	result, err := MergeToTemplate(template, map[string]string{"namespace": "meshery"})
	if err != nil {
		t.Errorf("err = %v; want 'nil'", err)
	}
	if !bytes.Equal(result, []byte("meshery")) {
		t.Errorf("result = %s; want 'meshery'", result)
	}
}

func TestEmptyTemplate(t *testing.T) {
	template := []byte("")
	result, err := MergeToTemplate(template, map[string]string{"namespace": "meshery"})
	if err != nil {
		t.Errorf("err = %v; want 'nil'", err)
	}
	if !bytes.Equal(result, []byte("")) {
		t.Errorf("result = %s; want '' (empty string)", result)
	}
}

func TestEmptyDataMap(t *testing.T) {
	template := []byte("{{.namespace}}")
	result, err := MergeToTemplate(template, map[string]string{})
	if err != nil {
		t.Errorf("err = %v; want 'nil'", err)
	}
	if !bytes.Equal(result, []byte("")) {
		t.Errorf("result = %s; want '' (empty string)", result)
	}
}

func TestMultilineTemplate(t *testing.T) {
	template := `Meshery
{{.project}} is
best`
	expected := `Meshery
Meshery is
best`
	result, err := MergeToTemplate([]byte(template), map[string]string{"project": "Meshery"})
	if err != nil {
		t.Errorf("err = %v; want 'nil'", err)
	}
	if !bytes.Equal(result, []byte(expected)) {
		t.Errorf("result = %s; want '%s'", result, expected)
	}
}

func TestMergeToTemplateRendersPlainTextVerbatim(t *testing.T) {
	template := []byte("{{.text}} {{.url}} {{.quoted}}")
	result, err := MergeToTemplate(template, map[string]string{
		"text":   "a & b",
		"url":    "https://example.com/?a=1&b=2",
		"quoted": "\"meshery\"",
	})
	if err != nil {
		t.Fatalf("err = %v; want 'nil'", err)
	}
	expected := "a & b https://example.com/?a=1&b=2 \"meshery\""
	if !bytes.Equal(result, []byte(expected)) {
		t.Errorf("result = %s; want '%s'", result, expected)
	}
}

func TestMergeToTemplateMissingAndNilValues(t *testing.T) {
	tests := []struct {
		name     string
		template string
		data     interface{}
		expected string
		wantErr  bool
	}{
		{
			name:     "missing string key renders empty",
			template: "{{.key}}",
			data:     map[string]string{},
			expected: "",
		},
		{
			name:     "missing interface key renders no value",
			template: "{{.key}}",
			data:     map[string]interface{}{},
			expected: "<no value>",
		},
		{
			name:     "missing int key renders zero",
			template: "{{.key}}",
			data:     map[string]int{},
			expected: "0",
		},
		{
			name:     "present nil interface value renders no value",
			template: "{{.key}}",
			data:     map[string]interface{}{"key": nil},
			expected: "<no value>",
		},
		{
			name:     "nested field of missing interface key errors",
			template: "{{.key.field}}",
			data:     map[string]interface{}{},
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := MergeToTemplate([]byte(tt.template), tt.data)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("err = nil; want execution error")
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v; want 'nil'", err)
			}
			if !bytes.Equal(result, []byte(tt.expected)) {
				t.Errorf("result = %s; want '%s'", result, tt.expected)
			}
		})
	}
}
