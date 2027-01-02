package component

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cueJson "cuelang.org/go/encoding/json"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/meshery/meshkit/generators/models"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/manifests"

	"gopkg.in/yaml.v3"

	"github.com/meshery/schemas/models/v1beta2/model"
	"github.com/meshery/schemas/models/v1beta3"
	"github.com/meshery/schemas/models/v1beta3/component"
)

func GenerateFromOpenAPI(resource string, pkg models.Package) ([]component.ComponentDefinition, error) {
	if resource == "" {
		return nil, nil
	}
	resource, err := getResolvedManifest(resource)
	if err != nil && errors.Is(err, ErrNoSchemasFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cuectx := cuecontext.New()
	cueParsedManExpr, err := cueJson.Extract("", []byte(resource))
	if err != nil {
		return nil, err
	}

	parsedManifest := cuectx.BuildExpr(cueParsedManExpr)
	definitions, err := utils.Lookup(parsedManifest, "components.schemas")

	if err != nil {
		return nil, err
	}

	fields, err := definitions.Fields()
	if err != nil {
		fmt.Printf("%v\n", err)
		return nil, err
	}
	components := make([]component.ComponentDefinition, 0)

	// Parsing the spec is expensive, so do it at most once, and only when a
	// component does not declare its own scope.
	specPaths := sync.OnceValues(func() (map[string]interface{}, error) {
		return parseSpecPaths(resource)
	})

	for fields.Next() {
		fieldVal := fields.Value()
		kindCue, err := utils.Lookup(fieldVal, `"x-kubernetes-group-version-kind"[0].kind`)
		if err != nil {
			continue
		}
		kind, err := kindCue.String()
		if err != nil {
			fmt.Printf("%v", err)
			continue
		}

		crd, err := fieldVal.MarshalJSON()
		if err != nil {
			fmt.Printf("%v", err)
			continue
		}
		versionCue, err := utils.Lookup(fieldVal, `"x-kubernetes-group-version-kind"[0].version`)
		if err != nil {
			continue
		}

		groupCue, err := utils.Lookup(fieldVal, `"x-kubernetes-group-version-kind"[0].group`)
		if err != nil {
			continue
		}

		version, _ := versionCue.String()
		group, _ := groupCue.String()
		apiVersion := version
		if group != "" {
			apiVersion = group + "/" + version
		}
		modified := make(map[string]interface{}) //Remove the given fields which is either not required by End user (like status) or is prefilled by system (like apiVersion, kind and metadata)
		err = json.Unmarshal(crd, &modified)
		if err != nil {
			fmt.Printf("%v", err)
			continue
		}

		modifiedProps, err := UpdateProperties(fieldVal, cue.ParsePath("properties.spec"), apiVersion)
		if err == nil {
			modified = modifiedProps
		}

		DeleteFields(modified)
		crd, err = json.Marshal(modified)
		if err != nil {
			fmt.Printf("%v", err)
			continue
		}

		// Determine if the resource is namespaced
		var isNamespaced bool

		scopeCue, err := utils.Lookup(fieldVal, `"x-kubernetes-resource".scope`)
		if err == nil {
			scope, err := scopeCue.String()
			if err == nil {
				switch scope {
				case "Namespaced":
					isNamespaced = true
				case "Cluster":
					isNamespaced = false
				}
			}
		} else {
			// Without usable paths the component stays cluster-scoped.
			paths, err := specPaths()
			if err == nil {
				isNamespaced = getResourceScope(paths, group, version, kind)
			}
		}

		c := component.ComponentDefinition{
			SchemaVersion: v1beta3.ComponentSchemaVersion,
			Format:        component.JSON,
			Component: component.Component{
				Kind:    kind,
				Version: apiVersion,
				Schema:  string(crd),
			},
			DisplayName: manifests.FormatToReadableString(kind),
			Metadata: component.ComponentDefinition_Metadata{
				IsNamespaced: isNamespaced,
			},
			Model: &model.ModelDefinition{
				SchemaVersion: v1beta3.ModelSchemaVersion,
				Model: model.Model{
					Version: pkg.GetVersion(),
				},
				Name:        pkg.GetName(),
				DisplayName: manifests.FormatToReadableString(pkg.GetName()),
				Metadata: &model.ModelDefinition_Metadata{
					AdditionalProperties: map[string]interface{}{
						"source_uri": pkg.GetSourceURL(),
					},
				},
			},
		}

		components = append(components, c)
	}
	return components, nil
}

// namespacedPathMarker is the path fragment that every namespace-scoped
// Kubernetes API path carries before its resource segment.
const namespacedPathMarker = "/namespaces/{namespace}/"

// parseSpecPaths returns the paths object of an OpenAPI spec. It returns an
// error when the spec cannot be parsed or has no paths object.
func parseSpecPaths(manifest string) (map[string]interface{}, error) {
	var m map[string]interface{}

	err := yaml.Unmarshal([]byte(manifest), &m)
	if err != nil {
		return nil, utils.ErrDecodeYaml(err)
	}

	paths, ok := m["paths"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("paths not found in manifest")
	}
	return paths, nil
}

// getResourceScope reports whether the resource identified by group, version
// and kind is namespace-scoped, by looking at the API paths of the spec, as
// returned by parseSpecPaths.
//
// Kubernetes OpenAPI specs tag every resource operation with
// x-kubernetes-group-version-kind, so a kind is namespaced exactly when one of
// its operations sits under a /namespaces/{namespace}/ path. A kind that no
// operation in this spec is tagged with is reported as cluster-scoped. Most
// such kinds are not resources at all (List wrappers, Status, WatchEvent), but
// a spec also embeds schemas it references from other group-versions, such as
// PersistentVolumeClaim in apps/v1 for StatefulSet volumeClaimTemplates. Only
// the spec that serves a kind can tell its scope.
//
// A spec whose operations carry no GVK tags at all falls back to matching the
// path segment right after /namespaces/{namespace}/ against the plural forms of
// the kind. The segment has to equal a plural form: a substring match marks
// Namespace and PersistentVolume as namespaced (every namespaced path contains
// "namespace", and "persistentvolumeclaims" contains "persistentvolume") and
// misses NetworkPolicy, whose path segment is "networkpolicies".
func getResourceScope(paths map[string]interface{}, group string, version string, kind string) bool {
	tagged := false
	for path, item := range paths {
		operations, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		for _, op := range operations {
			opGVK, ok := operationGVK(op)
			if !ok {
				continue
			}
			tagged = true
			if opGVK == (groupVersionKind{group: group, version: version, kind: kind}) &&
				strings.Contains(path, namespacedPathMarker) {
				return true
			}
		}
	}
	if tagged {
		return false
	}

	plurals := pluralForms(kind)
	for path := range paths {
		if segment := namespacedResourceSegment(path); segment != "" && plurals[segment] {
			return true
		}
	}
	return false
}

type groupVersionKind struct {
	group, version, kind string
}

// operationGVK returns the x-kubernetes-group-version-kind extension of an
// OpenAPI operation. It returns false when op is not an operation, the
// extension is not an object, or a field holds something other than a string.
// A missing field reads as "", so a core-group tag that omits "group" still
// matches the core group.
func operationGVK(op interface{}) (groupVersionKind, bool) {
	operation, ok := op.(map[string]interface{})
	if !ok {
		return groupVersionKind{}, false
	}
	ext, ok := operation["x-kubernetes-group-version-kind"].(map[string]interface{})
	if !ok {
		return groupVersionKind{}, false
	}
	var fields [3]string
	for i, key := range [3]string{"group", "version", "kind"} {
		v, present := ext[key]
		if !present {
			continue
		}
		if fields[i], ok = v.(string); !ok {
			return groupVersionKind{}, false
		}
	}
	return groupVersionKind{group: fields[0], version: fields[1], kind: fields[2]}, true
}

// namespacedResourceSegment returns the lower-cased path segment that follows
// /namespaces/{namespace}/, or "" when the path is not namespace-scoped.
func namespacedResourceSegment(path string) string {
	_, rest, found := strings.Cut(path, namespacedPathMarker)
	if !found {
		return ""
	}
	segment, _, _ := strings.Cut(rest, "/")
	return strings.ToLower(segment)
}

// pluralForms returns the lower-cased resource names a kind can appear as in
// an API path: the kind itself (Endpoints), kind+"s" (Pod, Gateway),
// kind+"es" (Ingress) and, for a kind ending in a consonant followed by "y",
// the "-ies" plural (NetworkPolicy).
func pluralForms(kind string) map[string]bool {
	k := strings.ToLower(kind)
	forms := map[string]bool{k: true, k + "s": true, k + "es": true}
	if stem, found := strings.CutSuffix(k, "y"); found && stem != "" && !strings.ContainsAny(stem[len(stem)-1:], "aeiou") {
		forms[stem+"ies"] = true
	}
	return forms
}

func getResolvedManifest(manifest string) (string, error) {
	// Normalize YAML input to JSON.
	var m map[string]interface{}
	err := yaml.Unmarshal([]byte(manifest), &m)
	if err != nil {
		return "", utils.ErrDecodeYaml(err)
	}
	byt, err := json.Marshal(utils.ConvertToJSONCompatible(m))
	if err != nil {
		return "", utils.ErrMarshal(err)
	}

	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(byt)
	if err != nil {
		return "", ErrGetSchema(err)
	}
	if doc.Components == nil || len(doc.Components.Schemas) == 0 {
		return "", ErrNoSchemasFound
	}
	stack := make(map[*openapi3.Schema]bool)
	for _, schemaRef := range doc.Components.Schemas {
		clearSchemaRefs(schemaRef, stack)
	}
	clearDocumentSchemaRefs(doc, stack)
	resolved, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(resolved), nil
}

// clearSchemaRefs recursively clears $ref strings on all nested SchemaRefs
// so that json.Marshal outputs fully inlined schemas. The stack set tracks
// Schema values (not SchemaRef pointers) on the current recursion path to
// detect circular references. kin-openapi resolves $refs by creating
// different SchemaRef objects that share the same underlying Schema pointer,
// so tracking by *Schema is necessary to catch all cycles.
func clearSchemaRefs(sr *openapi3.SchemaRef, stack map[*openapi3.Schema]bool) {
	if sr == nil {
		return
	}
	s := sr.Value
	if s == nil {
		// sr.Ref is set but was never resolved to a value. This happens for
		// $refs in locations kin-openapi's loader does not walk during
		// resolution (encoding.headers[].schema is one such spot). Clearing
		// .Ref here without a .Value to put in its place would leave a
		// SchemaRef{Ref: "", Value: nil}, an empty, invalid ref that panics
		// deep inside SchemaRef.MarshalJSON. Leaving the original $ref
		// string in place is honest: it names something real, it is just
		// something this function was not able to resolve.
		return
	}
	sr.Ref = ""
	if stack[s] {
		sr.Value = &openapi3.Schema{}
		return
	}
	stack[s] = true
	for _, child := range s.AllOf {
		clearSchemaRefs(child, stack)
	}
	for _, child := range s.AnyOf {
		clearSchemaRefs(child, stack)
	}
	for _, child := range s.OneOf {
		clearSchemaRefs(child, stack)
	}
	clearSchemaRefs(s.Not, stack)
	if s.Items != nil {
		clearSchemaRefs(s.Items, stack)
	}
	for _, prop := range s.Properties {
		clearSchemaRefs(prop, stack)
	}
	if s.AdditionalProperties.Schema != nil {
		clearSchemaRefs(s.AdditionalProperties.Schema, stack)
	}
	delete(stack, s)
}

// clearDocumentSchemaRefs extends clearSchemaRefs to the rest of the
// document: doc.Paths and the non-schema parts of doc.Components
// (parameters, request bodies, responses, headers). getResolvedManifest
// previously only cleared doc.Components.Schemas, which is sufficient for
// a document whose only $refs live there, but an arbitrary OpenAPI document
// (this is fed public, third-party specs from GitHub-hosted registrants,
// not just Meshery's own) can carry $refs inside path parameters, request
// bodies, responses and response headers too, and those would otherwise
// reach json.Marshal unresolved.
//
// Only inline (non-$ref) containers are walked. kin-openapi's *Ref types
// (ParameterRef, RequestBodyRef, ResponseRef, HeaderRef) all marshal to
// {"$ref": ...} and ignore .Value entirely whenever .Ref is non-empty, so
// clearing SchemaRefs nested inside a component reached via a non-empty
// .Ref would have no visible effect on the output, and mutating .Value
// there risks corrupting a Schema shared with every other reference to
// that same component.
func clearDocumentSchemaRefs(doc *openapi3.T, stack map[*openapi3.Schema]bool) {
	if doc.Components != nil {
		for _, pref := range doc.Components.Parameters {
			clearParameterSchemaRefs(pref, stack)
		}
		for _, rbref := range doc.Components.RequestBodies {
			clearRequestBodySchemaRefs(rbref, stack)
		}
		for _, rref := range doc.Components.Responses {
			clearResponseSchemaRefs(rref, stack)
		}
		for _, href := range doc.Components.Headers {
			clearHeaderSchemaRefs(href, stack)
		}
		for _, cbref := range doc.Components.Callbacks {
			clearCallbackSchemaRefs(cbref, stack)
		}
	}
	if doc.Paths != nil {
		for _, pathItem := range doc.Paths.Map() {
			clearPathItemSchemaRefs(pathItem, stack)
		}
	}
	// Webhooks (OpenAPI >=3.1) are keyed the same way as Paths: a map of
	// name to PathItem, describing requests the API sends out rather than
	// ones it serves. Same shape, same traversal.
	for _, pathItem := range doc.Webhooks {
		clearPathItemSchemaRefs(pathItem, stack)
	}
}

// clearPathItemSchemaRefs clears the path-level parameters and every
// operation (GET, POST, PUT, etc.) defined on this path item.
func clearPathItemSchemaRefs(pathItem *openapi3.PathItem, stack map[*openapi3.Schema]bool) {
	if pathItem == nil {
		return
	}
	for _, pref := range pathItem.Parameters {
		clearParameterSchemaRefs(pref, stack)
	}
	for _, op := range []*openapi3.Operation{
		pathItem.Connect, pathItem.Delete, pathItem.Get, pathItem.Head,
		pathItem.Options, pathItem.Patch, pathItem.Post, pathItem.Put, pathItem.Trace,
	} {
		clearOperationSchemaRefs(op, stack)
	}
}

// clearOperationSchemaRefs clears an operation's parameters, request body,
// responses, and callbacks.
func clearOperationSchemaRefs(op *openapi3.Operation, stack map[*openapi3.Schema]bool) {
	if op == nil {
		return
	}
	for _, pref := range op.Parameters {
		clearParameterSchemaRefs(pref, stack)
	}
	clearRequestBodySchemaRefs(op.RequestBody, stack)
	if op.Responses != nil {
		for _, rref := range op.Responses.Map() {
			clearResponseSchemaRefs(rref, stack)
		}
	}
	for _, cbref := range op.Callbacks {
		clearCallbackSchemaRefs(cbref, stack)
	}
}

// clearCallbackSchemaRefs walks a callback's path items the same way
// doc.Paths is walked: a Callback is a map of runtime expression to
// PathItem, so the actual operations and their request/response schemas
// live one level down.
func clearCallbackSchemaRefs(cbref *openapi3.CallbackRef, stack map[*openapi3.Schema]bool) {
	if cbref == nil || cbref.Ref != "" || cbref.Value == nil {
		return
	}
	for _, key := range cbref.Value.Keys() {
		clearPathItemSchemaRefs(cbref.Value.Value(key), stack)
	}
}

// clearParameterSchemaRefs clears an inline parameter's schema and, if it
// declares content instead of a bare schema, that content's media types.
// Skipped entirely if pref is itself a $ref, see the package-level note on
// clearDocumentSchemaRefs for why.
func clearParameterSchemaRefs(pref *openapi3.ParameterRef, stack map[*openapi3.Schema]bool) {
	if pref == nil || pref.Ref != "" || pref.Value == nil {
		return
	}
	clearSchemaRefs(pref.Value.Schema, stack)
	clearContentSchemaRefs(pref.Value.Content, stack)
}

// clearRequestBodySchemaRefs clears the schemas in an inline request body's
// content.
func clearRequestBodySchemaRefs(rbref *openapi3.RequestBodyRef, stack map[*openapi3.Schema]bool) {
	if rbref == nil || rbref.Ref != "" || rbref.Value == nil {
		return
	}
	clearContentSchemaRefs(rbref.Value.Content, stack)
}

// clearResponseSchemaRefs clears an inline response's content and its
// response headers.
func clearResponseSchemaRefs(rref *openapi3.ResponseRef, stack map[*openapi3.Schema]bool) {
	if rref == nil || rref.Ref != "" || rref.Value == nil {
		return
	}
	clearContentSchemaRefs(rref.Value.Content, stack)
	for _, href := range rref.Value.Headers {
		clearHeaderSchemaRefs(href, stack)
	}
}

// clearHeaderSchemaRefs clears an inline header's schema and content, the
// same shape as a parameter since Header embeds Parameter.
func clearHeaderSchemaRefs(href *openapi3.HeaderRef, stack map[*openapi3.Schema]bool) {
	if href == nil || href.Ref != "" || href.Value == nil {
		return
	}
	clearSchemaRefs(href.Value.Schema, stack)
	clearContentSchemaRefs(href.Value.Content, stack)
}

// clearContentSchemaRefs clears every media type's schema in content, plus
// any per-part headers declared under a multipart encoding entry.
func clearContentSchemaRefs(content openapi3.Content, stack map[*openapi3.Schema]bool) {
	for _, mediaType := range content {
		if mediaType == nil {
			continue
		}
		clearSchemaRefs(mediaType.Schema, stack)
		// Each multipart/form-data part can declare its own Content-Type and
		// headers via an Encoding entry; those headers are ordinary Header
		// objects and can carry their own schema $refs.
		for _, encoding := range mediaType.Encoding {
			if encoding == nil {
				continue
			}
			for _, href := range encoding.Headers {
				clearHeaderSchemaRefs(href, stack)
			}
		}
	}
}
