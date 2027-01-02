package manifests

import (
	"encoding/json"
	"sync"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/meshery/meshkit/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testcase struct {
	input          string
	expectedOutput string
}

func TestFormatToReadableString(t *testing.T) {
	testCases := []testcase{
		{
			input:          "APIService",
			expectedOutput: "API Service",
		},
		{
			input:          "TrafficSplit",
			expectedOutput: "Traffic Split",
		},
		{
			input:          "CIDRsRanges",
			expectedOutput: "CIDRs Ranges",
		},
		{
			input:          "IPFamiliesWithIPs",
			expectedOutput: "IP Families With IPs",
		},
		{
			input:          "idConnectedToIPs",
			expectedOutput: "id Connected To IPs",
		},
		{
			input:          "MeshSync",
			expectedOutput: "MeshSync",
		},
		{
			input:          "A",
			expectedOutput: "A",
		},
		{
			input:          "x",
			expectedOutput: "x",
		},
		{
			input:          "é",
			expectedOutput: "é",
		},
		{
			input:          "éclair",
			expectedOutput: "éclair",
		},
		{
			input:          "café",
			expectedOutput: "café",
		},
		{
			input:          "caféTime",
			expectedOutput: "café Time",
		},
		{
			input:          "cafeÉclair",
			expectedOutput: "cafe Éclair",
		},
		{
			input:          "aéb",
			expectedOutput: "aéb",
		},
		{
			input:          "",
			expectedOutput: "",
		},
	}
	for _, tt := range testCases {
		output := FormatToReadableString(tt.input)
		if tt.expectedOutput != output {
			t.Fatalf("Expected %s, got %s", tt.expectedOutput, output)
		}
	}
}

func TestResolveReferencesReturnsMarshalJSONError(t *testing.T) {
	ctx := cuecontext.New()
	// A non-concrete CUE field has Err() == nil but MarshalJSON() returns an error.
	defs := ctx.CompileString(`"Incomplete": { name: string }`)
	require.NoError(t, defs.Err())
	require.NoError(t, defs.LookupPath(cue.ParsePath(`"Incomplete"`)).Err())

	ro := &ResolveOpenApiRefs{}
	manifest := []byte(`{"$ref": "#/components/schemas/Incomplete"}`)
	res, err := ro.ResolveReferences(manifest, defs, nil)

	require.Error(t, err)
	assert.Nil(t, res)
}

func TestResolveReferencesDoesNotCacheTruncatedRef(t *testing.T) {
	ctx := cuecontext.New()
	defs := ctx.CompileString(`{
		"Mid": {
			type: "object"
			properties: {
				leaf: { "$ref": "#/components/schemas/Leaf" }
			}
		}
		"Leaf": {
			type: "string"
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{MaxDepth: 5}
	cache := make(map[string][]byte)

	// Deep call:
	// root (0) -> wrap (1) -> Mid (2) -> properties (3) -> leaf (4) -> Leaf body (5 >= MaxDepth, truncated).
	// Because resolving Mid hit MaxDepth, Mid must not be cached as a complete entry.
	deepManifest := []byte(`{ "wrap": { "$ref": "#/components/schemas/Mid" } }`)
	_, err := ro.ResolveReferences(deepManifest, defs, cache)
	require.NoError(t, err)
	assert.NotContains(t, cache, "Mid", "truncated Mid must not be stored in cache")

	// Shallower call with the same cache (using MaxDepth: 6 so Leaf finishes cleanly):
	// root (0) -> Mid (1) -> properties (2) -> leaf (3) -> Leaf body (4 < 6).
	shallowRO := &ResolveOpenApiRefs{MaxDepth: 6}
	shallowManifest := []byte(`{ "$ref": "#/components/schemas/Mid" }`)
	resolved, err := shallowRO.ResolveReferences(shallowManifest, defs, cache)
	require.NoError(t, err)

	var mid map[string]any
	require.NoError(t, json.Unmarshal(resolved, &mid))
	props := mid["properties"].(map[string]any)
	leaf := props["leaf"].(map[string]any)
	assert.Equal(t, "string", leaf["type"], "shallower $ref must resolve Leaf instead of returning a truncated cached entry")
	assert.NotContains(t, leaf, "$ref")

	// Now that Mid resolved without truncation, it must be cached cleanly.
	require.Contains(t, cache, "Mid")
	assert.NotContains(t, string(cache["Mid"]), "$ref")
}

func TestResolveReferencesDoesNotCacheUnresolvedDeepRef(t *testing.T) {
	ctx := cuecontext.New()
	defs := ctx.CompileString(`{
		"Mid": {
			type: "object"
			properties: {
				leaf: { "$ref": "#/components/schemas/Leaf" }
			}
		}
		"Leaf": {
			type: "string"
		}
	}`)
	require.NoError(t, defs.Err())

	// With MaxDepth: 4, deep call leaves leaf as an unresolved {"$ref": ".../Leaf"}.
	// A subsequent shallower call using the same cache must still resolve Leaf.
	ro := &ResolveOpenApiRefs{MaxDepth: 4}
	cache := make(map[string][]byte)
	deepResolved, err := ro.ResolveReferences([]byte(`{ "wrap": { "$ref": "#/components/schemas/Mid" } }`), defs, cache)
	require.NoError(t, err)
	assert.Contains(t, string(deepResolved), `"$ref": "#/components/schemas/Leaf"`)
	assert.NotContains(t, cache, "Mid")

	// Increase depth so the shallower call can fully resolve Mid and Leaf.
	ro.MaxDepth = 5
	shallowResolved, err := ro.ResolveReferences([]byte(`{ "$ref": "#/components/schemas/Mid" }`), defs, cache)
	require.NoError(t, err)
	var mid map[string]any
	require.NoError(t, json.Unmarshal(shallowResolved, &mid))
	leaf := mid["properties"].(map[string]any)["leaf"].(map[string]any)
	assert.Equal(t, "string", leaf["type"])
	assert.NotContains(t, leaf, "$ref")
}

func TestResolveReferencesDoesNotPoisonCacheAcrossJSONSchemaProps(t *testing.T) {
	ctx := cuecontext.New()
	const jspRef = "io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaProps"
	defs := ctx.CompileString(`{
		"` + jspRef + `": {
			type: "object"
			properties: {
				nested: { "$ref": "#/components/schemas/Bar" }
			}
		}
		"Bar": {
			type: "object"
			properties: {
				schema: { "$ref": "#/components/schemas/` + jspRef + `" }
			}
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{}
	cache := make(map[string][]byte)
	// Slice guarantees JSONSchemaProps (which resolves Bar with isInsideJsonSchemaProps=true)
	// is visited before the top-level Bar reference (isInsideJsonSchemaProps=false).
	manifest := []byte(`{
		"items": [
			{ "$ref": "#/components/schemas/` + jspRef + `" },
			{ "$ref": "#/components/schemas/Bar" }
		]
	}`)

	resolved, err := ro.ResolveReferences(manifest, defs, cache)
	require.NoError(t, err)

	var out map[string]any
	require.NoError(t, json.Unmarshal(resolved, &out))
	items, ok := out["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 2)

	// Inside JSONSchemaProps, Bar's nested JSONSchemaProps ref must be rewritten to {}.
	jspObj := items[0].(map[string]any)
	nestedBar := jspObj["properties"].(map[string]any)["nested"].(map[string]any)
	nestedSchema := nestedBar["properties"].(map[string]any)["schema"].(map[string]any)
	assert.Empty(t, nestedSchema)

	// Top-level Bar must not receive the rewritten {} entry cached from inside JSONSchemaProps.
	topBar := items[1].(map[string]any)
	topSchema := topBar["properties"].(map[string]any)["schema"].(map[string]any)
	assert.Equal(t, "object", topSchema["type"])
	assert.NotContains(t, topSchema, "$ref")

	// The top-level cache entry for Bar must contain the expanded schema, not {}.
	require.Contains(t, cache, "Bar")
	var cachedBar map[string]any
	require.NoError(t, json.Unmarshal(cache["Bar"], &cachedBar))
	cachedProps, ok := cachedBar["properties"].(map[string]any)
	require.True(t, ok)
	cachedSchema, ok := cachedProps["schema"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "object", cachedSchema["type"])
	assert.NotContains(t, cachedSchema, "$ref")
}

func TestResolveReferencesNestedJSONSchemaPropsRestoresFlag(t *testing.T) {
	ctx := cuecontext.New()
	const jspRef = "io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaProps"
	defs := ctx.CompileString(`{
		"` + jspRef + `": {
			type: "object"
			items: [
				{ "$ref": "#/components/schemas/` + jspRef + `" },
				{ "$ref": "#/components/schemas/` + jspRef + `" }
			]
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{}
	manifest := []byte(`{ "$ref": "#/components/schemas/` + jspRef + `" }`)

	resolved, err := ro.ResolveReferences(manifest, defs, nil)
	require.NoError(t, err)

	var out map[string]any
	require.NoError(t, json.Unmarshal(resolved, &out))
	items, ok := out["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 2)

	// Both nested JSONSchemaProps refs must stay rewritten to {}.
	for i, item := range items {
		m, ok := item.(map[string]any)
		require.Truef(t, ok, "item %d should be a map", i)
		assert.Emptyf(t, m, "item %d should remain rewritten to {} inside JSONSchemaProps", i)
	}
}

func TestResolveReferencesConcurrentSafe(t *testing.T) {
	ctx := cuecontext.New()
	const jspRef = "io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaProps"
	defs := ctx.CompileString(`{
		"` + jspRef + `": {
			type: "object"
			properties: {
				child: { "$ref": "#/components/schemas/` + jspRef + `" }
			}
		}
		"Bar": {
			type: "object"
			properties: {
				schema: { "$ref": "#/components/schemas/` + jspRef + `" }
			}
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{}
	manifest := []byte(`{ "$ref": "#/components/schemas/Bar" }`)

	const goroutines = 16
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			cache := make(map[string][]byte)
			resolved, err := ro.ResolveReferences(manifest, defs, cache)
			assert.NoError(t, err)
			assert.NotEmpty(t, resolved)
			var out map[string]any
			if assert.NoError(t, json.Unmarshal(resolved, &out)) {
				schema := out["properties"].(map[string]any)["schema"].(map[string]any)
				child := schema["properties"].(map[string]any)["child"].(map[string]any)
				assert.Empty(t, child)
			}
		}()
	}
	wg.Wait()
}

func TestResolveReferencesNestedJSONSchemaPropsLoadsInJsonSchemaToCue(t *testing.T) {
	ctx := cuecontext.New()
	const jspRef = "io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaProps"
	defs := ctx.CompileString(`{
		"` + jspRef + `": {
			type: "object"
			properties: {
				not: { "$ref": "#/components/schemas/` + jspRef + `" }
				described: {
					"$ref": "#/components/schemas/` + jspRef + `"
					description: "nested schema"
				}
			}
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{}
	manifest := []byte(`{ "$ref": "#/components/schemas/` + jspRef + `" }`)

	resolved, err := ro.ResolveReferences(manifest, defs, nil)
	require.NoError(t, err)

	var out map[string]any
	require.NoError(t, json.Unmarshal(resolved, &out))
	props := out["properties"].(map[string]any)
	assert.Equal(t, map[string]any{}, props["not"])
	assert.Equal(t, map[string]any{"description": "nested schema"}, props["described"])

	// Previously failed with: package "cue.jsonschema.invalid/string" imported but not defined.
	cueVal, err := utils.JsonSchemaToCue(string(resolved))
	require.NoError(t, err)
	assert.NoError(t, cueVal.Err())
}

func TestResolveReferencesPropagatesReplaceRefWithValError(t *testing.T) {
	ctx := cuecontext.New()
	defs := ctx.CompileString(`{}`)
	ro := &ResolveOpenApiRefs{}

	t.Run("ref branch", func(t *testing.T) {
		cache := map[string][]byte{
			"Bad": []byte(`{not valid json`),
		}
		res, err := ro.ResolveReferences([]byte(`{"$ref": "#/components/schemas/Bad"}`), defs, cache)
		require.Error(t, err)
		assert.Nil(t, res)
	})

	t.Run("map branch", func(t *testing.T) {
		cache := map[string][]byte{
			"Bad": []byte(`{not valid json`),
		}
		res, err := ro.ResolveReferences([]byte(`{"prop": {"$ref": "#/components/schemas/Bad"}, "keep": "value"}`), defs, cache)
		require.Error(t, err)
		assert.Nil(t, res)
	})
}

func TestResolveReferencesBoundsCyclicBranching(t *testing.T) {
	ctx := cuecontext.New()
	defs := ctx.CompileString(`{
		"A": {
			type: "object"
			properties: {
				b: { "$ref": "#/components/schemas/B" }
				c: { "$ref": "#/components/schemas/C" }
			}
		}
		"B": {
			type: "object"
			properties: {
				a: { "$ref": "#/components/schemas/A" }
				c: { "$ref": "#/components/schemas/C" }
			}
		}
		"C": {
			type: "object"
			properties: {
				a: { "$ref": "#/components/schemas/A" }
				b: { "$ref": "#/components/schemas/B" }
			}
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{} // DefaultMaxRefDepth (50)
	cache := make(map[string][]byte)
	state := &refResolveState{
		cache:       cache,
		nestedCache: make(map[string][]byte),
		active:      make(map[refKey]bool),
	}

	resolved, truncated, err := ro.resolveReferencesWithDepth(
		[]byte(`{"$ref": "#/components/schemas/A"}`),
		defs,
		state,
		0,
		DefaultMaxRefDepth,
		false,
	)
	require.NoError(t, err)
	assert.True(t, truncated, "cyclic expansion must report truncation")
	assert.NotEmpty(t, resolved)
	// Without the cycle guard, A->(B,C), B->(A,C), C->(A,B) blows up exponentially toward depth 50.
	// With the ancestor cycle guard, it finishes in exactly 5 expansions (A, B, C under B, C, B under C).
	assert.Equal(t, 5, state.expansions)
	// Incomplete cyclic results must not be written to the caller's cache.
	assert.Empty(t, cache)
}

func TestResolveReferencesTreatsNilCacheEntryAsMiss(t *testing.T) {
	ctx := cuecontext.New()
	defs := ctx.CompileString(`{
		"Item": {
			type: "string"
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{}
	cache := map[string][]byte{
		"Item": nil,
	}

	resolved, err := ro.ResolveReferences([]byte(`{"$ref": "#/components/schemas/Item"}`), defs, cache)
	require.NoError(t, err)

	var out map[string]any
	require.NoError(t, json.Unmarshal(resolved, &out))
	assert.Equal(t, "string", out["type"])
	require.NotNil(t, cache["Item"])
}

func TestResolveReferencesReturnsErrorOnExpansionLimit(t *testing.T) {
	ctx := cuecontext.New()
	defs := ctx.CompileString(`{
		"Item": {
			type: "string"
		}
	}`)
	require.NoError(t, defs.Err())

	ro := &ResolveOpenApiRefs{}
	state := &refResolveState{
		cache:       make(map[string][]byte),
		nestedCache: make(map[string][]byte),
		active:      make(map[refKey]bool),
		expansions:  defaultMaxRefExpansions,
	}

	resolved, truncated, err := ro.resolveReferencesWithDepth(
		[]byte(`{"$ref": "#/components/schemas/Item"}`),
		defs,
		state,
		0,
		DefaultMaxRefDepth,
		false,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expansion limit")
	assert.Contains(t, err.Error(), "Item")
	assert.False(t, truncated)
	assert.Nil(t, resolved)
	assert.Empty(t, state.cache)
}
