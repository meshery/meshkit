package cel

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// fuzzMaxInputBytes caps each fuzzed input. Rules are compiled on every call,
// which takes up to about a second for the largest CRDs, so large inputs would
// spend the fuzzing time on a few slow calls instead of many varied ones.
const fuzzMaxInputBytes = 16 << 10

// messageExpressionSchema reports a violated rule through a messageExpression.
const messageExpressionSchema = `{
	"type": "object",
	"properties": {
		"spec": {
			"type": "object",
			"properties": {"replicas": {"type": "integer"}},
			"x-kubernetes-validations": [
				{"rule": "!has(self.replicas) || self.replicas <= 3", "messageExpression": "'replicas must be at most 3, got ' + string(self.replicas)"}
			]
		}
	}
}`

// labelsSchema reports every label, so each key becomes a warning path.
const labelsSchema = `{
	"type": "object",
	"properties": {
		"labels": {
			"type": "object",
			"additionalProperties": {"type": "string", "x-kubernetes-validations": [{"rule": "false", "message": "invalid"}]}
		}
	}
}`

// FuzzValidate checks that Validate never panics on any schema or
// configuration, and that every result keeps the guarantees Result documents.
func FuzzValidate(f *testing.F) {
	for _, seed := range []struct{ schema, config string }{
		{noRulesSchema, `{"serviceName": "web", "port": 80}`},
		{pdbSchema, `{"spec": {"pdb": {"minAvailable": 1, "maxUnavailable": 1}}}`},
		{pdbSchema, `{"spec": {"replicas": 11, "pdb": {"minAvailable": 1}}}`},
		// Two warnings on different paths, so the order of warnings is checked.
		{pdbSchema, `{"spec": {"replicas": 20, "pdb": {"minAvailable": 1, "maxUnavailable": 1}}}`},
		// Keys with "~" and "/", which a JSON pointer must escape.
		{labelsSchema, `{"labels": {"a~b": "x", "app/x": "y"}}`},
		{statusSchema, `{"spec": {"size": 3}}`},
		{backendSchema, `{"ref": {"name": "svc"}}`},
		{backendSchema, `{"ref": {"kind": "Service", "name": "svc", "port": 8080}}`},
		{ratioSchema, `{"spec": {"numerator": 1, "denominator": 0}}`},
		{ratioSchema, `{"spec": {"ports": [80]}}`},
		{ratioSchema, `{"spec": {"maxReplicas": 3}}`},
		{messageExpressionSchema, `{"spec": {"replicas": 5}}`},
		{`{"type": "object", "x-kubernetes-\u0076alidations": [{"rule": "false", "message": "invalid"}]}`, `{}`},
		{`{"description": "a \u003c b", "type": "object", "properties": {"a": {}}}`, `{"a": 1}`},
		{`{"type": "object", "x-kubernetes-validations": [{"rule": "self.", "message": "bad"}]}`, `{}`},
		{`{"type": "object", "x-kubernetes-validations": [`, `{}`},
		{`not json`, `null`},
	} {
		f.Add([]byte(seed.schema), []byte(seed.config))
	}

	f.Fuzz(func(t *testing.T, schema, configJSON []byte) {
		if len(schema) > fuzzMaxInputBytes || len(configJSON) > fuzzMaxInputBytes {
			return
		}
		// Configurations reach Validate already decoded, so inputs that do
		// not decode to a JSON object (or null) are not interesting.
		var config map[string]interface{}
		if err := json.Unmarshal(configJSON, &config); err != nil {
			return
		}

		res, err := Validate(context.Background(), schema, config)

		if err != nil {
			if len(res.Warnings) != 0 || res.NotEvaluated != 0 {
				t.Fatalf("an error must come with an empty result, got %+v with %v", res, err)
			}
			return
		}
		if res.NotEvaluated < 0 {
			t.Fatalf("NotEvaluated = %d, want >= 0", res.NotEvaluated)
		}
		if !slices.IsSortedFunc(res.Warnings, func(a, b Warning) int {
			return strings.Compare(a.Path, b.Path)
		}) {
			t.Fatalf("warnings are not sorted by path: %+v", res.Warnings)
		}
		for _, w := range res.Warnings {
			if !isJSONPointer(w.Path) {
				t.Fatalf("warning path %q is not a JSON pointer", w.Path)
			}
		}
	})
}

// isJSONPointer reports whether p is an RFC 6901 JSON pointer: empty for the
// whole document, otherwise "/" followed by reference tokens in which "~" only
// appears escaped, as "~0" or "~1".
func isJSONPointer(p string) bool {
	if p == "" {
		return true
	}
	if p[0] != '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] == '~' && (i+1 == len(p) || (p[i+1] != '0' && p[i+1] != '1')) {
			return false
		}
	}
	return true
}
