package utils

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// git archive writes a pax global header (type 'g') before the first entry.
// ExtractTarGz must skip it and extract the rest instead of failing.
func TestExtractTarGzSkipsPaxGlobalHeader(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "src.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		Name:       "pax_global_header",
		PAXRecords: map[string]string{"comment": "3f1c2a9e0b7d4c6a8e5f1b2d3c4a5e6f7a8b9c0d"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "chart/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
		t.Fatal(err)
	}
	body := []byte("apiVersion: v2\nname: demo\nversion: 0.1.0\n")
	if err := tw.WriteHeader(&tar.Header{Name: "chart/Chart.yaml", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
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

	out := filepath.Join(dir, "out")
	if err := ExtractTarGz(out, archive); err != nil {
		t.Fatalf("ExtractTarGz() error = %v, want nil", err)
	}
	got, err := os.ReadFile(filepath.Join(out, "chart", "Chart.yaml"))
	if err != nil {
		t.Fatalf("chart/Chart.yaml not extracted: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("chart/Chart.yaml = %q, want %q", got, body)
	}
	if _, err := os.Stat(filepath.Join(out, "pax_global_header")); !os.IsNotExist(err) {
		t.Errorf("pax_global_header written to the destination (Stat error = %v), want it skipped", err)
	}
}
