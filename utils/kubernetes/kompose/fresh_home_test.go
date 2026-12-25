package kompose

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const webCompose = "services:\n  web:\n    image: nginx\n    ports: [\"80:80\"]\n"

func emptyHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

// A server that has never written to ~/.meshery must still import a Compose
// file; Meshery Cloud rejected every one as an unsupported file until the
// folder was made by hand. Review of meshery/meshkit pull request 1344 asked
// for the folder to be owner-only, since a Compose file can hold secrets.
func TestConvertCreatesMissingMesheryFolder(t *testing.T) {
	mesheryDir := filepath.Join(emptyHome(t), ".meshery")

	result, err := Convert(DockerComposeFile(webCompose))
	if err != nil {
		t.Fatalf("Convert with no ~/.meshery: %v", err)
	}
	if !strings.Contains(result, "kind: Deployment") || !strings.Contains(result, "image: nginx") {
		t.Errorf("Convert did not return a Deployment running nginx:\n%s", result)
	}

	left, err := os.ReadDir(mesheryDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("working files left in ~/.meshery: %v", left)
	}

	info, err := os.Stat(mesheryDir)
	if err != nil {
		t.Fatal(err)
	}
	// Windows reports no Unix permission bits.
	if mode := info.Mode().Perm(); runtime.GOOS != "windows" && mode != 0700 {
		t.Errorf("~/.meshery mode = %o, want 700", mode)
	}
}

// A process killed during a conversion leaves temp.data behind. The next
// conversion must read only its own input (review of meshery/meshkit pull
// request 1344).
func TestConvertIgnoresInputLeftByInterruptedConversion(t *testing.T) {
	mesheryDir := filepath.Join(emptyHome(t), ".meshery")
	if err := os.Mkdir(mesheryDir, 0700); err != nil {
		t.Fatal(err)
	}
	leftover := "services:\n  abandoned:\n    image: redis\n    ports: [\"6379:6379\"]\n"
	if err := os.WriteFile(filepath.Join(mesheryDir, "temp.data"), []byte(leftover), 0600); err != nil {
		t.Fatal(err)
	}

	result, err := Convert(DockerComposeFile(webCompose))
	if err != nil {
		t.Fatalf("Convert after an interrupted conversion: %v", err)
	}
	if !strings.Contains(result, "image: nginx") || strings.Contains(result, "abandoned") {
		t.Errorf("Convert did not return only the web service:\n%s", result)
	}
}

// Cleanup must also run when the input cannot be written (review of
// meshery/meshkit pull request 1344). A folder in the place of temp.data makes
// that write fail for any user, root included.
func TestConvertCleansUpWhenInputCannotBeWritten(t *testing.T) {
	mesheryDir := filepath.Join(emptyHome(t), ".meshery")
	if err := os.MkdirAll(filepath.Join(mesheryDir, "temp.data", "blocker"), 0700); err != nil {
		t.Fatal(err)
	}

	if _, err := Convert(DockerComposeFile(webCompose)); err == nil {
		t.Fatal("Convert succeeded although its input could not be written")
	}
	if _, err := os.Stat(filepath.Join(mesheryDir, ".env")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf(".env was not removed after the failed write: %v", err)
	}
}
