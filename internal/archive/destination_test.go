package archive

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDestinationWritesNestedFile(t *testing.T) {
	path := t.TempDir()
	dst, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := dst.Directory("./", 0755); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first version", "short"} {
		err := dst.File("chart/values.yaml", 0644, func(w io.Writer) error { _, err := io.WriteString(w, body); return err })
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(path, "chart", "values.yaml"))
		if err != nil || string(got) != body {
			t.Fatalf("read %q, %v; want %q", got, err, body)
		}
	}
	sentinel := errors.New("source read failed")
	if err := dst.File("partial", 0644, func(io.Writer) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("write error = %v, want %v", err, sentinel)
	}
}

func TestDestinationNormalizesLocalNames(t *testing.T) {
	path := t.TempDir()
	dst, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := dst.Directory("missing/../chart", 0755); err != nil {
		t.Fatal(err)
	}
	if err := dst.File("missing/../chart/values.yaml", 0644, func(w io.Writer) error {
		_, err := io.WriteString(w, "values")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(path, "chart", "values.yaml"))
	if err != nil || string(got) != "values" {
		t.Fatalf("read %q, %v; want values", got, err)
	}
	if _, err := os.Stat(filepath.Join(path, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of unused directory returned %v", err)
	}
}

func TestDestinationPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not preserve Unix permission bits")
	}
	for _, tc := range []struct {
		name              string
		dir, file         os.FileMode
		wantDir, wantFile os.FileMode
	}{
		{"default", 0, 0, 0755, 0644},
		{"explicit", 0700, 0600, 0700, 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir()
			dst, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()
			if err := dst.Directory("chart", tc.dir); err != nil {
				t.Fatal(err)
			}
			if err := dst.File("chart/values.yaml", tc.file, func(io.Writer) error { return nil }); err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]os.FileMode{"chart": tc.wantDir, "chart/values.yaml": tc.wantFile} {
				info, err := os.Stat(filepath.Join(path, filepath.FromSlash(name)))
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Errorf("%s permissions = %04o, want %04o", name, got, want)
				}
			}
		})
	}
}

// Check the destination API directly using existing filesystem objects.
// A refused path must be rejected before the writer can open or truncate it.
func TestDestinationRejectsOutOfRootWrites(t *testing.T) {
	path := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "untouched")
	const original = "sentinel"
	if err := os.WriteFile(outside, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	dst, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	t.Run("absolute", func(t *testing.T) {
		assertDestinationRejectsFile(t, dst, outside, outside, original)
		if err := dst.Directory(outsideDir, 0755); err == nil {
			t.Fatal("absolute directory was accepted")
		}
	})
	t.Run("existing symlink", func(t *testing.T) {
		if err := os.Symlink(outside, filepath.Join(path, "alias")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		assertDestinationRejectsFile(t, dst, "alias", outside, original)
	})
}

func assertDestinationRejectsFile(t *testing.T, dst *Destination, name, outside, original string) {
	t.Helper()
	called := false
	err := dst.File(name, 0600, func(io.Writer) error {
		called = true
		return nil
	})
	if err == nil || called {
		t.Errorf("out-of-root file returned %v, writer called: %v", err, called)
	}
	got, err := os.ReadFile(outside)
	if err != nil || string(got) != original {
		t.Errorf("read outside file %q, %v; want %q", got, err, original)
	}
}
