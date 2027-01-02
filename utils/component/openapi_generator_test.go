package component

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/schemas/models/v1beta3/component"
)

func TestGetResolvedManifest(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantErr   bool
		errSubstr string
		// checkPath is a dot-separated path into the parsed output to verify
		// that $ref was resolved. Empty means just check valid JSON output.
		checkPath string
		wantType  string
	}{
		{
			name: "No refs passes through unchanged",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {},
				"components": {
					"schemas": {
						"Foo": {
							"type": "object",
							"properties": {
								"name": {"type": "string"}
							}
						}
					}
				}
			}`,
			checkPath: "components.schemas.Foo.properties.name",
			wantType:  "string",
		},
		{
			name: "Property $ref is inlined",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {},
				"components": {
					"schemas": {
						"Address": {
							"type": "object",
							"properties": {
								"street": {"type": "string"}
							}
						},
						"Person": {
							"type": "object",
							"properties": {
								"name": {"type": "string"},
								"address": {"$ref": "#/components/schemas/Address"}
							}
						}
					}
				}
			}`,
			checkPath: "components.schemas.Person.properties.address",
			wantType:  "object",
		},
		{
			name: "Nested $ref chain is fully inlined",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {},
				"components": {
					"schemas": {
						"Zip": {"type": "string"},
						"Address": {
							"type": "object",
							"properties": {
								"zip": {"$ref": "#/components/schemas/Zip"}
							}
						},
						"Person": {
							"type": "object",
							"properties": {
								"address": {"$ref": "#/components/schemas/Address"}
							}
						}
					}
				}
			}`,
			checkPath: "components.schemas.Person.properties.address.properties.zip",
			wantType:  "string",
		},
		{
			name: "Array items $ref is inlined",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {},
				"components": {
					"schemas": {
						"Tag": {
							"type": "object",
							"properties": {"label": {"type": "string"}}
						},
						"TagList": {
							"type": "array",
							"items": {"$ref": "#/components/schemas/Tag"}
						}
					}
				}
			}`,
			checkPath: "components.schemas.TagList.items",
			wantType:  "object",
		},
		{
			name: "additionalProperties $ref is inlined",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {},
				"components": {
					"schemas": {
						"Value": {"type": "string"},
						"Map": {
							"type": "object",
							"additionalProperties": {"$ref": "#/components/schemas/Value"}
						}
					}
				}
			}`,
			checkPath: "components.schemas.Map.additionalProperties",
			wantType:  "string",
		},
		{
			name: "YAML input is accepted",
			input: `
openapi: "3.0.0"
info:
  title: test
  version: "1.0"
paths: {}
components:
  schemas:
    Foo:
      type: object
      properties:
        name:
          type: string
`,
			checkPath: "components.schemas.Foo.properties.name",
			wantType:  "string",
		},
		{
			name: "No components returns ErrNoSchemasFound",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {}
			}`,
			wantErr:   true,
			errSubstr: "schema",
		},
		{
			name:      "Invalid input returns error",
			input:     "{{invalid",
			wantErr:   true,
			errSubstr: "",
		},
		{
			name: "Self-referencing schema like JSONSchemaProps does not stack overflow",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "k8s-like", "version": "1.0"},
				"paths": {},
				"components": {
					"schemas": {
						"JSONSchemaProps": {
							"type": "object",
							"properties": {
								"description": {"type": "string"},
								"properties": {
									"type": "object",
									"additionalProperties": {"$ref": "#/components/schemas/JSONSchemaProps"}
								},
								"items": {
									"$ref": "#/components/schemas/JSONSchemaPropsOrArray"
								},
								"not": {
									"$ref": "#/components/schemas/JSONSchemaProps"
								},
								"allOf": {
									"type": "array",
									"items": {"$ref": "#/components/schemas/JSONSchemaProps"}
								}
							}
						},
						"JSONSchemaPropsOrArray": {
							"type": "object",
							"properties": {
								"schema": {"$ref": "#/components/schemas/JSONSchemaProps"},
								"jsonSchemas": {
									"type": "array",
									"items": {"$ref": "#/components/schemas/JSONSchemaProps"}
								}
							}
						}
					}
				}
			}`,
			checkPath: "components.schemas.JSONSchemaProps.properties.description",
			wantType:  "string",
		},
		{
			// Regression test for #926: getResolvedManifest previously only
			// cleared $refs in components.schemas. A $ref inside an inline
			// (non-$ref) path operation's requestBody or response is just as
			// reachable in the final marshaled document and must be cleared
			// too.
			name: "Ref inside inline path requestBody and response is resolved",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {
					"/widgets": {
						"post": {
							"operationId": "createWidget",
							"requestBody": {
								"content": {
									"application/json": {
										"schema": {"$ref": "#/components/schemas/Widget"}
									}
								}
							},
							"responses": {
								"201": {
									"description": "Created",
									"content": {
										"application/json": {
											"schema": {"$ref": "#/components/schemas/Widget"}
										}
									}
								}
							}
						}
					}
				},
				"components": {
					"schemas": {
						"Widget": {
							"type": "object",
							"properties": {
								"name": {"type": "string"}
							}
						}
					}
				}
			}`,
			checkPath: "paths./widgets.post.requestBody.content.application/json.schema.properties.name",
			wantType:  "string",
		},
		{
			// Regression test: an operation's callbacks are themselves a map
			// of runtime expression to PathItem, one level below the
			// operation rather than under doc.Paths directly, and were not
			// walked at all before this fix.
			name: "Ref inside an inline operation callback is resolved",
			input: `{
				"openapi": "3.0.0",
				"info": {"title": "test", "version": "1.0"},
				"paths": {
					"/subscriptions": {
						"post": {
							"operationId": "createSubscription",
							"responses": {
								"201": {"description": "Created"}
							},
							"callbacks": {
								"onEvent": {
									"{$request#/callbackUrl}": {
										"post": {
											"requestBody": {
												"content": {
													"application/json": {
														"schema": {"$ref": "#/components/schemas/Widget"}
													}
												}
											},
											"responses": {
												"200": {"description": "Acknowledged"}
											}
										}
									}
								}
							}
						}
					}
				},
				"components": {
					"schemas": {
						"Widget": {
							"type": "object",
							"properties": {
								"name": {"type": "string"}
							}
						}
					}
				}
			}`,
			checkPath: "paths./subscriptions.post.callbacks.onEvent.{$request#/callbackUrl}.post.requestBody.content.application/json.schema.properties.name",
			wantType:  "string",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := getResolvedManifest(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if tt.errSubstr != "" && !strings.Contains(strings.ToLower(err.Error()), tt.errSubstr) {
					t.Errorf("error %q does not contain %q", err.Error(), tt.errSubstr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var parsed map[string]any
			if err := json.Unmarshal([]byte(out), &parsed); err != nil {
				t.Fatalf("output is not valid JSON: %v", err)
			}

			if tt.checkPath == "" {
				return
			}

			node := navigatePath(t, parsed, tt.checkPath)
			m, ok := node.(map[string]any)
			if !ok {
				t.Fatalf("expected map at path %s, got %T", tt.checkPath, node)
			}
			if _, hasRef := m["$ref"]; hasRef {
				t.Errorf("$ref still present at path %s", tt.checkPath)
			}
			if tt.wantType != "" {
				if got := m["type"]; got != tt.wantType {
					t.Errorf("type at %s = %v, want %s", tt.checkPath, got, tt.wantType)
				}
			}
		})
	}
}

func TestGetResolvedManifest_AllOf(t *testing.T) {
	input := `{
		"openapi": "3.0.0",
		"info": {"title": "test", "version": "1.0"},
		"paths": {},
		"components": {
			"schemas": {
				"Base": {
					"type": "object",
					"properties": {"id": {"type": "integer"}}
				},
				"Extended": {
					"allOf": [
						{"$ref": "#/components/schemas/Base"},
						{"type": "object", "properties": {"name": {"type": "string"}}}
					]
				}
			}
		}
	}`

	out, err := getResolvedManifest(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to unmarshal resolved manifest: %v", err)
	}

	extended := navigatePath(t, parsed, "components.schemas.Extended").(map[string]any)
	allOf, ok := extended["allOf"].([]any)
	if !ok {
		t.Fatal("expected allOf to be an array")
	}

	for i, item := range allOf {
		m := item.(map[string]any)
		if _, hasRef := m["$ref"]; hasRef {
			t.Errorf("allOf[%d] still has $ref", i)
		}
	}

	base := allOf[0].(map[string]any)
	if base["type"] != "object" {
		t.Errorf("allOf[0] type = %v, want object", base["type"])
	}
}

// TestGetResolvedManifest_EncodingHeaderRefDoesNotPanic is a regression test
// for a crash surfaced while extending getResolvedManifest to walk
// encoding.headers (issue #926): kin-openapi's loader never resolves a
// $ref at that specific location, so its SchemaRef.Value stays nil even
// though .Ref is set. clearSchemaRefs used to clear .Ref unconditionally,
// which turned that into an empty, invalid SchemaRef{Ref:"", Value:nil}
// that panicked deep inside SchemaRef.MarshalJSON. clearSchemaRefs now
// leaves an unresolved ref's .Ref string alone instead of clearing it.
//
// The $ref is intentionally still a $ref in the assertion below, not
// inlined: the loader never resolved it in the first place, and resolving
// it ourselves would mean reimplementing $ref resolution, out of scope
// here. What matters is that marshaling no longer panics and the
// reference is not silently corrupted into something invalid.
func TestGetResolvedManifest_EncodingHeaderRefDoesNotPanic(t *testing.T) {
	input := `{
		"openapi": "3.0.0",
		"info": {"title": "test", "version": "1.0"},
		"paths": {
			"/uploads": {
				"post": {
					"operationId": "upload",
					"requestBody": {
						"content": {
							"multipart/form-data": {
								"schema": {"type": "object"},
								"encoding": {
									"file": {
										"headers": {
											"X-Meta": {
												"schema": {"$ref": "#/components/schemas/Widget"}
											}
										}
									}
								}
							}
						}
					},
					"responses": {
						"200": {"description": "OK"}
					}
				}
			}
		},
		"components": {
			"schemas": {
				"Widget": {
					"type": "object",
					"properties": {
						"name": {"type": "string"}
					}
				}
			}
		}
	}`

	out, err := getResolvedManifest(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}

	schema := navigatePath(t, parsed,
		"paths./uploads.post.requestBody.content.multipart/form-data.encoding.file.headers.X-Meta.schema").(map[string]any)
	if got := schema["$ref"]; got != "#/components/schemas/Widget" {
		t.Errorf("$ref = %v, want it left intact as #/components/schemas/Widget", got)
	}
}

// TestGetResolvedManifest_Webhooks is a regression test for a gap CodeRabbit
// caught after the initial fix for #926: doc.Webhooks (OpenAPI >=3.1) is a
// map of name to PathItem describing requests the API sends out, the same
// shape as doc.Paths and reachable the same way, but was not walked at all.
func TestGetResolvedManifest_Webhooks(t *testing.T) {
	input := `{
		"openapi": "3.1.0",
		"info": {"title": "test", "version": "1.0"},
		"paths": {},
		"webhooks": {
			"newWidget": {
				"post": {
					"requestBody": {
						"content": {
							"application/json": {
								"schema": {"$ref": "#/components/schemas/Widget"}
							}
						}
					},
					"responses": {
						"200": {"description": "Acknowledged"}
					}
				}
			}
		},
		"components": {
			"schemas": {
				"Widget": {
					"type": "object",
					"properties": {
						"name": {"type": "string"}
					}
				}
			}
		}
	}`

	out, err := getResolvedManifest(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}

	node := navigatePath(t, parsed,
		"webhooks.newWidget.post.requestBody.content.application/json.schema.properties.name")
	m, ok := node.(map[string]any)
	if !ok {
		t.Fatalf("expected resolved schema map, got %T", node)
	}
	if m["type"] != "string" {
		t.Errorf("type = %v, want string", m["type"])
	}
}

func TestClearSchemaRefs(t *testing.T) {
	tests := []struct {
		name    string
		sr      *openapi3.SchemaRef
		wantRef string
	}{
		{
			name: "Nil SchemaRef does not panic",
			sr:   nil,
		},
		{
			// A SchemaRef with a Ref but a nil Value is a ref the loader
			// never resolved, which does happen in practice (see
			// TestGetResolvedManifest_EncodingHeaderRefDoesNotPanic).
			// Clearing .Ref here with nothing to put in its place would
			// leave an empty, invalid SchemaRef{Ref:"", Value:nil} that
			// panics on marshal, so the ref must be left intact instead.
			name:    "Nil Value leaves Ref intact",
			sr:      &openapi3.SchemaRef{Ref: "#/components/schemas/Foo"},
			wantRef: "#/components/schemas/Foo",
		},
		{
			name:    "Resolved Value clears Ref",
			sr:      &openapi3.SchemaRef{Ref: "#/components/schemas/Foo", Value: &openapi3.Schema{Type: &openapi3.Types{"object"}}},
			wantRef: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			visited := make(map[*openapi3.Schema]bool)
			clearSchemaRefs(tt.sr, visited)
			if tt.sr != nil && tt.sr.Ref != tt.wantRef {
				t.Errorf("Ref = %q, want %q", tt.sr.Ref, tt.wantRef)
			}
		})
	}
}

func TestClearSchemaRefs_Circular(t *testing.T) {
	// Build a circular reference: A -> B -> A
	a := &openapi3.SchemaRef{Ref: "#/components/schemas/A", Value: &openapi3.Schema{}}
	b := &openapi3.SchemaRef{Ref: "#/components/schemas/B", Value: &openapi3.Schema{}}
	a.Value.Properties = openapi3.Schemas{"b": b}
	b.Value.Properties = openapi3.Schemas{"a": a}

	stack := make(map[*openapi3.Schema]bool)
	clearSchemaRefs(a, stack) // must not hang or panic

	if a.Ref != "" {
		t.Errorf("a.Ref = %q, want empty", a.Ref)
	}
	if b.Ref != "" {
		t.Errorf("b.Ref = %q, want empty", b.Ref)
	}

	// json.Marshal must not stack overflow on the cleared structure.
	if _, err := json.Marshal(a); err != nil {
		t.Fatalf("json.Marshal failed after clearing circular refs: %v", err)
	}
}

func TestClearSchemaRefs_SelfReference(t *testing.T) {
	// Schema that references itself (like JSONSchemaProps).
	self := &openapi3.SchemaRef{Value: &openapi3.Schema{
		Type: &openapi3.Types{"object"},
	}}
	self.Value.Properties = openapi3.Schemas{"nested": self}

	stack := make(map[*openapi3.Schema]bool)
	clearSchemaRefs(self, stack)

	// The self-referencing property should be replaced, breaking the cycle.
	if _, err := json.Marshal(self); err != nil {
		t.Fatalf("json.Marshal failed on self-referencing schema: %v", err)
	}
}

// navigatePath walks a dot-separated path through nested maps.
func navigatePath(t *testing.T, data map[string]any, path string) any {
	t.Helper()
	keys := splitDot(path)
	var current any = data
	for _, key := range keys {
		m, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("expected map at key %q in path %s, got %T", key, path, current)
		}
		current, ok = m[key]
		if !ok {
			t.Fatalf("key %q not found in path %s", key, path)
		}
	}
	return current
}

func splitDot(s string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// scopeTestPath is one API path of a spec built by scopeTestSpec. A nil gvk
// leaves the operation untagged, as discovery endpoints and non-Kubernetes
// specs are.
type scopeTestPath struct {
	path string
	gvk  map[string]string
}

func testGVK(group, version, kind string) map[string]string {
	return map[string]string{"group": group, "version": version, "kind": kind}
}

// scopeTestSpec builds a minimal OpenAPI 3 document shaped like the upstream
// Kubernetes api/openapi-spec/v3 files: each schema carries its GVK and, when
// tagged is true, each operation carries the GVK it serves.
func scopeTestSpec(t *testing.T, tagged bool) string {
	t.Helper()
	schemas := map[string]interface{}{}
	for _, g := range scopeTestSchemas {
		schemas[g["group"]+"."+g["version"]+"."+g["kind"]] = map[string]interface{}{
			"type":                            "object",
			"properties":                      map[string]interface{}{"spec": map[string]interface{}{"type": "object"}},
			"x-kubernetes-group-version-kind": []interface{}{g},
		}
	}
	paths := map[string]interface{}{}
	for _, p := range scopeTestPaths {
		op := map[string]interface{}{
			"responses": map[string]interface{}{"200": map[string]interface{}{"description": "OK"}},
		}
		if tagged && p.gvk != nil {
			op["x-kubernetes-group-version-kind"] = p.gvk
		}
		paths[p.path] = map[string]interface{}{"get": op}
	}
	b, err := json.Marshal(map[string]interface{}{
		"openapi":    "3.0.0",
		"info":       map[string]interface{}{"title": "Kubernetes", "version": "v1"},
		"paths":      paths,
		"components": map[string]interface{}{"schemas": schemas},
	})
	if err != nil {
		t.Fatalf("marshal spec: %v", err)
	}
	return string(b)
}

var scopeTestSchemas = []map[string]string{
	testGVK("", "v1", "Namespace"),
	testGVK("", "v1", "PersistentVolume"),
	testGVK("", "v1", "PersistentVolumeClaim"),
	testGVK("", "v1", "Pod"),
	testGVK("", "v1", "Endpoints"),
	testGVK("networking.k8s.io", "v1", "NetworkPolicy"),
	testGVK("networking.k8s.io", "v1", "Ingress"),
	testGVK("networking.k8s.io", "v1", "IngressClass"),
	testGVK("gateway.networking.k8s.io", "v1", "Gateway"),
	testGVK("storage.k8s.io", "v1", "CSIStorageCapacity"),
	testGVK("authorization.k8s.io", "v1", "SubjectAccessReview"),
	testGVK("authorization.k8s.io", "v1", "LocalSubjectAccessReview"),
}

// scopeTestPaths mirrors the real paths of these kinds. Namespace and
// PersistentVolume are cluster-scoped, yet every namespaced path contains
// "namespace" and the PVC path contains "persistentvolume"; NetworkPolicy is
// namespaced, yet its path segment "networkpolicies" does not contain
// "networkpolicy"; CSIStorageCapacity is namespaced, yet
// "csistoragecapacities" does not contain "csistoragecapacity".
// SubjectAccessReview is cluster-scoped, but LocalSubjectAccessReview
// is namespaced and its path contains "subjectaccessreview".
var scopeTestPaths = []scopeTestPath{
	{path: "/api/v1/"},
	{path: "/api/v1/namespaces", gvk: testGVK("", "v1", "Namespace")},
	{path: "/api/v1/namespaces/{name}", gvk: testGVK("", "v1", "Namespace")},
	{path: "/api/v1/persistentvolumes/{name}", gvk: testGVK("", "v1", "PersistentVolume")},
	{path: "/api/v1/namespaces/{namespace}/persistentvolumeclaims/{name}", gvk: testGVK("", "v1", "PersistentVolumeClaim")},
	{path: "/api/v1/namespaces/{namespace}/pods/{name}", gvk: testGVK("", "v1", "Pod")},
	{path: "/api/v1/namespaces/{namespace}/endpoints", gvk: testGVK("", "v1", "Endpoints")},
	{path: "/apis/networking.k8s.io/v1/namespaces/{namespace}/networkpolicies", gvk: testGVK("networking.k8s.io", "v1", "NetworkPolicy")},
	{path: "/apis/networking.k8s.io/v1/namespaces/{namespace}/ingresses/{name}", gvk: testGVK("networking.k8s.io", "v1", "Ingress")},
	{path: "/apis/networking.k8s.io/v1/ingressclasses", gvk: testGVK("networking.k8s.io", "v1", "IngressClass")},
	{path: "/apis/gateway.networking.k8s.io/v1/namespaces/{namespace}/gateways", gvk: testGVK("gateway.networking.k8s.io", "v1", "Gateway")},
	{path: "/apis/storage.k8s.io/v1/namespaces/{namespace}/csistoragecapacities", gvk: testGVK("storage.k8s.io", "v1", "CSIStorageCapacity")},
	{path: "/apis/authorization.k8s.io/v1/subjectaccessreviews", gvk: testGVK("authorization.k8s.io", "v1", "SubjectAccessReview")},
	{path: "/apis/authorization.k8s.io/v1/namespaces/{namespace}/localsubjectaccessreviews", gvk: testGVK("authorization.k8s.io", "v1", "LocalSubjectAccessReview")},
}

func mustParseSpecPaths(t *testing.T, spec string) map[string]interface{} {
	t.Helper()
	paths, err := parseSpecPaths(spec)
	if err != nil {
		t.Fatalf("parseSpecPaths() error = %v", err)
	}
	return paths
}

func TestGetResourceScope(t *testing.T) {
	specs := map[bool]map[string]interface{}{
		true:  mustParseSpecPaths(t, scopeTestSpec(t, true)),
		false: mustParseSpecPaths(t, scopeTestSpec(t, false)),
	}

	tests := []struct {
		name                 string
		group, version, kind string
		want                 bool
		// taggedOnly marks cases that only GVK matching can tell apart; every
		// other case runs against both the tagged and the untagged spec.
		taggedOnly bool
	}{
		{name: "Namespace is cluster-scoped", version: "v1", kind: "Namespace", want: false},
		{name: "PersistentVolume is not matched by persistentvolumeclaims", version: "v1", kind: "PersistentVolume", want: false},
		{name: "PersistentVolumeClaim is namespaced", version: "v1", kind: "PersistentVolumeClaim", want: true},
		{name: "Pod is namespaced", version: "v1", kind: "Pod", want: true},
		{name: "Endpoints, named as its own plural, is namespaced", version: "v1", kind: "Endpoints", want: true},
		{name: "NetworkPolicy, with an -ies plural, is namespaced", group: "networking.k8s.io", version: "v1", kind: "NetworkPolicy", want: true},
		{name: "Ingress, with an -es plural, is namespaced", group: "networking.k8s.io", version: "v1", kind: "Ingress", want: true},
		{name: "Gateway, a vowel+y kind, is namespaced", group: "gateway.networking.k8s.io", version: "v1", kind: "Gateway", want: true},
		{name: "IngressClass is cluster-scoped", group: "networking.k8s.io", version: "v1", kind: "IngressClass", want: false},
		{name: "CSIStorageCapacity is namespaced", group: "storage.k8s.io", version: "v1", kind: "CSIStorageCapacity", want: true},
		{name: "SubjectAccessReview is cluster-scoped", group: "authorization.k8s.io", version: "v1", kind: "SubjectAccessReview", want: false},
		{name: "LocalSubjectAccessReview is namespaced", group: "authorization.k8s.io", version: "v1", kind: "LocalSubjectAccessReview", want: true},
		{name: "a GVK in another group does not match", group: "example.io", version: "v1", kind: "Pod", want: false, taggedOnly: true},
		{name: "a GVK in another version does not match", version: "v2", kind: "Pod", want: false, taggedOnly: true},
		{name: "a kind no operation serves is cluster-scoped", version: "v1", kind: "PodList", want: false},
		{name: "an empty kind matches no path", version: "v1", kind: "", want: false},
	}

	for _, tagged := range []bool{true, false} {
		for _, tt := range tests {
			if tt.taggedOnly && !tagged {
				continue
			}
			t.Run(fmt.Sprintf("tagged=%v/%s", tagged, tt.name), func(t *testing.T) {
				got := getResourceScope(specs[tagged], tt.group, tt.version, tt.kind)
				if got != tt.want {
					t.Errorf("getResourceScope(%q, %q, %q) = %v, want %v", tt.group, tt.version, tt.kind, got, tt.want)
				}
			})
		}
	}
}

// TestGetResourceScopeExtensionShapes covers operation tags that are not the
// object Kubernetes emits: none may panic, a missing "group" reads as the core
// group, and a tag that is not an object of strings counts as no tag, so the
// path-segment fallback decides.
func TestGetResourceScopeExtensionShapes(t *testing.T) {
	tests := []struct {
		name string
		ext  string
		want bool
	}{
		{name: "core tag without a group key", ext: `{"version": "v1", "kind": "Pod"}`, want: true},
		{name: "non-string group is not a tag and falls back to path segments", ext: `{"group": 1, "version": "v1", "kind": "Pod"}`, want: true},
		{name: "tag for another kind on the pods path", ext: `{"group": "", "version": "v1", "kind": "Binding"}`, want: false},
		{name: "list instead of object falls back to path segments", ext: `[{"group": "", "version": "v1", "kind": "Pod"}]`, want: true},
		{name: "string instead of object falls back to path segments", ext: `"v1/Pod"`, want: true},
		{name: "null falls back to path segments", ext: `null`, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := `{"paths": {"/api/v1/namespaces/{namespace}/pods": {"get": {"x-kubernetes-group-version-kind": ` + tt.ext + `}}}}`
			got := getResourceScope(mustParseSpecPaths(t, spec), "", "v1", "Pod")
			if got != tt.want {
				t.Errorf("getResourceScope() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseSpecPathsWithoutPaths(t *testing.T) {
	if _, err := parseSpecPaths(`{"openapi": "3.0.0"}`); err == nil {
		t.Fatal("parseSpecPaths() error = nil, want an error for a spec without paths")
	}
}

// TestGenerateFromOpenAPIWithoutPaths checks that a spec without paths still
// generates its components, as cluster-scoped, instead of failing.
func TestGenerateFromOpenAPIWithoutPaths(t *testing.T) {
	spec := `{
		"openapi": "3.0.0",
		"info": {"title": "test", "version": "1.0"},
		"components": {"schemas": {"Pod": {
			"type": "object",
			"x-kubernetes-group-version-kind": [{"group": "", "version": "v1", "kind": "Pod"}]
		}}}
	}`
	comps, err := GenerateFromOpenAPI(spec, scopeTestPackage{})
	if err != nil {
		t.Fatalf("GenerateFromOpenAPI() error = %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("GenerateFromOpenAPI() returned %d components, want 1", len(comps))
	}
	if comps[0].Metadata.IsNamespaced {
		t.Error("IsNamespaced = true, want false for a spec without paths")
	}
}

type scopeTestPackage struct{}

func (scopeTestPackage) GenerateComponents(string) ([]component.ComponentDefinition, error) {
	return nil, nil
}
func (scopeTestPackage) GetVersion() string   { return "v1.0.0" }
func (scopeTestPackage) GetSourceURL() string { return "" }
func (scopeTestPackage) GetName() string      { return "kubernetes" }

// TestGenerateFromOpenAPIResourceScope runs the scope check end to end, so it
// also covers that the operation tags survive getResolvedManifest's
// kin-openapi round trip.
func TestGenerateFromOpenAPIResourceScope(t *testing.T) {
	comps, err := GenerateFromOpenAPI(scopeTestSpec(t, true), scopeTestPackage{})
	if err != nil {
		t.Fatalf("GenerateFromOpenAPI() error = %v", err)
	}

	want := map[string]bool{
		"Namespace":                false,
		"PersistentVolume":         false,
		"PersistentVolumeClaim":    true,
		"Pod":                      true,
		"Endpoints":                true,
		"NetworkPolicy":            true,
		"Ingress":                  true,
		"IngressClass":             false,
		"Gateway":                  true,
		"CSIStorageCapacity":       true,
		"SubjectAccessReview":      false,
		"LocalSubjectAccessReview": true,
	}
	got := map[string]bool{}
	for _, c := range comps {
		got[c.Component.Kind] = c.Metadata.IsNamespaced
	}
	for kind, wantNamespaced := range want {
		isNamespaced, ok := got[kind]
		if !ok {
			t.Errorf("%s: no component generated", kind)
			continue
		}
		if isNamespaced != wantNamespaced {
			t.Errorf("%s: IsNamespaced = %v, want %v", kind, isNamespaced, wantNamespaced)
		}
	}
}

// TestGenerateFromOpenAPIUnquotedStatusCodes checks that a YAML spec with
// unquoted response codes (200:), which decode as numbers and not as strings,
// gives the same component as the same spec with quoted ones ("200":).
func TestGenerateFromOpenAPIUnquotedStatusCodes(t *testing.T) {
	const spec = `
openapi: "3.0.0"
info:
  title: test
  version: "1.0"
paths:
  /api/v1/namespaces/{namespace}/pods:
    get:
      responses:
        %s:
          description: OK
      x-kubernetes-group-version-kind:
        group: ""
        version: v1
        kind: Pod
components:
  schemas:
    Pod:
      type: object
      properties:
        spec:
          type: object
          properties:
            hostname:
              type: string
      x-kubernetes-group-version-kind:
        - group: ""
          version: v1
          kind: Pod
`
	generate := func(statusCode string) component.ComponentDefinition {
		t.Helper()
		comps, err := GenerateFromOpenAPI(fmt.Sprintf(spec, statusCode), scopeTestPackage{})
		if err != nil {
			t.Fatalf("status code %s: GenerateFromOpenAPI() error = %v", statusCode, err)
		}
		if len(comps) != 1 {
			t.Fatalf("status code %s: GenerateFromOpenAPI() returned %d components, want 1", statusCode, len(comps))
		}
		return comps[0]
	}

	quoted, unquoted := generate(`"200"`), generate(`200`)
	if !unquoted.Metadata.IsNamespaced {
		t.Error("IsNamespaced = false, want true for a namespaced kind")
	}
	if !reflect.DeepEqual(unquoted, quoted) {
		t.Errorf("component with unquoted status codes = %+v, want %+v", unquoted, quoted)
	}
}

// An OpenAPI spec without schemas is a different failure from an unreadable CRD schema.
func TestErrNoSchemasFoundHasItsOwnCode(t *testing.T) {
	if got := meshkiterrors.GetCode(ErrNoSchemasFound); got != ErrNoSchemasFoundCode {
		t.Errorf("ErrNoSchemasFound code = %q, want %q", got, ErrNoSchemasFoundCode)
	}
	if got := meshkiterrors.GetCode(ErrGetSchema(fmt.Errorf("bad schema"))); got != ErrGetSchemaCode {
		t.Errorf("ErrGetSchema code = %q, want %q", got, ErrGetSchemaCode)
	}
	if ErrNoSchemasFoundCode == ErrGetSchemaCode {
		t.Errorf("ErrNoSchemasFound and ErrGetSchema share code %q", ErrGetSchemaCode)
	}
}
