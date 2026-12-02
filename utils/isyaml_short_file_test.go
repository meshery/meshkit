package utils

import (
	"os"
	"path/filepath"
	"testing"
)

// A YAML file shorter than the 512-byte sniff window must still be detected
// as YAML. readData used to hand the whole zero-padded 512-byte buffer to
// http.DetectContentType, so the padding made every short text file look
// binary.
func TestIsYamlShortFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.yaml")
	content := "schemaVersion: models.meshery.io/v1beta1\nname: tiny\nversion: v1.0.0\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !IsYaml(path) {
		t.Fatalf("IsYaml(%q) = false for a %d-byte YAML file, want true", path, len(content))
	}
}

func TestIsYamlEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(path, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	if IsYaml(path) {
		t.Fatalf("IsYaml(%q) = true for a 0-byte file, want false", path)
	}
}
