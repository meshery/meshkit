package cel

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	k8scel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
)

// Warning is a CEL validation rule (x-kubernetes-validations) that a
// configuration does not satisfy.
type Warning struct {
	// Path is a JSON pointer to the value the rule is declared on, e.g. /spec/pdb.
	Path string `json:"path"`
	// Message is the rule's message, as the Kubernetes API server reports it.
	Message string `json:"message"`
}

func (w Warning) String() string {
	return w.Path + ": " + w.Message
}

// Result is the outcome of evaluating a schema's CEL rules against a
// configuration.
type Result struct {
	// Warnings holds one entry per rule the configuration violates.
	Warnings []Warning
	// NotEvaluated counts rule checks that could not run: rules that reference
	// fields component schemas do not keep (such as status), and checks that
	// ran out of evaluation cost budget. They are not reported as warnings,
	// since they say nothing about the configuration.
	NotEvaluated int
}

// cacheSize bounds the number of compiled schemas kept in memory.
const cacheSize = 256

// entry is a schema converted for the Kubernetes CEL validator. Compiling a
// schema's rules is the expensive step (about 26 ms per schema on average
// across Meshery's models, about 1.1 s for the largest), so entries are cached
// by a hash of the schema text. A schema that cannot be converted is cached
// too, with its error, so it is not retried on every validation.
type entry struct {
	schema    *structuralschema.Structural
	validator *k8scel.Validator // nil when the schema declares no rules
	err       error
}

// lruCache is a small, mutex-guarded LRU cache of converted schemas.
type lruCache struct {
	mu    sync.Mutex
	size  int
	order *list.List // front = most recently used; values are *cacheItem
	items map[[sha256.Size]byte]*list.Element
}

type cacheItem struct {
	key   [sha256.Size]byte
	value *entry
}

func newLRUCache(size int) *lruCache {
	return &lruCache{size: size, order: list.New(), items: make(map[[sha256.Size]byte]*list.Element, size)}
}

func (c *lruCache) get(key [sha256.Size]byte) (*entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*cacheItem).value, true
}

func (c *lruCache) add(key [sha256.Size]byte, value *entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value.(*cacheItem).value = value
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&cacheItem{key: key, value: value})
	if c.order.Len() > c.size {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*cacheItem).key)
	}
}

func (c *lruCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

var cache = newLRUCache(cacheSize)

// rulesKeyword is the schema extension that carries CEL rules. A schema
// that does not mention it has no rules, which is true of most component
// schemas, so they skip conversion entirely.
var rulesKeyword = []byte("x-kubernetes-validations")

// Validate evaluates the CEL validation rules (x-kubernetes-validations)
// declared in schemaBytes against config, with the Kubernetes API server's own
// CRD validator and cost limits. It evaluates the configuration as a new
// object, as the API server does on create: rules that compare against the old
// object (oldSelf) are not evaluated.
//
// A violated rule is reported in the result's Warnings, not as an error. An
// error is returned only if the schema cannot be converted to a Kubernetes
// structural schema or config cannot be encoded; the schema's rules are then
// not evaluated.
//
// It is safe for concurrent use.
func Validate(ctx context.Context, schemaBytes []byte, config map[string]interface{}) (Result, error) {
	if !bytes.Contains(schemaBytes, rulesKeyword) {
		return Result{}, nil
	}
	e := load(schemaBytes)
	if e.err != nil {
		return Result{}, e.err
	}
	if e.validator == nil {
		return Result{}, nil
	}
	obj, err := toUnstructured(config)
	if err != nil {
		return Result{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	errs, _ := e.validator.Validate(ctx, nil, e.schema, obj, nil, celconfig.RuntimeCELCostBudget)
	var res Result
	for _, fe := range errs {
		if !isRuleViolation(fe) {
			res.NotEvaluated++
			continue
		}
		res.Warnings = append(res.Warnings, Warning{
			Path:    fieldPathToPointer(fe.Field),
			Message: fe.Detail,
		})
	}
	return res, nil
}

// load converts schemaBytes for the CEL validator, using the cache when the
// same schema has been converted before.
func load(schemaBytes []byte) *entry {
	key := sha256.Sum256(schemaBytes)
	if e, ok := cache.get(key); ok {
		return e
	}
	e := &entry{}
	s, err := structuralSchema(schemaBytes)
	if err != nil {
		e.err = err
	} else {
		e.schema = s
		// The schema describes a whole Kubernetes object, so it is a resource
		// root: apiVersion, kind and metadata are available to rules.
		e.validator = k8scel.NewValidator(s, true, celconfig.PerCallLimit)
	}
	cache.add(key, e)
	return e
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
// as different types, and integer fields hold int64 on a real cluster.
func toUnstructured(config map[string]interface{}) (interface{}, error) {
	b, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to encode the configuration: %w", err)
	}
	var obj interface{}
	if err := utiljson.Unmarshal(b, &obj); err != nil {
		return nil, fmt.Errorf("failed to decode the configuration: %w", err)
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
func fieldPathToPointer(path string) string {
	// A rule on the root object has no path; field.Path renders that as "<nil>".
	if path == "" || path == "<nil>" {
		return "/"
	}
	var b, seg strings.Builder
	flush := func() {
		if seg.Len() == 0 {
			return
		}
		b.WriteByte('/')
		b.WriteString(pointerEscaper.Replace(seg.String()))
		seg.Reset()
	}
	for i := 0; i < len(path); i++ {
		switch c := path[i]; c {
		case '.':
			flush()
		case '[':
			end := strings.IndexByte(path[i:], ']')
			if end < 0 {
				seg.WriteString(path[i:])
				i = len(path)
				continue
			}
			flush()
			seg.WriteString(path[i+1 : i+end])
			flush()
			i += end
		default:
			seg.WriteByte(c)
		}
	}
	flush()
	return b.String()
}

// pointerEscaper escapes a JSON pointer reference token (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")
