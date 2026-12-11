package utils

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractZipRejectsEntryOutsideDestination(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "escape.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("escape")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if err := ExtractZip(filepath.Join(dir, "out"), archive); err == nil {
		t.Fatal("ExtractZip() error = nil, want containment error")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("entry escaped destination: stat error = %v", err)
	}
}

func TestExtractTarGzRejectsEntryOutsideDestination(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "escape.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("escape")
	if err := tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	for _, c := range []interface{ Close() error }{tw, gw, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}

	if err := ExtractTarGz(filepath.Join(dir, "out"), archive); err == nil {
		t.Fatal("ExtractTarGz() error = nil, want containment error")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("entry escaped destination: stat error = %v", err)
	}
}

func TestExtractZipAllowsDestinationItselfEntry(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "dot.zip")
	writeZipEntry(t, archive, "./")
	dest := filepath.Join(dir, "out")
	if err := ExtractZip(dest, archive); err != nil {
		t.Fatalf("ExtractZip() error = %v", err)
	}
	if info, err := os.Stat(dest); err != nil || !info.IsDir() {
		t.Fatalf("destination not a directory: info = %v, err = %v", info, err)
	}
}

func writeZipEntry(t *testing.T, archive, name string) {
	t.Helper()
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, "/") {
		if _, err := w.Write([]byte("escape")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeTarEntry(t *testing.T, archive, name string) {
	t.Helper()
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("escape")
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	for _, c := range []interface{ Close() error }{tw, gw, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExtractZipAllowsNestedEntry(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "nested.zip")
	writeZipEntry(t, archive, "a/b/example.txt")
	dest := filepath.Join(dir, "out")
	if err := ExtractZip(dest, archive); err != nil {
		t.Fatalf("ExtractZip() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "a", "b", "example.txt")); err != nil {
		t.Fatalf("nested entry not extracted: %v", err)
	}
}

func TestExtractZipRejectsNestedAndDirectoryEscapes(t *testing.T) {
	for _, name := range []string{"a/../../escape.txt", "../escape/"} {
		dir := t.TempDir()
		archive := filepath.Join(dir, "escape.zip")
		writeZipEntry(t, archive, name)
		if err := ExtractZip(filepath.Join(dir, "out"), archive); err == nil {
			t.Fatalf("ExtractZip(%q) error = nil, want containment error", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
			t.Fatalf("entry %q escaped destination: stat error = %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "escape")); !os.IsNotExist(err) {
			t.Fatalf("entry %q escaped destination: stat error = %v", name, err)
		}
	}
}

func TestExtractRejectsEntryThroughSymlinkedDirectory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		archive string
		write   func(t *testing.T, archive, name string)
		extract func(dest, archive string) error
	}{
		{"zip", "escape.zip", writeZipEntry, ExtractZip},
		{"tar.gz", "escape.tar.gz", writeTarEntry, ExtractTarGz},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out")
			outside := filepath.Join(dir, "outside")
			if err := os.MkdirAll(dest, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(outside, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(dest, "link")); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(dir, tc.archive)
			tc.write(t, archive, "link/escape.txt")
			if err := tc.extract(dest, archive); err == nil {
				t.Fatal("extract error = nil, want containment error")
			}
			if _, err := os.Stat(filepath.Join(outside, "escape.txt")); !os.IsNotExist(err) {
				t.Fatalf("entry escaped through symlink: stat error = %v", err)
			}
		})
	}
}
