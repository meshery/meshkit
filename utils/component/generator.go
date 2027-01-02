package component

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"cuelang.org/go/cue"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/manifests"
	"github.com/meshery/schemas/models/v1beta3"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/version"
)

const ComponentMetaNameKey = "name"

// all paths should be a valid CUE expression
type CuePathConfig struct {
	NamePath       string
	GroupPath      string
	VersionPath    string
	SpecPath       string
	ScopePath      string
	PropertiesPath string
	// identifiers are the values that uniquely identify a CRD (in most of the cases, it is the 'Name' field)
	IdentifierPath string
}

var DefaultPathConfig = CuePathConfig{
	NamePath:       "spec.names.kind",
	IdentifierPath: "spec.names.kind",
	VersionPath:    "spec.versions[0].name",
	GroupPath:      "spec.group",
	ScopePath:      "spec.scope",
	SpecPath:       "spec.versions[0].schema.openAPIV3Schema",
	PropertiesPath: "properties",
}

var DefaultPathConfig2 = CuePathConfig{
	NamePath:       "spec.names.kind",
	IdentifierPath: "spec.names.kind",
	VersionPath:    "spec.versions[0].name",
	GroupPath:      "spec.group",
	ScopePath:      "spec.scope",
	SpecPath:       "spec.validation.openAPIV3Schema",
}

var OpenAPISpecPathConfig = CuePathConfig{
	NamePath:       `x-kubernetes-group-version-kind"[0].kind`,
	IdentifierPath: "spec.names.kind",
	VersionPath:    `"x-kubernetes-group-version-kind"[0].version`,
	GroupPath:      `"x-kubernetes-group-version-kind"[0].group`,
	ScopePath:      "spec.scope",
	SpecPath:       "spec.versions[0].schema.openAPIV3Schema",
	PropertiesPath: "properties",
}

var Configs = []CuePathConfig{DefaultPathConfig, DefaultPathConfig2}

// ExtractGroupFromAPIVersion returns the API group, or empty for core APIs.
func ExtractGroupFromAPIVersion(apiVersion string) string {
	group, _, found := strings.Cut(apiVersion, "/")
	if !found {
		return ""
	}
	return group
}

// GroupToModel returns the model name/display name for a CRD group, falling back to fallbackName when group is empty.
func GroupToModel(group, fallbackName string) (modelName, displayName string) {
	group = strings.TrimSpace(group)
	if group != "" {
		parts := strings.Split(group, ".")
		if len(parts) > 1 {
			parts = parts[:len(parts)-1]
		}
		labels := make([]string, 0, len(parts))
		for _, part := range parts {
			if part == "" {
				continue
			}
			labels = append(labels, strings.ToUpper(part[:1])+strings.ToLower(part[1:]))
		}
		return group, strings.Join(labels, " ")
	}
	display := manifests.FormatToReadableString(fallbackName)
	if display != "" {
		display = strings.ToUpper(display[:1]) + display[1:]
	}
	return fallbackName, display
}

// firstVersionPath is the entry of spec.versions the default paths point at.
const firstVersionPath = "spec.versions[0]"

// forVersion returns the config with its version and schema paths pointing at
// the entry of spec.versions with the given index instead of the first one.
func (c CuePathConfig) forVersion(index int) CuePathConfig {
	entry := fmt.Sprintf("spec.versions[%d]", index)
	c.VersionPath = strings.Replace(c.VersionPath, firstVersionPath, entry, 1)
	c.SpecPath = strings.Replace(c.SpecPath, firstVersionPath, entry, 1)
	return c
}

// dateVersionRegex matches date-based CRD version names such as those used by
// Azure Service Operator: v1api20210401, v1api20200801preview,
// v1api20210401storage, v20250601, v20250601preview, and v20250601storage.
var dateVersionRegex = regexp.MustCompile(`^v(?:(\d+)api)?(\d{8})(preview|storage)?$`)

// kubeVersionPattern matches standard Kubernetes version names (v1, v1beta2,
// v1alpha1) so they compare transitively against date-based versions.
var kubeVersionPattern = regexp.MustCompile(`^v(\d+)(?:(alpha|beta)\d+)?$`)

type parsedDateVersion struct {
	hasAPIPrefix bool
	major        int
	date         string
	preview      bool
	storage      bool
}

func parseDateVersion(name string) (parsedDateVersion, bool) {
	matches := dateVersionRegex.FindStringSubmatch(name)
	if len(matches) != 4 {
		return parsedDateVersion{}, false
	}
	if _, err := time.Parse("20060102", matches[2]); err != nil {
		return parsedDateVersion{}, false
	}
	parsed := parsedDateVersion{
		date:    matches[2],
		preview: matches[3] == "preview",
		storage: matches[3] == "storage",
	}
	if matches[1] != "" {
		major, err := strconv.Atoi(matches[1])
		if err != nil {
			return parsedDateVersion{}, false
		}
		parsed.hasAPIPrefix = true
		parsed.major = major
	}
	return parsed, true
}

func kubeVersionStability(name string) (int, bool) {
	matches := kubeVersionPattern.FindStringSubmatch(name)
	if len(matches) != 3 {
		return 0, false
	}
	switch matches[2] {
	case "alpha":
		return 0, true
	case "beta":
		return 1, true
	default:
		return 2, true
	}
}

// compareCRDVersions orders CRD version names with a strict weak order so the
// chosen version does not depend on the order of spec.versions.
//
// Internal storage-suffixed date versions (such as v1api20240901storage) always
// rank lowest. Standard Kubernetes versions keep their
// CompareKubeAwareVersionStrings ranking. Date-based versions (such as Azure
// Service Operator's v1api20230101, v1api20200801preview, and v20250601) prefer
// stable over preview, then the newest calendar date (outranking the API major
// prefix because the date identifies the Azure API release), then unprefixed
// over api-prefixed names, then the higher API major version.
func compareCRDVersions(a, b string) int {
	if a == b {
		return 0
	}
	da, aDate := parseDateVersion(a)
	db, bDate := parseDateVersion(b)
	if da.storage != db.storage {
		if da.storage {
			return -1
		}
		return 1
	}
	if !aDate && !bDate {
		return version.CompareKubeAwareVersionStrings(a, b)
	}

	aStab, aKnown := 0, aDate
	if aDate {
		if da.preview {
			aStab = 1
		} else {
			aStab = 2
		}
	} else {
		aStab, aKnown = kubeVersionStability(a)
	}

	bStab, bKnown := 0, bDate
	if bDate {
		if db.preview {
			bStab = 1
		} else {
			bStab = 2
		}
	} else {
		bStab, bKnown = kubeVersionStability(b)
	}

	if aKnown != bKnown {
		if aKnown {
			return 1
		}
		return -1
	}
	if !aKnown {
		return version.CompareKubeAwareVersionStrings(a, b)
	}
	if aStab != bStab {
		return aStab - bStab
	}
	// Within the same stability tier, non-date Kubernetes versions rank ahead
	// of date-based versions to preserve a transitive total order.
	if aDate != bDate {
		if aDate {
			return -1
		}
		return 1
	}
	if da.date != db.date {
		// Compare date before API major because the calendar date identifies
		// the Azure API release (e.g. v1api20240901 is newer than v2api20230101).
		return strings.Compare(da.date, db.date)
	}
	if da.hasAPIPrefix != db.hasAPIPrefix {
		if da.hasAPIPrefix {
			return -1
		}
		return 1
	}
	if da.major != db.major {
		return da.major - db.major
	}
	return version.CompareKubeAwareVersionStrings(a, b)
}

// preferredVersionIndex returns the index of the entry of spec.versions to
// generate a component from: the served, non-storage version with the highest
// priority, whatever the order of the list. For standard Kubernetes versions
// this matches kubectl and API server discovery (v2, v1, v1beta2, v1beta1,
// v1alpha1). For date-based versions such as Azure Service Operator's, it
// prefers the newest stable version over preview versions and skips internal
// storage versions whenever another served version exists.
//
// An entry that does not say whether it is served counts as served, and the
// first served version (or index 0 when none is served) is used as fallback.
// As in Kubernetes, neither "deprecated" nor "storage: true" changes the choice.
func preferredVersionIndex(crd cue.Value) int {
	versions, err := crd.LookupPath(cue.ParsePath("spec.versions")).List()
	if err != nil {
		return 0
	}
	preferred, preferredName := -1, ""
	firstServed := -1
	for index := 0; versions.Next(); index++ {
		served, err := versions.Value().LookupPath(cue.ParsePath("served")).Bool()
		if err == nil && !served {
			continue
		}
		if firstServed == -1 {
			firstServed = index
		}
		// An entry without a name is never picked over one with a name. If no
		// served entry has a name, Generate returns an error for it.
		name, _ := versions.Value().LookupPath(cue.ParsePath("name")).String()
		if name != "" && (preferred == -1 || compareCRDVersions(name, preferredName) > 0) {
			preferred, preferredName = index, name
		}
	}
	if preferred != -1 {
		return preferred
	}
	return max(firstServed, 0)
}

func IncludeComponentBasedOnGroup(resource string, groupFilter string) (bool, error) {
	if groupFilter == "" {
		return true, nil
	}

	crdCue, err := utils.YamlToCue(resource)

	if err != nil {
		return false, err
	}

	group, err := extractCueValueFromPath(crdCue, DefaultPathConfig.GroupPath)

	if err != nil {
		logrus.Infof("Failed to extract group from crd %v", err)
	}

	return group == groupFilter, nil

}

func Generate(resource string) (component.ComponentDefinition, error) {
	cmp := component.ComponentDefinition{}
	cmp.SchemaVersion = v1beta3.ComponentSchemaVersion

	cmp.Metadata = component.ComponentDefinition_Metadata{}
	crdCue, err := utils.YamlToCue(resource)
	if err != nil {
		return cmp, err
	}

	versionIndex := preferredVersionIndex(crdCue)

	var schema string
	for _, cfg := range Configs {
		schema, err = getSchema(crdCue, cfg.forVersion(versionIndex))
		if err == nil {
			break
		}
	}
	cmp.Component.Schema = schema
	name, err := extractCueValueFromPath(crdCue, DefaultPathConfig.NamePath)
	if err != nil {
		return cmp, err
	}
	version, err := extractCueValueFromPath(crdCue, DefaultPathConfig.forVersion(versionIndex).VersionPath)
	if err != nil {
		return cmp, err
	}
	group, err := extractCueValueFromPath(crdCue, DefaultPathConfig.GroupPath)

	if err != nil {
		return cmp, err
	}
	// return component, err Ignore error if scope isn't found
	if cmp.Metadata.AdditionalProperties == nil {
		cmp.Metadata.AdditionalProperties = make(map[string]interface{})
	}
	scope, _ := extractCueValueFromPath(crdCue, DefaultPathConfig.ScopePath)
	switch scope {
	case "Cluster":
		cmp.Metadata.IsNamespaced = false
	case "Namespaced":
		cmp.Metadata.IsNamespaced = true
	}
	cmp.Component.Kind = name
	if group != "" {
		cmp.Component.Version = fmt.Sprintf("%s/%s", group, version)
	} else {
		cmp.Component.Version = version
	}

	cmp.Format = component.JSON
	cmp.DisplayName = manifests.FormatToReadableString(name)
	return cmp, nil
}

/*
Find and modify specific schema properties.
1. Identify interesting properties by walking entire schema.
2. Store path to interesting properties. Finish walk.
3. Iterate all paths and rewrite free-form nodes (no declared properties, typed map values or list items).
5. If error occurs, return nil and skip modifications.
*/
func UpdateProperties(fieldVal cue.Value, cuePath cue.Path, group string) (map[string]interface{}, error) {
	rootPath := fieldVal.Path().Selectors()

	compProperties := fieldVal.LookupPath(cuePath)
	crd, err := fieldVal.MarshalJSON()
	if err != nil {
		return nil, ErrUpdateSchema(err, group)
	}

	modified := make(map[string]interface{})
	pathSelectors := [][]cue.Selector{}

	err = json.Unmarshal(crd, &modified)
	if err != nil {
		return nil, ErrUpdateSchema(err, group)
	}

	compProperties.Walk(func(c cue.Value) bool {
		return true
	}, func(c cue.Value) {
		val := c.LookupPath(cue.ParsePath(`"x-kubernetes-preserve-unknown-fields"`))
		// Only a schema node carries the keyword, as a boolean. A properties map
		// can also contain a property *named* x-kubernetes-preserve-unknown-fields
		// (for example the CRD JSONSchemaProps schema); its value is a schema
		// object, and rewriting that map would destroy its sibling properties.
		if preserve, err := val.Bool(); err == nil && preserve {
			child := val.Path().Selectors()
			childM := child[len(rootPath):(len(child) - 1)]
			pathSelectors = append(pathSelectors, childM)
		}
	})

	// "pathSelectors" contains all the paths from root to the property which needs to be modified.
	for _, selectors := range pathSelectors {
		var m interface{}
		m = modified
		index := 0

		for index < len(selectors) {
			selector := selectors[index]
			selectorType := selector.Type()
			s := selector.String()
			if selectorType == cue.IndexLabel {
				t, ok := m.([]interface{})
				if !ok {
					return nil, ErrUpdateSchema(errors.New("error converting to []interface{}"), group)
				}
				token := selector.Index()
				m, ok = t[token].(map[string]interface{})
				if !ok {
					return nil, ErrUpdateSchema(errors.New("error converting to map[string]interface{}"), group)
				}
			} else {
				if selectorType == cue.StringLabel {
					s = selector.Unquoted()
				}
				t, ok := m.(map[string]interface{})
				if !ok {
					return nil, ErrUpdateSchema(errors.New("error converting to map[string]interface{}"), group)
				}
				m = t[s]
			}
			index++
		}

		t, ok := m.(map[string]interface{})
		if !ok {
			return nil, ErrUpdateSchema(errors.New("error converting to map[string]interface{}"), group)
		}
		// A node that preserves unknown fields but also describes its content
		// keeps its type, so that description, and the CEL rules
		// (x-kubernetes-validations) under it, survive generation. The content is
		// described by declared properties, by a schema for the values of a map
		// (additionalProperties) or by a schema for the items of a list. Only a
		// free-form node, with none of these, becomes a textarea;
		// additionalProperties that is true or empty, or items that is empty,
		// describes nothing.
		// Nodes inside a kept node have their own path and are handled separately.
		if props, ok := t["properties"].(map[string]interface{}); ok && len(props) > 0 {
			continue
		}
		if values, ok := t["additionalProperties"].(map[string]interface{}); ok && len(values) > 0 {
			continue
		}
		if items, ok := t["items"].(map[string]interface{}); ok && len(items) > 0 {
			continue
		}
		delete(t, "x-kubernetes-preserve-unknown-fields")
		if m == nil {
			m = make(map[string]interface{})
		}
		t["type"] = "string"
		t["format"] = "textarea"
	}
	return modified, nil
}
