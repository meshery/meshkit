package registration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/meshkit/models/meshmodel/entity"
)

type recordingErrStore struct{ errs []error }

func (r *recordingErrStore) AddInvalidDefinition(string, error) {}
func (r *recordingErrStore) InsertEntityRegError(_ string, _ string, _ entity.EntityType, _ string, err error) {
	r.errs = append(r.errs, err)
}

// A model package whose model definition is a short YAML file (under 512
// bytes) must be importable, just like the same definition written in JSON.
func TestDirPkgUnitAcceptsShortYAMLModel(t *testing.T) {
	dir := t.TempDir()
	model := "schemaVersion: models.meshery.io/v1beta1\n" +
		"name: tiny\n" +
		"displayName: Tiny\n" +
		"version: v1.0.0\n" +
		"model:\n  version: v1.0.0\n"
	if err := os.WriteFile(filepath.Join(dir, "model.yaml"), []byte(model), 0o644); err != nil {
		t.Fatal(err)
	}

	store := &recordingErrStore{}
	pkg, err := NewDir(dir).PkgUnit(store)
	if err != nil {
		t.Fatalf("PkgUnit() error = %v; registration errors: %v", err, store.errs)
	}
	if pkg.Model.Name != "tiny" {
		t.Fatalf("PkgUnit() model name = %q, want %q", pkg.Model.Name, "tiny")
	}
}
