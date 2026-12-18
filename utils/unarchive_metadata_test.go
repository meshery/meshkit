package utils

import (
	"archive/tar"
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
		{Name: name, Format: tar.FormatPAX, Typeflag: tar.TypeReg, Mode: 0644, Size: 2},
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
