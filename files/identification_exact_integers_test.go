package files

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

func ociDesignArchive(t *testing.T, designContent string) []byte {
	t.Helper()

	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	if err := tw.WriteHeader(&tar.Header{Name: "design.yml", Mode: 0o644, Size: int64(len(designContent))}); err != nil {
		t.Fatalf("write design header: %v", err)
	}
	if _, err := tw.Write([]byte(designContent)); err != nil {
		t.Fatalf("write design content: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close layer tar: %v", err)
	}

	layerReader, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(layer.Bytes())), nil
	})
	if err != nil {
		t.Fatalf("create layer: %v", err)
	}
	img, err := mutate.AppendLayers(empty.Image, layerReader)
	if err != nil {
		t.Fatalf("append layer: %v", err)
	}
	ref, err := name.NewTag("design-exact-integers:latest")
	if err != nil {
		t.Fatalf("create tag: %v", err)
	}
	var archive bytes.Buffer
	if err := tarball.Write(ref, img, &archive); err != nil {
		t.Fatalf("write OCI tarball: %v", err)
	}
	return archive.Bytes()
}

func TestParseCompressedOCIArtifactIntoDesignKeepsExactJSONIntegers(t *testing.T) {
	content := `{
  "name": "exact-integers",
  "schemaVersion": "designs.meshery.io/v1beta3",
  "version": "0.0.1",
  "components": [{
    "id": "22222222-2222-4222-8222-222222222222",
    "schemaVersion": "components.meshery.io/v1beta1",
    "version": "v1.0.0",
    "displayName": "web",
    "component": {"kind": "Deployment", "version": "apps/v1", "schema": "{}"},
    "configuration": {"spec": {"replicas": 9007199254740993}}
  }]
}`

	design, err := ParseCompressedOCIArtifactIntoDesign(ociDesignArchive(t, content))
	if err != nil {
		t.Fatalf("parse OCI design artifact: %v", err)
	}
	out, err := json.Marshal(design)
	if err != nil {
		t.Fatalf("marshal parsed design: %v", err)
	}
	if !strings.Contains(string(out), `"replicas":9007199254740993`) {
		t.Fatalf("JSON design integer was rounded: %s", out)
	}
}

func TestParseCompressedOCIArtifactIntoDesignKeepsOutOfRangeLiteralString(t *testing.T) {
	content := `{
  "name": "out-of-range-number",
  "schemaVersion": "designs.meshery.io/v1beta3",
  "version": "0.0.1",
  "components": [{
    "id": "22222222-2222-4222-8222-222222222222",
    "schemaVersion": "components.meshery.io/v1beta1",
    "version": "v1.0.0",
    "displayName": "web",
    "component": {"kind": "Deployment", "version": "apps/v1", "schema": "{}"},
    "configuration": {"spec": {"large": 1e400, "negative": -9007199254740993}}
  }]
}`

	design, err := ParseCompressedOCIArtifactIntoDesign(ociDesignArchive(t, content))
	if err != nil {
		t.Fatalf("parse OCI design artifact with out-of-range literal: %v", err)
	}
	out, err := json.Marshal(design)
	if err != nil {
		t.Fatalf("marshal parsed design: %v", err)
	}
	if !strings.Contains(string(out), `"large":"1e400"`) {
		t.Fatalf("out-of-range exponent literal was not preserved as a string: %s", out)
	}
	if !strings.Contains(string(out), `"negative":-9007199254740993`) {
		t.Fatalf("negative large integer was not preserved: %s", out)
	}
}
