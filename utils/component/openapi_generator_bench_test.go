package component

import (
	"encoding/json"
	"fmt"
	"testing"
)

// manyKindsSpec builds an OpenAPI 3 document that serves the given number of
// kinds. Like the upstream Kubernetes specs, every kind has a collection path
// and an item path with GVK-tagged operations, and no schema carries
// x-kubernetes-resource.scope, so each scope has to come from the paths. Every
// other kind is namespaced.
func manyKindsSpec(b *testing.B, kinds int) string {
	b.Helper()
	const group, version = "bench.example.io", "v1"
	schemas := map[string]interface{}{}
	paths := map[string]interface{}{}
	for i := range kinds {
		kind := fmt.Sprintf("Kind%d", i)
		gvk := testGVK(group, version, kind)
		schemas[kind] = map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"spec": map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{"replicas": map[string]interface{}{"type": "integer"}},
				},
			},
			"x-kubernetes-group-version-kind": []interface{}{gvk},
		}

		operations := func(methods ...string) map[string]interface{} {
			item := map[string]interface{}{}
			for _, method := range methods {
				item[method] = map[string]interface{}{
					"responses":                       map[string]interface{}{"200": map[string]interface{}{"description": "OK"}},
					"x-kubernetes-group-version-kind": gvk,
				}
			}
			return item
		}
		prefix := "/apis/" + group + "/" + version + "/"
		if i%2 == 0 {
			prefix += "namespaces/{namespace}/"
		}
		collection := fmt.Sprintf("%skind%ds", prefix, i)
		paths[collection] = operations("get", "post", "delete")
		paths[collection+"/{name}"] = operations("get", "put", "patch", "delete")
	}
	spec, err := json.Marshal(map[string]interface{}{
		"openapi":    "3.0.0",
		"info":       map[string]interface{}{"title": "Kubernetes", "version": "v1"},
		"paths":      paths,
		"components": map[string]interface{}{"schemas": schemas},
	})
	if err != nil {
		b.Fatalf("marshal spec: %v", err)
	}
	return string(spec)
}

func BenchmarkGenerateFromOpenAPI(b *testing.B) {
	for _, kinds := range []int{10, 50, 100} {
		b.Run(fmt.Sprintf("kinds=%d", kinds), func(b *testing.B) {
			spec := manyKindsSpec(b, kinds)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				comps, err := GenerateFromOpenAPI(spec, scopeTestPackage{})
				if err != nil {
					b.Fatalf("GenerateFromOpenAPI() error = %v", err)
				}
				if len(comps) != kinds {
					b.Fatalf("GenerateFromOpenAPI() returned %d components, want %d", len(comps), kinds)
				}
			}
		})
	}
}
