package encoding

import "testing"

func TestToYaml_MultiDocument(t *testing.T) {
	input := []byte("name: first\n---\nname: second\n")

	result, err := ToYaml(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := "name: first\n---\nname: second\n"
	if string(result) != want {
		t.Errorf("output = %q, want %q", result, want)
	}
}

func TestToYaml_ThreeDocuments(t *testing.T) {
	input := []byte("name: first\n---\nname: second\n---\nname: third\n")

	result, err := ToYaml(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := "name: first\n---\nname: second\n---\nname: third\n"
	if string(result) != want {
		t.Errorf("output = %q, want %q", result, want)
	}
}

func TestToYaml_InvalidSecondDocument(t *testing.T) {
	input := []byte("name: first\n---\na: b: c\n")

	if _, err := ToYaml(input); err == nil {
		t.Fatal("expected error for invalid second document, got nil")
	}
}
