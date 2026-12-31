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
		t.Errorf("err = %v; want 'nil'", err)
	}
	expected := "a & b https://example.com/?a=1&b=2 \"meshery\""
	if !bytes.Equal(result, []byte(expected)) {
		t.Errorf("result = %s; want '%s'", result, expected)
	}
}
