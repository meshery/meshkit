package cel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	k8scel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
)

// Warning is a CEL validation rule (x-kubernetes-validations) that a
// configuration does not satisfy.
type Warning struct {
	// Path is a JSON pointer to the value the rule is declared on, e.g. /spec/pdb.
	// It is empty for the root object.
	Path string `json:"path"`
	// Message is the rule's message, as the Kubernetes API server reports it.
	Message string `json:"message"`
}

func (w Warning) String() string {
	if w.Path == "" {
		return w.Message
	}
	return w.Path + ": " + w.Message
}

// Result is the outcome of evaluating a schema's CEL rules against a
// configuration.
type Result struct {
	// Warnings holds one entry per rule the configuration violates, sorted by
	// path.
	Warnings []Warning
	// NotEvaluated counts rule checks that could not run: rules that reference
	// fields component schemas do not keep (such as status), and checks that
	// ran out of evaluation cost budget. They are not reported as warnings,
	// since they say nothing about the configuration.
	NotEvaluated int
}

// rulesKeyword is the schema extension that carries CEL rules. A schema
// that does not mention it has no rules, which is true of most component
// schemas, so they skip conversion entirely.
var rulesKeyword = []byte("x-kubernetes-validations")

// Validate evaluates the CEL validation rules (x-kubernetes-validations)
// declared in schemaBytes against config, with the Kubernetes API server's own
// CRD validator and cost limits. It evaluates the configuration as a new
// object, as the API server does on create: the schema's defaults are applied to
// a copy of config first, and rules that compare against the old object
// (oldSelf) are not evaluated.
//
// A violated rule is reported in the result's Warnings, not as an error. An
// error is returned only if the schema cannot be converted to a Kubernetes
// structural schema or config cannot be encoded; the schema's rules are then
// not evaluated.
//
// The schema's rules are compiled on every call, which can take from
// milliseconds to about a second for the largest CRDs. It is safe for
// concurrent use.
func Validate(ctx context.Context, schemaBytes []byte, config map[string]interface{}) (Result, error) {
	if !bytes.Contains(schemaBytes, rulesKeyword) {
		return Result{}, nil
	}
	s, err := structuralSchema(schemaBytes)
	if err != nil {
		return Result{}, err
	}
	// The schema describes a whole Kubernetes object, so it is a resource
	// root: apiVersion, kind and metadata are available to rules.
	validator := k8scel.NewValidator(s, true, celconfig.PerCallLimit)
	if validator == nil {
		return Result{}, nil
	}
	obj, err := toUnstructured(config)
	if err != nil {
		return Result{}, err
	}
	defaulting.Default(obj, s)
	defaulting.PruneNonNullableNullsWithoutDefaults(obj, s)
	if ctx == nil {
		ctx = context.Background()
	}

	errs, _ := validator.Validate(ctx, nil, s, obj, nil, celconfig.RuntimeCELCostBudget)
	var res Result
	for _, fe := range errs {
		if !isRuleViolation(fe) {
			res.NotEvaluated++
			continue
		}
		message := fe.Detail
		if message == "" {
			message = fe.ErrorBody()
		}
		res.Warnings = append(res.Warnings, Warning{
			Path:    fieldPathToPointer(fe.Field, s),
			Message: message,
		})
	}
	slices.SortStableFunc(res.Warnings, func(a, b Warning) int {
		return strings.Compare(a.Path, b.Path)
	})
	return res, nil
}

// structuralSchema converts an OpenAPI v3 schema, as found in a CRD's
// openAPIV3Schema, to the structural schema the Kubernetes CEL validator
// works on.
func structuralSchema(schemaBytes []byte) (*structuralschema.Structural, error) {
	var v1 apiextensionsv1.JSONSchemaProps
	if err := json.Unmarshal(schemaBytes, &v1); err != nil {
		return nil, ErrCELSchema(err)
	}
	var internal apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(&v1, &internal, nil); err != nil {
		return nil, ErrCELSchema(err)
	}
	s, err := structuralschema.NewStructural(&internal)
	if err != nil {
		return nil, ErrCELSchema(fmt.Errorf("schema is not structural: %w", err))
	}
	return s, nil
}

// toUnstructured re-decodes config the way the API server decodes a request
// body, so whole numbers become int64 rather than float64. CEL treats the two
// as different types, and integer fields hold int64 on a real cluster. A nil
// config is an empty object.
func toUnstructured(config map[string]interface{}) (interface{}, error) {
	if config == nil {
		config = map[string]interface{}{}
	}
	b, err := json.Marshal(config)
	if err != nil {
		return nil, ErrCELConfig(fmt.Errorf("failed to encode the configuration: %w", err))
	}
	var obj interface{}
	if err := utiljson.Unmarshal(b, &obj); err != nil {
		return nil, ErrCELConfig(fmt.Errorf("failed to decode the configuration: %w", err))
	}
	return obj, nil
}

// notEvaluatedDetails are fragments of the details the Kubernetes CEL
// validator gives when it cannot evaluate a rule, as opposed to a rule the
// value violates. See validateExpressions in
// k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/validation.go.
var notEvaluatedDetails = []string{
	"rule compile error",
	"rule compiler initialization error",
	"runtime cost could not be calculated",
	"running out of cost budget",
	"call cost exceeds limit",
	"did not match a supported operator, function or macro signature",
	" evaluating rule: ",
}

// isRuleViolation reports whether fe says that the value violates a rule,
// rather than that a rule could not be evaluated.
func isRuleViolation(fe *field.Error) bool {
	if fe == nil || fe.Type == field.ErrorTypeInternal {
		return false
	}
	for _, d := range notEvaluatedDetails {
		if strings.Contains(fe.Detail, d) {
			return false
		}
	}
	return true
}

// fieldPathToPointer turns a Kubernetes field path, such as
// "spec.containers[0].name" or "metadata.labels[app]", into a JSON pointer
// ("/spec/containers/0/name"), the format validation problems use elsewhere.
// Field paths do not escape names, so s, the schema the path was reported
// against, decides where a name containing '.' or ']' ends.
func fieldPathToPointer(path string, s *structuralschema.Structural) string {
	// A rule on the root object has no path; field.Path renders that as "<nil>".
	if path == "" || path == "<nil>" {
		return ""
	}
	pointer, _ := resolveFieldPath("."+path, s)
	return pointer
}

// resolveFieldPath resolves path, the rest of a field path below the value s
// describes, and reports whether it names a value s declares.
func resolveFieldPath(path string, s *structuralschema.Structural) (string, bool) {
	if path == "" {
		return "", true
	}
	if s == nil || (path[0] != '.' && path[0] != '[') {
		return "", false
	}
	path = strings.TrimPrefix(path, ".")

	// Prefer the longest property name, so the result does not depend on map order.
	var pointer, matched string
	found := false
	for name := range s.Properties {
		rest, ok := strings.CutPrefix(path, name)
		if !ok || (found && len(name) < len(matched)) {
			continue
		}
		prop := s.Properties[name]
		if sub, ok := resolveFieldPath(rest, &prop); ok {
			pointer, matched, found = "/"+pointerEscaper.Replace(name)+sub, name, true
		}
	}
	if found || !strings.HasPrefix(path, "[") {
		return pointer, found
	}

	element := s.Items
	if s.AdditionalProperties != nil {
		element = s.AdditionalProperties.Structural
	}
	for i := 1; i < len(path); i++ {
		if path[i] != ']' {
			continue
		}
		if sub, ok := resolveFieldPath(path[i+1:], element); ok {
			return "/" + pointerEscaper.Replace(path[1:i]) + sub, true
		}
	}
	return "", false
}

// pointerEscaper escapes a JSON pointer reference token (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")
