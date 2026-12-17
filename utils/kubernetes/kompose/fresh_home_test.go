package kompose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A server that has never written to ~/.meshery must still import a Compose
// file; Meshery Cloud rejected every one as an unsupported file until the
// folder was made by hand.
func TestConvertCreatesMissingMesheryFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	result, err := Convert(DockerComposeFile("services:\n  web:\n    image: nginx\n    ports: [\"80:80\"]\n"))
	if err != nil {
		t.Fatalf("Convert with no ~/.meshery: %v", err)
	}
	if !strings.Contains(result, "kind: Deployment") || !strings.Contains(result, "image: nginx") {
		t.Errorf("Convert did not return a Deployment running nginx:\n%s", result)
	}

	left, err := os.ReadDir(filepath.Join(home, ".meshery"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("working files left in ~/.meshery: %v", left)
	}
}
