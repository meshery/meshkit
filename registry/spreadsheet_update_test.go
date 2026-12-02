package registry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeCSVFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

const (
	validModelsCSV = ",,,\n" +
		"registrant,model,modelDisplayName,category\n" +
		"meshery,kubernetes,Kubernetes,Orchestration & Management\n"
	validComponentsCSV = ",,\n" +
		"registrant,model,component\n" +
		"meshery,kubernetes,Pod\n"
)

// A header-only Relationships.csv (exported before any relationship exists)
// must not stop generation: relationships are optional, so GetCsv succeeds
// and leaves the relationship path empty.
func TestGetCsvWithHeaderOnlyRelationships(t *testing.T) {
	dir := t.TempDir()
	modelPath := writeCSVFile(t, dir, "Models.csv", validModelsCSV)
	componentPath := writeCSVFile(t, dir, "Components.csv", validComponentsCSV)
	writeCSVFile(t, dir, "Relationships.csv", "Model,Version,kind,type,subType\n")

	gotModel, gotComponent, gotRelationship, err := GetCsv(dir)
	require.NoError(t, err)
	assert.Equal(t, modelPath, gotModel)
	assert.Equal(t, componentPath, gotComponent)
	assert.Empty(t, gotRelationship)
}

// A populated Relationships.csv is still discovered by its headers.
func TestGetCsvWithPopulatedRelationships(t *testing.T) {
	dir := t.TempDir()
	writeCSVFile(t, dir, "Models.csv", validModelsCSV)
	writeCSVFile(t, dir, "Components.csv", validComponentsCSV)
	relationshipPath := writeCSVFile(t, dir, "Relationships.csv", "Model,Version,kind,type,subType\nkubernetes,v1.0.0,edge-binding,firewall,\n")

	_, _, gotRelationship, err := GetCsv(dir)
	require.NoError(t, err)
	assert.Equal(t, relationshipPath, gotRelationship)
}

// A header-only CSV whose single row carries no recognizable column names
// is skipped rather than failing the directory, leaving the optional
// relationship path empty.
func TestGetCsvWithUnclassifiableHeaderOnlyFile(t *testing.T) {
	dir := t.TempDir()
	writeCSVFile(t, dir, "Models.csv", validModelsCSV)
	writeCSVFile(t, dir, "Components.csv", validComponentsCSV)
	writeCSVFile(t, dir, "Relationships.csv", ",,,,\n")

	_, _, gotRelationship, err := GetCsv(dir)
	require.NoError(t, err)
	assert.Empty(t, gotRelationship)
}

func TestGetCSVHeaderOnlyFile(t *testing.T) {
	dir := t.TempDir()
	path := writeCSVFile(t, dir, "Relationships.csv", "Model,Version,kind,type,subType\n")

	headers, secondRow, err := getCSVHeader(path)
	require.NoError(t, err)
	assert.Equal(t, []string{"Model", "Version", "kind", "type", "subType"}, headers)
	assert.Empty(t, secondRow)
}
