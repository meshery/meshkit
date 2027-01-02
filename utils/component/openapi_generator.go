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

		modelName, modelDisplayName := GroupToModel(group, pkg.GetName())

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
				Name:        modelName,
				DisplayName: modelDisplayName,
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
	sr.Ref = ""
	s := sr.Value
	if s == nil {
		return
	}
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
