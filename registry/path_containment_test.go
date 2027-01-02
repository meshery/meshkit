package registry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/schemas/models/v1beta3"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/require"
)

func TestCreateVersionedDirectoryForModelAndComp_Containment(t *testing.T) {
	t.Run("valid model and version", func(t *testing.T) {
		storeDir := t.TempDir()
		modelDir, compDir, err := createVersionedDirectoryForModelAndComp("v1.38.0", "kubernetes", storeDir)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(storeDir, "kubernetes", "v1.38.0", defVersion), modelDir)
		require.Equal(t, filepath.Join(modelDir, "components"), compDir)
		_, err = os.Stat(compDir)
		require.NoError(t, err)
	})

	t.Run("rejects traversal model name or version", func(t *testing.T) {
		parent := t.TempDir()
		storeDir := filepath.Join(parent, "store")
		require.NoError(t, os.MkdirAll(storeDir, 0o755))

		for _, tc := range []struct {
			model   string
			version string
		}{
			{model: "../escaped", version: "v1.0.0"},
			{model: "kubernetes", version: "../../escaped"},
			{model: "a/b", version: "v1.0.0"},
			{model: "kubernetes", version: `..\escaped`},
			{model: "..", version: "v1.0.0"},
		} {
			_, _, err := createVersionedDirectoryForModelAndComp(tc.version, tc.model, storeDir)
			require.Error(t, err, "expected error for model=%q version=%q", tc.model, tc.version)
		}

		_, err := os.Stat(filepath.Join(parent, "escaped"))
		require.True(t, os.IsNotExist(err), "expected no directory created outside storeDir")
	})
}

func TestWriteComponentDefinitionSafely_Containment(t *testing.T) {
	t.Run("valid component kind writes inside compDirPath", func(t *testing.T) {
		compDir := t.TempDir()
		cd := component.ComponentDefinition{
			SchemaVersion: v1beta3.ComponentSchemaVersion,
			Version:       "v1.0.0",
			DisplayName:   "Pod",
			Component: component.Component{
				Kind:    "Pod",
				Version: "v1",
			},
		}
		alreadyExists, err := writeComponentDefinitionSafely(cd, compDir, "json")
		require.NoError(t, err)
		require.False(t, alreadyExists)
		_, err = os.Stat(filepath.Join(compDir, "Pod.json"))
		require.NoError(t, err)
	})

	t.Run("rejects hostile component kind with traversal or separators", func(t *testing.T) {
		parent := t.TempDir()
		compDir := filepath.Join(parent, "components")
		require.NoError(t, os.MkdirAll(compDir, 0o755))

		for _, kind := range []string{"../escaped", "sub/Pod", `..\escaped`, "..", "."} {
			cd := component.ComponentDefinition{
				SchemaVersion: v1beta3.ComponentSchemaVersion,
				Version:       "v1.0.0",
				Component: component.Component{
					Kind:    kind,
					Version: "v1",
				},
			}
			_, err := writeComponentDefinitionSafely(cd, compDir, "json")
			require.Error(t, err, "expected error for kind=%q", kind)
		}

		_, err := os.Stat(filepath.Join(parent, "escaped.json"))
		require.True(t, os.IsNotExist(err), "expected no file written outside compDir")
	})

	t.Run("empty component kind writes nothing and returns no error", func(t *testing.T) {
		compDir := t.TempDir()
		cd := component.ComponentDefinition{
			SchemaVersion: v1beta3.ComponentSchemaVersion,
			Version:       "v1.0.0",
			Component: component.Component{
				Kind:    "",
				Version: "v1",
			},
		}
		alreadyExists, err := writeComponentDefinitionSafely(cd, compDir, "json")
		require.NoError(t, err)
		require.False(t, alreadyExists)
		entries, err := os.ReadDir(compDir)
		require.NoError(t, err)
		require.Empty(t, entries)
	})
}

func TestCreateComponentsMetadataAndSVGs_Containment(t *testing.T) {
	model := ModelCSV{Model: "kubernetes", SVGColor: "<svg/>", SVGWhite: "<svg/>"}
	validComps := []ComponentCSV{{Component: "Pod"}}
	badComps := []ComponentCSV{{Component: "../escaped"}}

	t.Run("MDX style allows valid names and rejects traversal", func(t *testing.T) {
		baseDir := t.TempDir()
		_, err := CreateComponentsMetadataAndCreateSVGsForMDXStyle(model, validComps, baseDir, "icons")
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(baseDir, "icons", "pod", "icons", "color", "pod-color.svg"))
		require.NoError(t, err)

		_, err = CreateComponentsMetadataAndCreateSVGsForMDXStyle(model, validComps, baseDir, "../escaped")
		require.Error(t, err)
		_, err = CreateComponentsMetadataAndCreateSVGsForMDXStyle(model, badComps, baseDir, "icons")
		require.Error(t, err)
	})

	t.Run("MD style allows valid names and rejects traversal", func(t *testing.T) {
		baseDir := t.TempDir()
		_, err := CreateComponentsMetadataAndCreateSVGsForMDStyle(model, validComps, baseDir, "icons")
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(baseDir, "pod", "icons", "color", "pod-color.svg"))
		require.NoError(t, err)

		_, err = CreateComponentsMetadataAndCreateSVGsForMDStyle(model, badComps, baseDir, "icons")
		require.Error(t, err)
	})
}
