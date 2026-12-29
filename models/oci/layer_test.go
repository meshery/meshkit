package oci

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gcrv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
)

func readTarFile(t *testing.T, r io.Reader, wantName string) string {
	t.Helper()
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("reading tar entry: %v", err)
		}
		if strings.TrimPrefix(hdr.Name, "./") == wantName {
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatalf("reading %s from tar: %v", hdr.Name, err)
			}
			return string(data)
		}
	}
	t.Fatalf("file %q not found in tar archive", wantName)
	return ""
}

func TestBuildImageTarballLayerReadableAfterReturn(t *testing.T) {
	srcDir := t.TempDir()
	const wantContent = "hello oci layer\n"
	if err := os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte(wantContent), 0o600); err != nil {
		t.Fatalf("writing source file: %v", err)
	}

	img, err := BuildImage(srcDir)
	if err != nil {
		t.Fatalf("BuildImage failed: %v", err)
	}

	layers, err := img.Layers()
	if err != nil {
		t.Fatalf("img.Layers failed: %v", err)
	}
	if len(layers) != 1 {
		t.Fatalf("expected 1 layer, got %d", len(layers))
	}

	comp, err := layers[0].Compressed()
	if err != nil {
		t.Fatalf("layers[0].Compressed failed: %v", err)
	}
	compBytes, err := io.ReadAll(comp)
	_ = comp.Close()
	if err != nil {
		t.Fatalf("reading compressed layer: %v", err)
	}
	if len(compBytes) == 0 {
		t.Fatal("compressed layer is empty")
	}

	// Reading Uncompressed twice verifies the opener returns a fresh reader
	// backed by memory after createLayer has deleted its temp directory.
	for i := 1; i <= 2; i++ {
		uncomp, err := layers[0].Uncompressed()
		if err != nil {
			t.Fatalf("attempt %d: layers[0].Uncompressed failed: %v", i, err)
		}
		got := readTarFile(t, uncomp, "hello.txt")
		if err := uncomp.Close(); err != nil {
			t.Fatalf("attempt %d: closing uncompressed layer: %v", i, err)
		}
		if got != wantContent {
			t.Fatalf("attempt %d: got %q, want %q", i, got, wantContent)
		}
	}

	extracted := mutate.Extract(img)
	defer func() { _ = extracted.Close() }()
	if got := readTarFile(t, extracted, "hello.txt"); got != wantContent {
		t.Fatalf("mutate.Extract got %q, want %q", got, wantContent)
	}
}

func TestUnCompressOCIArtifactRoundTrip(t *testing.T) {
	srcDir := t.TempDir()
	const wantContent = "round-trip payload\n"
	if err := os.WriteFile(filepath.Join(srcDir, "payload.txt"), []byte(wantContent), 0o600); err != nil {
		t.Fatalf("writing source file: %v", err)
	}

	img, err := BuildImage(srcDir)
	if err != nil {
		t.Fatalf("BuildImage failed: %v", err)
	}

	artifactPath := filepath.Join(t.TempDir(), "artifact.tar")
	if err := SaveOCIArtifact(img, artifactPath, "test-artifact"); err != nil {
		t.Fatalf("SaveOCIArtifact failed: %v", err)
	}

	destDir := t.TempDir()
	if err := UnCompressOCIArtifact(artifactPath, destDir); err != nil {
		t.Fatalf("UnCompressOCIArtifact failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(destDir, "payload.txt"))
	if err != nil {
		t.Fatalf("reading extracted payload.txt: %v", err)
	}
	if string(got) != wantContent {
		t.Fatalf("extracted payload.txt = %q, want %q", string(got), wantContent)
	}
}

func TestUnCompressOCIArtifactEmptyImage(t *testing.T) {
	artifactPath := filepath.Join(t.TempDir(), "empty.tar")
	if err := SaveOCIArtifact(empty.Image, artifactPath, "empty-artifact"); err != nil {
		t.Fatalf("SaveOCIArtifact(empty.Image) failed: %v", err)
	}

	destDir := t.TempDir()
	err := UnCompressOCIArtifact(artifactPath, destDir)
	if err == nil {
		t.Fatal("expected error for 0-layer OCI image, got nil")
	}
	if gotCode := errors.GetCode(err); gotCode != ErrGettingLayerCode {
		t.Fatalf("got error code %q, want %q (err: %v)", gotCode, ErrGettingLayerCode, err)
	}
	if !strings.Contains(err.Error(), "no layers") {
		t.Fatalf("expected error containing %q, got %v", "no layers", err)
	}
}

type countingReadCloser struct {
	io.Reader
	closes int
}

func (c *countingReadCloser) Close() error {
	c.closes++
	return nil
}

type stubLayer struct {
	gcrv1.Layer
	rc io.ReadCloser
}

func (s stubLayer) Compressed() (io.ReadCloser, error) {
	return s.rc, nil
}

func buildGzipTar(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o600,
		Size: int64(len(content)),
	}); err != nil {
		t.Fatalf("writing tar header: %v", err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatalf("writing tar payload: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("closing tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("closing gzip writer: %v", err)
	}
	return buf.Bytes()
}

func TestUncompressFirstLayerClosesBlob(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		const wantContent = "close-check payload\n"
		blob := &countingReadCloser{Reader: bytes.NewReader(buildGzipTar(t, "ok.txt", wantContent))}
		destDir := t.TempDir()

		if err := uncompressFirstLayer([]gcrv1.Layer{stubLayer{rc: blob}}, destDir); err != nil {
			t.Fatalf("uncompressFirstLayer failed: %v", err)
		}
		if blob.closes != 1 {
			t.Fatalf("expected blob.Close() called once, got %d", blob.closes)
		}
		got, err := os.ReadFile(filepath.Join(destDir, "ok.txt"))
		if err != nil {
			t.Fatalf("reading extracted ok.txt: %v", err)
		}
		if string(got) != wantContent {
			t.Fatalf("extracted ok.txt = %q, want %q", string(got), wantContent)
		}
	})

	t.Run("untar_error", func(t *testing.T) {
		blob := &countingReadCloser{Reader: strings.NewReader("not a valid gzip tar")}
		err := uncompressFirstLayer([]gcrv1.Layer{stubLayer{rc: blob}}, t.TempDir())
		if err == nil {
			t.Fatal("expected error for invalid archive, got nil")
		}
		if gotCode := errors.GetCode(err); gotCode != ErrUnTaringLayerCode {
			t.Fatalf("got error code %q, want %q (err: %v)", gotCode, ErrUnTaringLayerCode, err)
		}
		if blob.closes != 1 {
			t.Fatalf("expected blob.Close() called once on error, got %d", blob.closes)
		}
	})
}

func TestUncompressFirstLayerPreservesExtractorErrorChain(t *testing.T) {
	blob := &countingReadCloser{Reader: bytes.NewReader(buildGzipTar(t, "../evil.txt", "evil"))}
	err := uncompressFirstLayer([]gcrv1.Layer{stubLayer{rc: blob}}, t.TempDir())
	if err == nil {
		t.Fatal("expected error for traversal entry, got nil")
	}
	if gotCode := errors.GetCode(err); gotCode != ErrUnTaringLayerCode {
		t.Fatalf("got error code %q, want %q (err: %v)", gotCode, ErrUnTaringLayerCode, err)
	}
	found := false
	for e := err; e != nil; {
		if errors.GetCode(e) == utils.ErrUnsafeArchivePathCode {
			found = true
			break
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			break
		}
		e = u.Unwrap()
	}
	if !found {
		t.Fatalf("extractor error code %q not preserved in chain: %v", utils.ErrUnsafeArchivePathCode, err)
	}
}
