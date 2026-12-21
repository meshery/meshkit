package cel

import (
	"context"
	"sync"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

// noRulesSchema declares no CEL rules, like most component schemas.
const noRulesSchema = `{
	"type": "object",
	"properties": {
		"serviceName": {"type": "string"},
		"port": {"type": "integer"}
	}
}`

// pdbSchema carries the rule from the dragonfly model's Dragonfly component
// (v1.8.0) on spec.pdb, a create-time rule (replicas, compared with oldSelf)
// and an integer bound, so one schema covers each kind of rule.
const pdbSchema = `{
	"type": "object",
	"properties": {
		"spec": {
			"type": "object",
			"properties": {
				"replicas": {
					"type": "integer",
					"x-kubernetes-validations": [
						{"rule": "self == oldSelf", "message": "replicas is immutable"},
						{"rule": "self <= 10", "message": "replicas must be at most 10"}
					]
				},
				"pdb": {
					"type": "object",
					"properties": {
						"minAvailable": {"type": "integer"},
						"maxUnavailable": {"type": "integer"}
					},
					"x-kubernetes-validations": [
						{
							"rule": "!(has(self.minAvailable) && has(self.maxUnavailable))",
							"message": "minAvailable and maxUnavailable cannot be both set"
						}
					]
				}
			}
		}
	}
}`

// statusSchema has a rule on the root object that reads status, a field
// component schemas do not keep, so the rule cannot compile.
const statusSchema = `{
	"type": "object",
	"properties": {
		"spec": {"type": "object", "properties": {"size": {"type": "integer"}}}
	},
	"x-kubernetes-validations": [
		{"rule": "self.status.ready == true", "message": "status must be ready"}
	]
}`

func validateCEL(t *testing.T, schema string, config map[string]interface{}) Result {
	t.Helper()
	res, err := Validate(context.Background(), []byte(schema), config)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return res
}

func TestValidate_ReportsAViolatedRuleAsAWarning(t *testing.T) {
	res := validateCEL(t, pdbSchema, map[string]interface{}{
		"spec": map[string]interface{}{
			"pdb": map[string]interface{}{"minAvailable": 1, "maxUnavailable": 1},
		},
	})
	if len(res.Warnings) != 1 {
		t.Fatalf("expected 1 warning, got %d: %v", len(res.Warnings), res.Warnings)
	}
	want := "/spec/pdb: minAvailable and maxUnavailable cannot be both set"
	if got := res.Warnings[0].String(); got != want {
		t.Fatalf("warning = %q, want %q", got, want)
	}
}

func TestValidate_NoWarningWhenTheRuleHolds(t *testing.T) {
	res := validateCEL(t, pdbSchema, map[string]interface{}{
		"spec": map[string]interface{}{
			"pdb": map[string]interface{}{"minAvailable": 1},
		},
	})
	if len(res.Warnings) != 0 || res.NotEvaluated != 0 {
		t.Fatalf("expected no warnings, got %+v", res)
	}
}

// A rule that compares with oldSelf only applies to updates, so it is skipped
// for a new object, as on the API server. replicas: 3 differs from no old
// value, yet produces no warning.
func TestValidate_SkipsOldSelfRules(t *testing.T) {
	res := validateCEL(t, pdbSchema, map[string]interface{}{
		"spec": map[string]interface{}{"replicas": 3},
	})
	if len(res.Warnings) != 0 {
		t.Fatalf("expected no warnings, got %v", res.Warnings)
	}
}

// Configurations decoded by encoding/json hold numbers as float64. They must
// be evaluated as integers, as on a cluster, or every integer rule would fail
// to evaluate instead of reporting the violation.
func TestValidate_EvaluatesJSONNumbersAsIntegers(t *testing.T) {
	res := validateCEL(t, pdbSchema, map[string]interface{}{
		"spec": map[string]interface{}{"replicas": float64(20)},
	})
	if len(res.Warnings) != 1 || res.Warnings[0].Message != "replicas must be at most 10" {
		t.Fatalf("expected the replicas bound to be reported, got %+v", res)
	}
	if res.Warnings[0].Path != "/spec/replicas" {
		t.Fatalf("path = %q, want /spec/replicas", res.Warnings[0].Path)
	}
}

func TestValidate_CountsRulesThatCannotBeEvaluated(t *testing.T) {
	res := validateCEL(t, statusSchema, map[string]interface{}{
		"spec": map[string]interface{}{"size": 1},
	})
	if len(res.Warnings) != 0 {
		t.Fatalf("a rule that cannot compile must not be reported as a warning, got %v", res.Warnings)
	}
	if res.NotEvaluated == 0 {
		t.Fatalf("expected the status rule to be counted as not evaluated")
	}
}

func TestValidate_SchemaWithoutRules(t *testing.T) {
	res := validateCEL(t, noRulesSchema, map[string]interface{}{"serviceName": "web", "port": 80})
	if len(res.Warnings) != 0 || res.NotEvaluated != 0 {
		t.Fatalf("expected an empty result, got %+v", res)
	}
}

func TestValidate_UnloadableSchema(t *testing.T) {
	_, err := Validate(context.Background(), []byte(`{"x-kubernetes-validations": [`), map[string]interface{}{})
	if meshkiterrors.GetCode(err) != ErrCELSchemaCode {
		t.Fatalf("expected a %s error, got %v", ErrCELSchemaCode, err)
	}
}

func TestValidate_CachesCompiledSchemas(t *testing.T) {
	first := load([]byte(pdbSchema))
	second := load([]byte(pdbSchema))
	if first != second {
		t.Fatalf("expected the second load to reuse the cached entry")
	}
	if first.validator == nil {
		t.Fatalf("expected a validator for a schema with rules")
	}
}

func TestValidate_ConcurrentUse(t *testing.T) {
	config := map[string]interface{}{
		"spec": map[string]interface{}{
			"pdb": map[string]interface{}{"minAvailable": 1, "maxUnavailable": 1},
		},
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := Validate(context.Background(), []byte(pdbSchema), config)
			if err != nil || len(res.Warnings) != 1 {
				t.Errorf("unexpected result: %+v, %v", res, err)
			}
		}()
	}
	wg.Wait()
}

func TestFieldPathToPointer(t *testing.T) {
	for in, want := range map[string]string{
		"":                        "/",
		"<nil>":                   "/",
		"spec":                    "/spec",
		"spec.pdb":                "/spec/pdb",
		"spec.containers[0].name": "/spec/containers/0/name",
		"metadata.labels[app/x]":  "/metadata/labels/app~1x",
		"metadata.labels[a~b]":    "/metadata/labels/a~0b",
	} {
		if got := fieldPathToPointer(in); got != want {
			t.Errorf("fieldPathToPointer(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLRUCache_EvictsLeastRecentlyUsed(t *testing.T) {
	c := newLRUCache(2)
	k := func(b byte) (key [32]byte) { key[0] = b; return }
	a, b2, c3 := &entry{}, &entry{}, &entry{}
	c.add(k(1), a)
	c.add(k(2), b2)
	if _, ok := c.get(k(1)); !ok { // 1 is now most recently used
		t.Fatalf("expected key 1 to be cached")
	}
	c.add(k(3), c3) // evicts 2
	if _, ok := c.get(k(2)); ok {
		t.Fatalf("expected key 2 to be evicted")
	}
	if got, ok := c.get(k(1)); !ok || got != a {
		t.Fatalf("expected key 1 to survive eviction")
	}
	if c.len() != 2 {
		t.Fatalf("len = %d, want 2", c.len())
	}
}
