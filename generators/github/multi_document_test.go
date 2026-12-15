package github

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A source file can hold several CRDs separated by "---", as rook's
// deploy/examples/crds.yaml does behind a comment header and an empty first
// document. Every CRD in the file must become a component.
func TestProcessContentGeneratesAComponentForEveryCRDInAFile(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	path := filepath.Join(t.TempDir(), "crds.yaml")
	content := "# CRDs\n---\n---\n" + widgetCRD + "---\n" + gadgetCRD
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	var manifest bytes.Buffer
	if err := ProcessContent(&manifest, t.TempDir(), path); err != nil {
		t.Fatalf("ProcessContent: %v", err)
	}

	pkg := GitHubPackage{Name: "widgets", manifest: manifest.Bytes(), version: "v1.0.0"}
	comps, err := pkg.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents: %v", err)
	}

	kinds := []string{}
	for _, comp := range comps {
		kinds = append(kinds, comp.Component.Kind)
	}
	if want := []string{"Widget", "Gadget"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("generated components = %v, want %v", kinds, want)
	}
}
