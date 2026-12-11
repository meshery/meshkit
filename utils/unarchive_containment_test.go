package utils

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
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

func TestContainedPathAllowsDestinationItself(t *testing.T) {
	dest := t.TempDir()
	got, err := containedPath(dest, "./")
	if err != nil {
		t.Fatalf("containedPath() error = %v", err)
	}
	if got != dest {
		t.Fatalf("containedPath() = %q, want %q", got, dest)
	}
}
