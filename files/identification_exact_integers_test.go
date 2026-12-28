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

func TestParseCompressedOCIArtifactIntoDesignKeepsWholeNumberForms(t *testing.T) {
	content := `{
  "name": "whole-number-forms",
  "schemaVersion": "designs.meshery.io/v1beta3",
  "version": "0.0.1",
  "components": [{
    "id": "22222222-2222-4222-8222-222222222222",
    "schemaVersion": "components.meshery.io/v1beta1",
    "version": "v1.0.0",
    "displayName": "web",
    "component": {"kind": "Deployment", "version": "apps/v1", "schema": "{}"},
    "configuration": {"spec": {"fraction": 9007199254740993.0, "exponent": 9.007199254740993e15, "uint64": 18446744073709551615}}
  }]
}`

	design, err := ParseCompressedOCIArtifactIntoDesign(ociDesignArchive(t, content))
	if err != nil {
		t.Fatalf("parse OCI design artifact: %v", err)
	}
	spec, ok := design.Components[0].Configuration["spec"].(map[string]interface{})
	if !ok {
		t.Fatalf("component configuration = %#v, want spec object", design.Components[0].Configuration)
	}
	if spec["fraction"] != int64(9007199254740993) {
		t.Fatalf("fractional whole number = %#v, want %d", spec["fraction"], int64(9007199254740993))
	}
	if spec["exponent"] != int64(9007199254740993) {
		t.Fatalf("exponent whole number = %#v, want %d", spec["exponent"], int64(9007199254740993))
	}
	if spec["uint64"] != uint64(18446744073709551615) {
		t.Fatalf("uint64 whole number = %#v, want %d", spec["uint64"], uint64(18446744073709551615))
	}
	out, err := json.Marshal(design)
	if err != nil {
		t.Fatalf("marshal parsed design: %v", err)
	}
	for _, want := range []string{
		`"fraction":9007199254740993`,
		`"exponent":9007199254740993`,
		`"uint64":18446744073709551615`,
	} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("JSON design did not keep %s exactly: %s", want, out)
		}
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

func TestParseCompressedOCIArtifactIntoDesignKeepsConfigurationsWithComponentIdentity(t *testing.T) {
	content := `{
  "name": "component-identity",
  "schemaVersion": "designs.meshery.io/v1beta3",
  "version": "0.0.1",
  "components": [{
    "id": "11111111-1111-4111-8111-111111111111",
    "schemaVersion": "components.meshery.io/v1beta1",
    "version": "v1.0.0",
    "displayName": "first",
    "component": {"kind": "Deployment", "version": "apps/v1", "schema": "{}"},
    "configuration": {"spec": {"large": 1e400}}
  }, {
    "id": "22222222-2222-4222-8222-222222222222",
    "schemaVersion": "components.meshery.io/v1beta1",
    "version": "v1.0.0",
    "displayName": "second",
    "component": {"kind": "Deployment", "version": "apps/v1", "schema": "{}"},
    "configuration": {"spec": {"replicas": 9007199254740993}}
  }]
}`

	design, err := ParseCompressedOCIArtifactIntoDesign(ociDesignArchive(t, content))
	if err != nil {
		t.Fatalf("parse OCI design artifact: %v", err)
	}
	if len(design.Components) != 2 {
		t.Fatalf("parsed components = %d, want 2", len(design.Components))
	}
	if got := design.Components[0].ID.String(); got != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("first component id = %s", got)
	}
	if got := design.Components[1].ID.String(); got != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("second component id = %s", got)
	}
	firstSpec, ok := design.Components[0].Configuration["spec"].(map[string]interface{})
	if !ok || firstSpec["large"] != "1e400" {
		t.Fatalf("first component configuration = %#v, want large: %q", design.Components[0].Configuration, "1e400")
	}
	if _, ok := firstSpec["replicas"]; ok {
		t.Fatalf("first component configuration has second component's replicas: %#v", firstSpec)
	}
	secondSpec, ok := design.Components[1].Configuration["spec"].(map[string]interface{})
	if !ok || secondSpec["replicas"] != int64(9007199254740993) {
		t.Fatalf("second component configuration = %#v, want replicas: %d", design.Components[1].Configuration, int64(9007199254740993))
	}
	if _, ok := secondSpec["large"]; ok {
		t.Fatalf("second component configuration has first component's large: %#v", secondSpec)
	}
}
