package utils

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractFileTarMetadata(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "chart.tgz")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	name := strings.Repeat("a", 133)
	for _, h := range []*tar.Header{
		{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "commit"}},
		{Name: "./", Typeflag: tar.TypeDir, Mode: 0755},
		{Name: "unused/../" + name, Format: tar.FormatPAX, Typeflag: tar.TypeReg, Mode: 0644, Size: 2},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(tw, "ok"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []io.Closer{tw, gz, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(base, "output")
	if err := ExtractFile(src, out); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("extracted entries = %v, want only %q", entries, name)
	}
	data, err := os.ReadFile(filepath.Join(out, name))
	if err != nil || string(data) != "ok" {
		t.Fatalf("read %q, %v", data, err)
	}
}

func TestExtractZipWritesSymlinkEntryAsRegularFile(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "repo.zip")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	h := &zip.FileHeader{Name: "unused/../repo/link", Method: zip.Store}
	h.SetMode(os.ModeSymlink | 0777)
	w, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "../outside"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []io.Closer{zw, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(base, "output")
	if err := ExtractZip(out, src); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(out, "repo", "link")
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("mode = %v, want regular file", info.Mode())
	}
	data, err := os.ReadFile(link)
	if err != nil || string(data) != "../outside" {
		t.Fatalf("read %q, %v", data, err)
	}
}
