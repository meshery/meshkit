package registry

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/meshkit/encoding"
	"github.com/meshery/meshkit/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessRelationshipsWritesV1Beta2SchemaVersion(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("relationship-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	outputDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(outputDir, "kubernetes", "v1.0.0", "v1.0.0"), 0o755))

	helper := &RelationshipCSVHelper{
		Relationships: []RelationshipCSV{
			{
				Model:             "kubernetes",
				Version:           "v1.0.0",
				KIND:              "edge",
				Type:              "binding",
				Status:            "approved",
				SubType:           "firewall",
				PublishToRegistry: "true",
				Filename:          "edge-binding-firewall.json",
			},
		},
	}

	ProcessRelationships(helper, make(chan RelationshipCSV, 1), outputDir)

	relationshipPath := filepath.Join(outputDir, "kubernetes", "v1.0.0", "v1.0.0", "relationships", "edge-binding-firewall.json")
	relationshipBytes, err := os.ReadFile(relationshipPath)
	require.NoError(t, err)

	var document map[string]any
	require.NoError(t, encoding.Unmarshal(relationshipBytes, &document))
	assert.Equal(t, schema.RelationshipSchemaVersionV1Beta2, document["schemaVersion"])
}

func TestProcessRelationshipsReportsGeneratedFilenameOnce(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("relationship-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	outputDir := t.TempDir()
	for _, dir := range []string{"v1.0.0", filepath.Join("v1.1.0", "v1.0.0"), filepath.Join("v1.2.0", "v1.0.0")} {
		require.NoError(t, os.MkdirAll(filepath.Join(outputDir, "kubernetes", dir), 0o755))
	}

	helper := &RelationshipCSVHelper{
		Relationships: []RelationshipCSV{
			{RowIndex: 7, Model: "kubernetes", Version: "*", KIND: "edge", Type: "binding", SubType: "firewall"},
		},
	}

	updates := make(chan RelationshipCSV, 3)
	ProcessRelationships(helper, updates, outputDir)
	close(updates)

	var got []RelationshipCSV
	for update := range updates {
		got = append(got, update)
	}
	require.Len(t, got, 1)
	assert.Equal(t, 7, got[0].RowIndex)
	for _, version := range []string{"v1.1.0", "v1.2.0"} {
		assert.FileExists(t, filepath.Join(outputDir, "kubernetes", version, "v1.0.0", "relationships", got[0].Filename))
	}
}
