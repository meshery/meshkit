package encoding

import (
	"errors"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

func TestToYaml_MultiDocument(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "two documents",
			input: "name: first\n---\nname: second\n",
			want:  "name: first\n---\nname: second\n",
		},
		{
			name:  "three documents",
			input: "name: first\n---\nname: second\n---\nname: third\n",
			want:  "name: first\n---\nname: second\n---\nname: third\n",
		},
		{
			name:  "leading empty document",
			input: "---\nname: second\n",
			want:  "null\n---\nname: second\n",
		},
		{
			name:  "trailing empty document",
			input: "name: first\n---\n",
			want:  "name: first\n---\nnull\n",
		},
		{
			name:  "only empty document",
			input: "---\n",
			want:  "null\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ToYaml([]byte(tt.input))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(result) != tt.want {
				t.Errorf("output = %q, want %q", result, tt.want)
			}
		})
	}
}

func TestToYaml_InvalidSecondDocument(t *testing.T) {
	input := []byte("name: first\n---\na: b: c\n")

	_, err := ToYaml(input)
	if err == nil {
		t.Fatal("expected error for invalid second document, got nil")
	}
	var meshErr *meshkiterrors.Error
	if !errors.As(err, &meshErr) {
		t.Fatalf("expected meshkit error, got %T: %v", err, err)
	}
	if meshErr.Code != ErrYamlNodeInvalidFormatCode {
		t.Errorf("error code = %q, want %q", meshErr.Code, ErrYamlNodeInvalidFormatCode)
	}
}

func TestToYaml_NoContent(t *testing.T) {
	for _, input := range []string{"", "# comment only\n"} {
		if _, err := ToYaml([]byte(input)); err == nil {
			t.Errorf("ToYaml(%q) returned no error, want no-content error", input)
		}
	}
}
