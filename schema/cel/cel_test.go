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

func TestValidate_ReturnsWarningsInAStableOrder(t *testing.T) {
	config := map[string]interface{}{
		"spec": map[string]interface{}{
			"replicas": 20,
			"pdb":      map[string]interface{}{"minAvailable": 1, "maxUnavailable": 1},
		},
	}
	for i := 0; i < 50; i++ {
		res := validateCEL(t, pdbSchema, config)
		if len(res.Warnings) != 2 || res.Warnings[0].Path != "/spec/pdb" || res.Warnings[1].Path != "/spec/replicas" {
			t.Fatalf("call %d: expected warnings for /spec/pdb then /spec/replicas, got %v", i, res.Warnings)
		}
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

func TestValidate_UnencodableConfig(t *testing.T) {
	_, err := Validate(context.Background(), []byte(pdbSchema), map[string]interface{}{
		"spec": map[interface{}]interface{}{true: 1},
	})
	if meshkiterrors.GetCode(err) != ErrCELConfigCode {
		t.Fatalf("expected a %s error, got %v", ErrCELConfigCode, err)
	}
}

// backendSchema carries the Gateway API rule on backend references, whose
// group and kind have defaults, and a rule satisfied only by a default.
const backendSchema = `{
	"type": "object",
	"properties": {
		"ref": {
			"type": "object",
			"properties": {
				"group": {"type": "string", "default": ""},
				"kind": {"type": "string", "default": "Service"},
				"name": {"type": "string"},
				"port": {"type": "integer"}
			},
			"x-kubernetes-validations": [
				{
					"rule": "(size(self.group) == 0 && self.kind == 'Service') ? has(self.port) : true",
					"message": "Must have port for Service reference"
				},
				{"rule": "!has(self.name) || has(self.kind)", "message": "name requires kind"}
			]
		}
	}
}`

func TestValidate_AppliesDefaultsBeforeRules(t *testing.T) {
	ref := map[string]interface{}{"name": "x"}
	config := map[string]interface{}{"ref": ref}

	res := validateCEL(t, backendSchema, config)
	if len(res.Warnings) != 1 || res.Warnings[0].Message != "Must have port for Service reference" || res.NotEvaluated != 0 {
		t.Fatalf("expected only the port rule to be violated, got %+v", res)
	}
	if len(ref) != 1 {
		t.Fatalf("the caller's configuration was modified: %v", ref)
	}

	ref["port"] = 80
	res = validateCEL(t, backendSchema, config)
	if len(res.Warnings) != 0 || res.NotEvaluated != 0 {
		t.Fatalf("expected no warnings, got %+v", res)
	}
}

// The API server drops a null for a field that is not nullable, so it counts
// as unset.
func TestValidate_TreatsNonNullableNullAsUnset(t *testing.T) {
	res := validateCEL(t, pdbSchema, map[string]interface{}{
		"spec": map[string]interface{}{
			"pdb": map[string]interface{}{"minAvailable": 1, "maxUnavailable": nil},
		},
	})
	if len(res.Warnings) != 0 || res.NotEvaluated != 0 {
		t.Fatalf("expected no warnings, got %+v", res)
	}
}

// The API server always evaluates a new object, so a component without any
// configuration is checked like an empty one.
func TestValidate_EvaluatesAMissingConfigAsAnEmptyObject(t *testing.T) {
	const schema = `{
		"type": "object",
		"properties": {"spec": {"type": "object"}},
		"x-kubernetes-validations": [{"rule": "has(self.spec)", "message": "spec is required"}]
	}`
	for name, config := range map[string]map[string]interface{}{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			res := validateCEL(t, schema, config)
			if len(res.Warnings) != 1 || res.Warnings[0].Message != "spec is required" {
				t.Fatalf("expected the root rule to be violated, got %+v", res)
			}
		})
	}
}

func TestValidate_DuplicateReasonHasAMessage(t *testing.T) {
	res := validateCEL(t, `{
		"type": "object",
		"properties": {
			"ports": {
				"type": "array",
				"items": {"type": "integer"},
				"x-kubernetes-validations": [
					{"rule": "self.all(p, self.exists_one(q, q == p))", "message": "ports must be unique", "reason": "FieldValueDuplicate"}
				]
			}
		}
	}`, map[string]interface{}{"ports": []interface{}{80, 80}})
	if len(res.Warnings) != 1 {
		t.Fatalf("expected 1 warning, got %+v", res)
	}
	// k8s.io/apiextensions-apiserver v0.35+ omits the "array" value placeholder for FieldValueDuplicate.
	if want := `/ports: Duplicate value`; res.Warnings[0].String() != want {
		t.Fatalf("warning = %q, want %q", res.Warnings[0].String(), want)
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

func TestValidate_ReportsPathsAsJSONPointers(t *testing.T) {
	const failing = `"x-kubernetes-validations": [{"rule": "false", "message": "invalid"}]`
	const leaf = `{"type": "string", ` + failing + `}`
	object := func(properties string) string {
		return `{"type": "object", "properties": {` + properties + `}}`
	}
	type m = map[string]interface{}

	for name, tc := range map[string]struct {
		schema string
		config m
		want   string
	}{
		"root":                {`{"type": "object", ` + failing + `}`, m{}, ""},
		"nested property":     {object(`"spec": ` + object(`"name": `+leaf)), m{"spec": m{"name": "x"}}, "/spec/name"},
		"list item":           {object(`"list": {"type": "array", "items": ` + object(`"name": `+leaf) + `}`), m{"list": []interface{}{m{"name": "x"}}}, "/list/0/name"},
		"property with a dot": {object(`"data": ` + object(`"tls": `+object(`"key": `+leaf)+`, "tls.crt": `+leaf)), m{"data": m{"tls.crt": "x"}}, "/data/tls.crt"},
		"key with a slash":    {object(`"labels": {"type": "object", "additionalProperties": ` + leaf + `}`), m{"labels": m{"app/x": "x"}}, "/labels/app~1x"},
		"key with a tilde":    {object(`"labels": {"type": "object", "additionalProperties": ` + leaf + `}`), m{"labels": m{"a~b": "x"}}, "/labels/a~0b"},
		"key with a bracket":  {object(`"labels": {"type": "object", "additionalProperties": ` + leaf + `}`), m{"labels": m{"a]b.c]": "x"}}, "/labels/a]b.c]"},
		"rule fieldPath": {
			object(`"labels": {"type": "object", "additionalProperties": {"type": "string"},
				"x-kubernetes-validations": [{"rule": "false", "message": "invalid", "fieldPath": "['app']"}]}`),
			m{"labels": m{}}, "/labels/app",
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := validateCEL(t, tc.schema, tc.config)
			if len(res.Warnings) != 1 {
				t.Fatalf("expected 1 warning, got %+v", res)
			}
			if got := res.Warnings[0].Path; got != tc.want {
				t.Errorf("path = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWarning_StringForTheRootObject(t *testing.T) {
	if got := (Warning{Message: "invalid"}).String(); got != "invalid" {
		t.Fatalf("String() = %q, want %q", got, "invalid")
	}
}

// A rule's own message decides nothing: a violated rule whose message looks
// like an evaluator diagnostic is still reported.
func TestValidate_ReportsRulesWhoseMessageLooksLikeADiagnostic(t *testing.T) {
	for _, message := range []string{
		"rule compile error",
		"rule compile error: bad",
		"x evaluating rule: y",
		"validation failed due to running out of cost budget",
	} {
		t.Run(message, func(t *testing.T) {
			schema := `{"type": "object", "properties": {"spec": {"type": "object",
				"x-kubernetes-validations": [{"rule": "false", "message": "` + message + `"}]}}}`
			res := validateCEL(t, schema, map[string]interface{}{"spec": map[string]interface{}{}})
			if len(res.Warnings) != 1 || res.Warnings[0].Message != message || res.NotEvaluated != 0 {
				t.Fatalf("expected the rule to be reported with its message, got %+v", res)
			}
		})
	}
}

// A messageExpression's text is not declared in the schema, so only text in
// the validator's form for a diagnostic is counted as one.
func TestValidate_ReportsMessageExpressionsThatLookLikeADiagnostic(t *testing.T) {
	for _, message := range []string{
		"replicas exceed budget, no further validation rules will be run",
		"replicas running out of cost budget",
		"no such key evaluating rule: other",
		"'x': call arguments did not match a supported operator, function or macro signature for rule: other",
	} {
		t.Run(message, func(t *testing.T) {
			schema := `{"type": "object", "properties": {"spec": {"type": "object",
				"x-kubernetes-validations": [{"rule": "false", "messageExpression": "\"` + message + `\""}]}}}`
			res := validateCEL(t, schema, map[string]interface{}{"spec": map[string]interface{}{}})
			if len(res.Warnings) != 1 || res.Warnings[0].Message != message || res.NotEvaluated != 0 {
				t.Fatalf("expected the rule to be reported with its message, got %+v", res)
			}
		})
	}
}

// ratioSchema has rules that fail at runtime on some configurations.
const ratioSchema = `{
	"type": "object",
	"properties": {
		"spec": {
			"type": "object",
			"properties": {
				"numerator": {"type": "integer"},
				"denominator": {"type": "integer"},
				"minReplicas": {"type": "integer"},
				"maxReplicas": {"type": "integer"},
				"ports": {"type": "array", "maxItems": 10, "items": {"type": "integer"}}
			},
			"x-kubernetes-validations": [
				{"rule": "!has(self.numerator) || self.numerator / self.denominator > 0", "message": "ratio must be positive"},
				{"rule": "!has(self.ports) || self.ports[1] > 0", "message": "second port must be positive"},
				{"rule": "!has(self.maxReplicas) || self.minReplicas <= self.maxReplicas", "message": "min exceeds max"}
			]
		}
	}
}`

// A rule that fails at runtime is counted, not reported: an unset optional
// field may be one Meshery sets later.
func TestValidate_CountsRuntimeFailures(t *testing.T) {
	for name, spec := range map[string]map[string]interface{}{
		"unset optional field": {"maxReplicas": 3},
		"division by zero":     {"numerator": 1, "denominator": 0},
		"index out of range":   {"ports": []interface{}{80}},
	} {
		t.Run(name, func(t *testing.T) {
			res := validateCEL(t, ratioSchema, map[string]interface{}{"spec": spec})
			if len(res.Warnings) != 0 || res.NotEvaluated != 1 {
				t.Fatalf("expected the rule to be counted as not evaluated, got %+v", res)
			}
		})
	}
}

// JSON allows escaped characters in keys, so an escaped spelling of
// x-kubernetes-validations still declares rules.
func TestValidate_FindsRulesUnderAnEscapedKey(t *testing.T) {
	res := validateCEL(t, `{"type": "object",
		"x-kubernetes-\u0076alidations": [{"rule": "false", "message": "invalid"}]}`, map[string]interface{}{})
	if len(res.Warnings) != 1 || res.Warnings[0].Message != "invalid" {
		t.Fatalf("expected the escaped rule to be reported, got %+v", res)
	}
}

// Escapes alone do not make a schema without rules go through conversion, so
// a schema that is not structural still gives an empty result.
func TestValidate_EscapedSchemaWithoutRules(t *testing.T) {
	res := validateCEL(t, `{"description": "a \u003c b", "type": "object", "properties": {"a": {}}}`, map[string]interface{}{"a": 1})
	if len(res.Warnings) != 0 || res.NotEvaluated != 0 {
		t.Fatalf("expected an empty result, got %+v", res)
	}
}
