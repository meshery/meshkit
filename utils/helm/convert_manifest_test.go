package helm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	widgetManifest = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    kind: Widget
`
	gadgetManifest = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: gadgets.example.com
spec:
  group: example.com
  names:
    kind: Gadget
`
)

// manifestNames returns metadata.name of every resource in manifest, in order.
// The empty document a trailing separator leaves behind is not a resource.
func manifestNames(t *testing.T, manifest []byte) []string {
	t.Helper()

	names := []string{}
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return names
		}
		if err != nil {
			t.Fatalf("converted manifest is not valid YAML: %v\n%s", err, manifest)
		}
		if doc == nil {
			continue
		}
		metadata, _ := doc["metadata"].(map[string]any)
		name, _ := metadata["name"].(string)
		names = append(names, name)
	}
}

// A manifest file often holds several resources separated by "---" (rook's
// deploy/examples/crds.yaml holds every Ceph CRD). Each of them must reach the
// converted manifest, not only the first one.
func TestConvertToK8sManifestKeepsEveryDocumentOfAFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name:    "single document",
			content: widgetManifest,
			want:    []string{"widgets.example.com"},
		},
		{
			name:    "two documents",
			content: widgetManifest + "---\n" + gadgetManifest,
			want:    []string{"widgets.example.com", "gadgets.example.com"},
		},
		{
			// The layout of rook's crds.yaml: a comment header followed by two
			// separators, which leaves the first document empty.
			name:    "empty document before the first resource",
			content: "# CRDs\n---\n---\n" + widgetManifest + "---\n" + gadgetManifest,
			want:    []string{"widgets.example.com", "gadgets.example.com"},
		},
		{
			name:    "empty documents between and after resources",
			content: widgetManifest + "---\n---\n" + gadgetManifest + "---\n",
			want:    []string{"widgets.example.com", "gadgets.example.com"},
		},
		{
			name:    "windows line endings",
			content: strings.ReplaceAll(widgetManifest+"---\n"+gadgetManifest, "\n", "\r\n"),
			want:    []string{"widgets.example.com", "gadgets.example.com"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crds.yaml")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatalf("failed to write manifest: %v", err)
			}

			var manifest bytes.Buffer
			if err := ConvertToK8sManifest(path, "", &manifest); err != nil {
				t.Fatalf("ConvertToK8sManifest returned an error: %v", err)
			}

			if got := manifestNames(t, manifest.Bytes()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("converted resources = %v, want %v", got, tt.want)
			}
		})
	}
}

// A document that cannot be parsed as a mapping is reported, and nothing of its
// file is written: a directory walk that logs the error and goes on must not
// pass on the resources read before it as if the file were complete.
func TestConvertToK8sManifestWritesNothingOfAFileItCannotRead(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{
			name:    "corrupt later document",
			content: widgetManifest + "---\n" + gadgetManifest + "---\nkind: [unclosed\n",
		},
		{
			name:    "top-level list",
			content: widgetManifest + "---\n- name: a\n- name: b\n",
		},
		{
			name:    "top-level scalar",
			content: "just some text\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crds.yaml")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatalf("failed to write manifest: %v", err)
			}

			var manifest bytes.Buffer
			if err := ConvertToK8sManifest(path, "", &manifest); err == nil {
				t.Fatal("ConvertToK8sManifest returned no error")
			}
			if manifest.Len() != 0 {
				t.Errorf("wrote %q, want nothing", manifest.String())
			}
		})
	}
}

// A file without resources, only comments or empty documents, writes nothing
// and is no error (a single Unmarshal used to write a "null" document).
func TestConvertToK8sManifestWritesNothingForAFileWithoutResources(t *testing.T) {
	for name, content := range map[string]string{
		"empty file":      "",
		"only a comment":  "# nothing here yet\n",
		"empty documents": "---\n---\n# end\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crds.yaml")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatalf("failed to write manifest: %v", err)
			}

			var manifest bytes.Buffer
			if err := ConvertToK8sManifest(path, "", &manifest); err != nil {
				t.Fatalf("ConvertToK8sManifest returned an error: %v", err)
			}
			if manifest.Len() != 0 {
				t.Errorf("wrote %q, want nothing", manifest.String())
			}
		})
	}
}
