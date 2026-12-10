package registry

import (
	"io"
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
// and returns the local path. Returning an empty path would make
// NewRelationshipCSVHelper download the remote sheet instead of using the
// local file, which parses to zero relationships.
func TestGetCsvWithHeaderOnlyRelationships(t *testing.T) {
	dir := t.TempDir()
	modelPath := writeCSVFile(t, dir, "Models.csv", validModelsCSV)
	componentPath := writeCSVFile(t, dir, "Components.csv", validComponentsCSV)
	relationshipPath := writeCSVFile(t, dir, "Relationships.csv", "Model,Version,kind,type,subType\n")

	gotModel, gotComponent, gotRelationship, err := GetCsv(dir)
	require.NoError(t, err)
	assert.Equal(t, modelPath, gotModel)
	assert.Equal(t, componentPath, gotComponent)
	assert.Equal(t, relationshipPath, gotRelationship)
}

// A header-only Relationships.csv parses locally to zero relationships:
// the helper keeps the local path instead of downloading the remote sheet,
// and parsing succeeds with no relationships.
func TestHeaderOnlyRelationshipsParseLocally(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("spreadsheet-update-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	dir := t.TempDir()
	path := writeCSVFile(t, dir, "Relationships.csv", "Model,Version,kind,type,subType\n")

	helper, err := NewRelationshipCSVHelper("", "Relationships", 0, path)
	require.NoError(t, err)
	assert.Equal(t, path, helper.CSVPath)

	require.NoError(t, helper.ParseRelationshipsSheet(""))
	assert.Empty(t, helper.Relationships)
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

// A single data row with no header is malformed, not header-only: parsing
// must fail instead of silently yielding zero relationships.
func TestSingleDataRowRelationshipsFails(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("spreadsheet-update-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	for name, row := range map[string]string{
		"plain data row":         "kubernetes,v1.0.0,edge-binding,firewall,\n",
		"data row starting kind": "kind,v1.0.0,edge-binding,firewall,\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeCSVFile(t, dir, "Relationships.csv", row)

			helper, err := NewRelationshipCSVHelper("", "Relationships", 0, path)
			require.NoError(t, err)

			assert.Error(t, helper.ParseRelationshipsSheet(""))
		})
	}
}
