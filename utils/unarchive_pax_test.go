package utils

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtractTarGzSkipsPaxGlobalHeader pins the shape of a `git archive`
// tarball: its first entry is a pax global header ('g'), not a file. GitHub's
// source downloads are built by git archive, so rejecting that entry made every
// generator that unpacks one fail with "unsupported tar entry type 103"
// (meshery/meshkit#1289).
func TestExtractTarGzSkipsPaxGlobalHeader(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123456789abcdef"}}); err != nil {
		t.Fatalf("write pax global header: %v", err)
	}
	body := []byte("apiVersion: v2\nname: demo\nversion: 0.1.0\n")
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "chart/Chart.yaml", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatalf("write file header: %v", err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatalf("write file body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "src.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := ExtractTarGz(dest, archive); err != nil {
		t.Fatalf("ExtractTarGz: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "chart", "Chart.yaml"))
	if err != nil {
		t.Fatalf("read extracted file: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("extracted body = %q, want %q", got, body)
	}
}

// TestExtractTarGzKeepsALongName covers the extended-header case. FormatPAX
// makes the writer put a pax extended header ('x') before the file even when
// the path would fit ustar. Go's tar.Reader consumes that header itself, so
// the switch sees the file, and the long path must come out whole.
func TestExtractTarGzKeepsALongName(t *testing.T) {
	long := "chart/" + strings.Repeat("a", 120) + "/values.yaml"

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("replicaCount: 1\n")
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Format: tar.FormatPAX, Name: long, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatalf("write long-name header: %v", err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatalf("write file body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "src.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := ExtractTarGz(dest, archive); err != nil {
		t.Fatalf("ExtractTarGz: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(long)))
	if err != nil {
		t.Fatalf("read extracted file: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("extracted body = %q, want %q", got, body)
	}
}
