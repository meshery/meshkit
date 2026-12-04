package registry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	_model "github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubPackage struct {
	name      string
	version   string
	sourceURL string
	comps     []component.ComponentDefinition
}

func (s stubPackage) GenerateComponents(string) ([]component.ComponentDefinition, error) {
	out := make([]component.ComponentDefinition, len(s.comps))
	copy(out, s.comps)
	return out, nil
}

func (s stubPackage) GetVersion() string   { return s.version }
func (s stubPackage) GetSourceURL() string { return s.sourceURL }
func (s stubPackage) GetName() string      { return s.name }

func makeTestComponent(kind, apiVersion string) component.ComponentDefinition {
	return component.ComponentDefinition{
		DisplayName: kind,
		Component: component.Component{
			Kind:    kind,
			Version: apiVersion,
			Schema:  `{"type":"object"}`,
		},
	}
}

func readWrittenComponents(t *testing.T, dir string) map[string]component.ComponentDefinition {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	result := make(map[string]component.ComponentDefinition, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, readErr)
		var def component.ComponentDefinition
		require.NoError(t, json.Unmarshal(data, &def), "file %s should unmarshal", entry.Name())
		result[entry.Name()] = def
	}
	return result
}

func TestGenerateComponentsFromPkg_SameKindDifferentGroups(t *testing.T) {
	tests := []struct {
		name     string
		comps    []component.ComponentDefinition
		expected map[string]string
	}{
		{
			name: "gateway_first_then_linkerd",
			comps: []component.ComponentDefinition{
				makeTestComponent("Gateway", "gateway.networking.k8s.io/v1"),
				makeTestComponent("Gateway", "policy.linkerd.io/v1alpha1"),
			},
			expected: map[string]string{
				"Gateway.json":                   "gateway.networking.k8s.io/v1",
				"Gateway.policy.linkerd.io.json": "policy.linkerd.io/v1alpha1",
			},
		},
		{
			name: "linkerd_first_then_gateway",
			comps: []component.ComponentDefinition{
				makeTestComponent("Gateway", "policy.linkerd.io/v1alpha1"),
				makeTestComponent("Gateway", "gateway.networking.k8s.io/v1"),
			},
			expected: map[string]string{
				"Gateway.json":                           "policy.linkerd.io/v1alpha1",
				"Gateway.gateway.networking.k8s.io.json": "gateway.networking.k8s.io/v1",
			},
		},
		{
			name: "crossplane_usage_both_groups",
			comps: []component.ComponentDefinition{
				makeTestComponent("Usage", "apiextensions.crossplane.io/v1alpha1"),
				makeTestComponent("Usage", "protection.crossplane.io/v1beta1"),
			},
			expected: map[string]string{
				"Usage.json":                          "apiextensions.crossplane.io/v1alpha1",
				"Usage.protection.crossplane.io.json": "protection.crossplane.io/v1beta1",
			},
		},
		{
			name: "three_groups_same_kind",
			comps: []component.ComponentDefinition{
				makeTestComponent("Gateway", "gateway.networking.k8s.io/v1"),
				makeTestComponent("Gateway", "policy.linkerd.io/v1alpha1"),
				makeTestComponent("Gateway", "networking.istio.io/v1beta1"),
			},
			expected: map[string]string{
				"Gateway.json":                     "gateway.networking.k8s.io/v1",
				"Gateway.policy.linkerd.io.json":   "policy.linkerd.io/v1alpha1",
				"Gateway.networking.istio.io.json": "networking.istio.io/v1beta1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compDir := t.TempDir()
			pkg := stubPackage{name: "test-pkg", version: "1.0.0", comps: tt.comps}
			modelDef := _model.ModelDefinition{Name: "test-model"}

			total, written, err := GenerateComponentsFromPkg(pkg, compDir, "v1.0.0", modelDef, "")
			require.NoError(t, err)
			assert.Equal(t, len(tt.comps), total)
			assert.Equal(t, len(tt.expected), written)

			files := readWrittenComponents(t, compDir)
			require.Len(t, files, len(tt.expected))
			for filename, expectedVersion := range tt.expected {
				def, ok := files[filename]
				require.True(t, ok, "expected file %s to exist", filename)
				assert.Equal(t, expectedVersion, def.Component.Version)
			}
		})
	}
}

func TestGenerateComponentsFromPkg_SameKindSameGroupSkippedAndIdempotent(t *testing.T) {
	compDir := t.TempDir()
	modelDef := _model.ModelDefinition{Name: "test-model"}

	// Two served versions in the same group plus one CRD in a distinct group.
	firstPass := stubPackage{
		name:    "test-pkg",
		version: "1.0.0",
		comps: []component.ComponentDefinition{
			makeTestComponent("Gateway", "gateway.networking.k8s.io/v1"),
			makeTestComponent("Gateway", "gateway.networking.k8s.io/v1beta1"),
			makeTestComponent("Gateway", "policy.linkerd.io/v1alpha1"),
		},
	}

	total, written, err := GenerateComponentsFromPkg(firstPass, compDir, "v1.0.0", modelDef, "")
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	assert.Equal(t, 2, written)

	files := readWrittenComponents(t, compDir)
	require.Len(t, files, 2)
	assert.Equal(t, "gateway.networking.k8s.io/v1", files["Gateway.json"].Component.Version)
	assert.Equal(t, "policy.linkerd.io/v1alpha1", files["Gateway.policy.linkerd.io.json"].Component.Version)

	// Re-running with reversed input order should remain idempotent and write nothing new.
	secondPass := stubPackage{
		name:    "test-pkg",
		version: "1.0.0",
		comps: []component.ComponentDefinition{
			makeTestComponent("Gateway", "policy.linkerd.io/v1alpha1"),
			makeTestComponent("Gateway", "gateway.networking.k8s.io/v1"),
		},
	}

	total, written, err = GenerateComponentsFromPkg(secondPass, compDir, "v1.0.0", modelDef, "")
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Equal(t, 0, written)

	filesAfter := readWrittenComponents(t, compDir)
	assert.Len(t, filesAfter, 2)
}

func TestWriteComponentDefinition_EdgeCases(t *testing.T) {
	t.Run("empty kind is ignored", func(t *testing.T) {
		dir := t.TempDir()
		alreadyExists, err := writeComponentDefinition(makeTestComponent("", "example.com/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("missing primary file still skips group present in qualified file", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, "Gateway.policy.linkerd.io.json"),
			[]byte(`{"component":{"kind":"Gateway","version":"policy.linkerd.io/v1alpha1"}}`),
			0o644,
		))

		alreadyExists, err := writeComponentDefinition(makeTestComponent("Gateway", "policy.linkerd.io/v1beta1"), dir, "json")
		require.NoError(t, err)
		assert.True(t, alreadyExists)

		_, statErr := os.Stat(filepath.Join(dir, "Gateway.json"))
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("core group and sanitized group collision uses hash suffix", func(t *testing.T) {
		dir := t.TempDir()

		alreadyExists, err := writeComponentDefinition(makeTestComponent("Service", "apps/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		// Empty group (core v1) writes Service.core.json.
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Service", "v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		// Explicit "core/v1" shares the "core" filename token, so it falls back to a hashed filename.
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Service", "core/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		// Re-writing "core/v1" is still detected as existing.
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Service", "core/v2"), dir, "json")
		require.NoError(t, err)
		assert.True(t, alreadyExists)

		files := readWrittenComponents(t, dir)
		assert.Len(t, files, 3)
	})

	t.Run("yaml format preserves distinct groups and skips duplicates", func(t *testing.T) {
		dir := t.TempDir()

		alreadyExists, err := writeComponentDefinition(makeTestComponent("Route", "gateway.networking.k8s.io/v1"), dir, "yaml")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		alreadyExists, err = writeComponentDefinition(makeTestComponent("Route", "route.openshift.io/v1"), dir, "yaml")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		alreadyExists, err = writeComponentDefinition(makeTestComponent("Route", "route.openshift.io/v1beta1"), dir, "yaml")
		require.NoError(t, err)
		assert.True(t, alreadyExists)

		_, err = os.Stat(filepath.Join(dir, "Route.yaml"))
		assert.NoError(t, err)
		_, err = os.Stat(filepath.Join(dir, "Route.route.openshift.io.yaml"))
		assert.NoError(t, err)
	})

	t.Run("unsafe characters stay within target directory", func(t *testing.T) {
		dir := t.TempDir()
		alreadyExists, err := writeComponentDefinition(makeTestComponent("Thing", "apps/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		alreadyExists, err = writeComponentDefinition(makeTestComponent("Thing", "../escape/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, entries, 2)
	})

	t.Run("legacy raw-kind filenames are detected during identity scan", func(t *testing.T) {
		dir := t.TempDir()
		legacyPath := filepath.Join(dir, "Text Box.json")
		require.NoError(t, os.WriteFile(
			legacyPath,
			[]byte(`{"component":{"kind":"Text Box","version":"v1"}}`),
			0o644,
		))

		// Re-running the same Kind and group skips instead of creating a duplicate "Text-Box.json".
		alreadyExists, err := writeComponentDefinition(makeTestComponent("Text Box", "v1"), dir, "json")
		require.NoError(t, err)
		assert.True(t, alreadyExists)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, entries, 1)

		// A different group still writes a new sanitized file without removing the legacy file.
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Text Box", "ui.meshery.io/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		files := readWrittenComponents(t, dir)
		assert.Len(t, files, 2)
		assert.Equal(t, "v1", files["Text Box.json"].Component.Version)
		assert.Equal(t, "ui.meshery.io/v1", files["Text-Box.json"].Component.Version)
	})

	t.Run("malformed matching files are logged and skipped without aborting model generation", func(t *testing.T) {
		dir := t.TempDir()
		corruptPrimary := filepath.Join(dir, "Gateway.json")
		corruptGroup := filepath.Join(dir, "Gateway.corrupt.json")
		require.NoError(t, os.WriteFile(corruptPrimary, []byte("{not valid json"), 0o644))
		require.NoError(t, os.WriteFile(corruptGroup, []byte("{"), 0o644))

		var logBuf bytes.Buffer
		prevLog := Log
		Log = SetupLogger("component-writer-test", false, &logBuf)
		t.Cleanup(func() { Log = prevLog })

		pkg := stubPackage{
			name:    "test-pkg",
			version: "1.0.0",
			comps: []component.ComponentDefinition{
				makeTestComponent("Gateway", "gateway.networking.k8s.io/v1"),
				makeTestComponent("Gateway", "policy.linkerd.io/v1alpha1"),
				makeTestComponent("Gateway", "gateway.networking.k8s.io/v1beta1"),
			},
		}
		total, written, err := GenerateComponentsFromPkg(pkg, dir, "v1.0.0", _model.ModelDefinition{Name: "test-model"}, "")
		require.NoError(t, err)
		assert.Equal(t, 3, total)
		assert.Equal(t, 2, written)
		assert.Contains(t, logBuf.String(), "unmarshal existing component")

		// Also safe when Log is nil and matching YAML files are malformed.
		Log = nil
		alreadyExists, err := writeComponentDefinition(makeTestComponent("Route", "gateway.networking.k8s.io/v1"), dir, "yaml")
		require.NoError(t, err)
		assert.False(t, alreadyExists)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "Route.corrupt.yaml"), []byte(":\n\t[invalid"), 0o644))
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Route", "route.openshift.io/v1"), dir, "yaml")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		// Corrupt files remain untouched and both valid groups are preserved in their own files.
		primaryBytes, err := os.ReadFile(corruptPrimary)
		require.NoError(t, err)
		assert.Equal(t, "{not valid json", string(primaryBytes))

		gatewayData, err := os.ReadFile(filepath.Join(dir, "Gateway.gateway.networking.k8s.io.json"))
		require.NoError(t, err)
		var gatewayDef component.ComponentDefinition
		require.NoError(t, json.Unmarshal(gatewayData, &gatewayDef))
		assert.Equal(t, "gateway.networking.k8s.io/v1", gatewayDef.Component.Version)

		linkerdData, err := os.ReadFile(filepath.Join(dir, "Gateway.policy.linkerd.io.json"))
		require.NoError(t, err)
		var linkerdDef component.ComponentDefinition
		require.NoError(t, json.Unmarshal(linkerdData, &linkerdDef))
		assert.Equal(t, "policy.linkerd.io/v1alpha1", linkerdDef.Component.Version)
	})

	t.Run("hashed fallback path never overwrites pre-existing occupant", func(t *testing.T) {
		dir := t.TempDir()
		sum := sha256.Sum256([]byte("core"))
		hashPrefix := hex.EncodeToString(sum[:4])
		collidingGroup := "core." + hashPrefix

		// Write apps/v1 -> Thing.json, v1 -> Thing.core.json, and core.<hash>/v1 -> Thing.core.<hash>.json.
		alreadyExists, err := writeComponentDefinition(makeTestComponent("Thing", "apps/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		alreadyExists, err = writeComponentDefinition(makeTestComponent("Thing", "v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		alreadyExists, err = writeComponentDefinition(makeTestComponent("Thing", collidingGroup+"/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		// Writing core/v1 collides on both Thing.core.json and Thing.core.<hash>.json; it must pick a free suffix.
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Thing", "core/v1"), dir, "json")
		require.NoError(t, err)
		assert.False(t, alreadyExists)

		// Re-writing core in another version stays idempotent against the disambiguated file.
		alreadyExists, err = writeComponentDefinition(makeTestComponent("Thing", "core/v2"), dir, "json")
		require.NoError(t, err)
		assert.True(t, alreadyExists)

		files := readWrittenComponents(t, dir)
		require.Len(t, files, 4)
		assert.Equal(t, "apps/v1", files["Thing.json"].Component.Version)
		assert.Equal(t, "v1", files["Thing.core.json"].Component.Version)
		assert.Equal(t, collidingGroup+"/v1", files["Thing.core."+hashPrefix+".json"].Component.Version)
		assert.Equal(t, "core/v1", files["Thing.core."+hashPrefix+"-2.json"].Component.Version)
	})
}
