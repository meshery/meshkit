package policies

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/v1beta1/component"
	"github.com/meshery/schemas/models/v1beta1/pattern"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRelationshipRego = `package relationship_evaluation

import rego.v1

evaluate := {
	"design": input,
	"actions": [
		{
			"op": "update_component_configuration",
			"value": {
				"id": input.components[0].id,
				"path": ["configuration", "spec", "replicas"],
				"value": 3,
			},
		},
	],
} if {
	print("evaluating design", input.name)
	count(input.components) > 0
}

alt := {
	"evaluate": {
		"design": input,
		"actions": [],
	},
} if {
	print("evaluating alt", input.name)
}
`

func setupTestRegistryManager(tb testing.TB) *registry.RegistryManager {
	tb.Helper()
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(tb, err)

	rm, err := registry.NewRegistryManager(&db)
	require.NoError(tb, err)
	tb.Cleanup(func() {
		rm.Cleanup()
		_ = db.DBClose()
	})
	return rm
}

func writeTestPolicyFile(tb testing.TB, dir string) {
	tb.Helper()
	policyPath := filepath.Join(dir, "relationship.rego")
	require.NoError(tb, os.WriteFile(policyPath, []byte(testRelationshipRego), 0o600))
}

func makeTestDesign(tb testing.TB, name string) pattern.PatternFile {
	tb.Helper()
	compID, err := uuid.NewV4()
	require.NoError(tb, err)
	return pattern.PatternFile{
		Name: name,
		Components: []*component.ComponentDefinition{
			{
				ID: compID,
				Configuration: map[string]interface{}{
					"spec": map[string]interface{}{
						"replicas": 1,
					},
				},
			},
		},
	}
}

func TestNewRegoInstance_GuardsNilRegistryManager(t *testing.T) {
	r, err := NewRegoInstance(t.TempDir(), nil)
	require.Error(t, err)
	assert.Equal(t, ErrNilRegistryManagerCode, errors.GetCode(err))
	assert.Nil(t, r)
}

func TestRegoPolicyHandler_NilOrUninitializedEngine(t *testing.T) {
	var nilRego *Rego
	_, err := nilRego.RegoPolicyHandler(pattern.PatternFile{}, "data.relationship_evaluation")
	require.Error(t, err)

	emptyRego := &Rego{}
	_, err = emptyRego.RegoPolicyHandler(pattern.PatternFile{}, "data.relationship_evaluation")
	require.Error(t, err)
}

func TestRegoPolicyHandler_PrecompilesAndDoesNotReloadFromDisk(t *testing.T) {
	rm := setupTestRegistryManager(t)
	policyDir := t.TempDir()
	writeTestPolicyFile(t, policyDir)

	engine, err := NewRegoInstance(policyDir, rm)
	require.NoError(t, err)
	require.NotNil(t, engine)

	const query = "data.relationship_evaluation"

	// First call compiles and caches the PreparedEvalQuery.
	firstResp, err := engine.RegoPolicyHandler(makeTestDesign(t, "initial"), query)
	require.NoError(t, err)
	require.Len(t, firstResp.Design.Components, 1)
	spec, ok := firstResp.Design.Components[0].Configuration["spec"].(map[string]interface{})
	require.True(t, ok)
	assert.EqualValues(t, 3, spec["replicas"])

	// Delete the policy directory from disk; subsequent concurrent evaluations
	// must succeed using the cached PreparedEvalQuery without any disk I/O.
	require.NoError(t, os.RemoveAll(policyDir))

	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			design := makeTestDesign(t, fmt.Sprintf("concurrent-%d", idx))
			resp, evalErr := engine.RegoPolicyHandler(design, query)
			if evalErr != nil {
				errs <- evalErr
				return
			}
			if len(resp.Design.Components) != 1 {
				errs <- fmt.Errorf("worker %d: expected 1 component, got %d", idx, len(resp.Design.Components))
				return
			}
			s, ok := resp.Design.Components[0].Configuration["spec"].(map[string]interface{})
			if !ok {
				errs <- fmt.Errorf("worker %d: missing spec map", idx)
				return
			}
			if s["replicas"] != float64(3) && s["replicas"] != 3 {
				errs <- fmt.Errorf("worker %d: expected replicas=3, got %v", idx, s["replicas"])
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for evalErr := range errs {
		require.NoError(t, evalErr)
	}
}

func TestRegoPolicyHandler_ConcurrentDistinctQueries(t *testing.T) {
	rm := setupTestRegistryManager(t)
	policyDir := t.TempDir()
	writeTestPolicyFile(t, policyDir)

	engine, err := NewRegoInstance(policyDir, rm)
	require.NoError(t, err)

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			q := "data.relationship_evaluation"
			if idx%2 == 1 {
				q = "data.relationship_evaluation.alt"
			}
			_, evalErr := engine.RegoPolicyHandler(makeTestDesign(t, fmt.Sprintf("q-%d", idx)), q)
			if evalErr != nil {
				errs <- evalErr
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for evalErr := range errs {
		require.NoError(t, evalErr)
	}
}

func TestRegoPolicyHandler_SkipsShortActionPath(t *testing.T) {
	const shortPathPolicy = `package short_path_eval

import rego.v1

evaluate := {
	"design": input,
	"actions": [
		{
			"op": "update_component_configuration",
			"value": {
				"id": input.components[0].id,
				"path": [],
				"value": "ignored-empty",
			},
		},
		{
			"op": "update_component_configuration",
			"value": {
				"id": input.components[0].id,
				"path": ["configuration"],
				"value": "ignored-single",
			},
		},
		{
			"op": "update_component_configuration",
			"value": {
				"id": input.components[0].id,
				"path": ["configuration", "spec", "replicas"],
				"value": 5,
			},
		},
	],
}
`
	rm := setupTestRegistryManager(t)
	policyDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(policyDir, "short_path.rego"), []byte(shortPathPolicy), 0o600))

	engine, err := NewRegoInstance(policyDir, rm)
	require.NoError(t, err)

	design := makeTestDesign(t, "short-path")
	design.Components[0].Configuration["keep"] = "unchanged"

	resp, err := engine.RegoPolicyHandler(design, "data.short_path_eval")
	require.NoError(t, err)
	require.Len(t, resp.Design.Components, 1)
	assert.Equal(t, "unchanged", resp.Design.Components[0].Configuration["keep"])
	spec, ok := resp.Design.Components[0].Configuration["spec"].(map[string]interface{})
	require.True(t, ok)
	assert.EqualValues(t, 5, spec["replicas"])
}

func BenchmarkRegoPolicyHandler_Precompiled(b *testing.B) {
	rm := setupTestRegistryManager(b)
	policyDir := b.TempDir()
	writeTestPolicyFile(b, policyDir)

	engine, err := NewRegoInstance(policyDir, rm)
	require.NoError(b, err)

	const query = "data.relationship_evaluation"
	design := makeTestDesign(b, "bench")

	// Warm cache before benchmarking repeated evaluations.
	_, err = engine.RegoPolicyHandler(design, query)
	require.NoError(b, err)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := engine.RegoPolicyHandler(design, query); err != nil {
				b.Fatal(err)
			}
		}
	})
}
