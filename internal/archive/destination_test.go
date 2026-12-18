package archive

import (
	"errors"
	"io"
	"os"
	"path/filepath"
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
