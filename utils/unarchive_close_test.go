package utils

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type countingReadCloser struct {
	io.ReadCloser
	open *int
}

func (c countingReadCloser) Close() error {
	*c.open--
	return c.ReadCloser.Close()
}

func TestExtractZipClosesEachEntryBeforeTheNext(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "many.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	const entries = 20
	for i := 0; i < entries; i++ {
		w, err := zw.Create(fmt.Sprintf("models/f%d.yaml", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("kind: X\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	open, maxOpen := 0, 0
	original := openZipEntry
	t.Cleanup(func() { openZipEntry = original })
	openZipEntry = func(file *zip.File) (io.ReadCloser, error) {
		rc, err := original(file)
		if err != nil {
			return nil, err
		}
		open++
		maxOpen = max(maxOpen, open)
		return countingReadCloser{rc, &open}, nil
	}

	out := filepath.Join(dir, "out")
	if err := ExtractZip(out, archive); err != nil {
		t.Fatalf("ExtractZip() error = %v", err)
	}
	if maxOpen != 1 {
		t.Errorf("entries open at the same time = %d, want 1", maxOpen)
	}
	if open != 0 {
		t.Errorf("entries still open after ExtractZip returned = %d, want 0", open)
	}
	if _, err := os.Stat(filepath.Join(out, "models", fmt.Sprintf("f%d.yaml", entries-1))); err != nil {
		t.Errorf("last entry not extracted: %v", err)
	}
}

func TestExtractTarGzClosesOutputFileWhenCopyFails(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "one.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("kind: X\n")
	if err := tw.WriteHeader(&tar.Header{Name: "a.yaml", Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	for _, c := range []io.Closer{tw, gw, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}

	var outFile *os.File
	original := copyTarContent
	t.Cleanup(func() { copyTarContent = original })
	copyTarContent = func(dst io.Writer, _ io.Reader) (int64, error) {
		outFile, _ = dst.(*os.File)
		return 0, errors.New("copy failed")
	}

	if err := ExtractTarGz(filepath.Join(dir, "out"), archive); err == nil {
		t.Fatal("ExtractTarGz() error = nil, want the copy error")
	}
	if outFile == nil {
		t.Fatal("copyTarContent was not called with an *os.File")
	}
	if err := outFile.Close(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("output file left open after a failed copy: Close() = %v, want os.ErrClosed", err)
	}
}
