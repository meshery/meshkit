package kubernetes

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes/scheme"
)

//go:embed api_lifecycle_catalog.json
var embeddedAPILifecycleCatalog []byte

var (
	kubeMajorMinorPattern      = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)$`)
	kubeTargetVersionPattern   = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)(?:\.(0|[1-9]\d*))?$`)
	defaultAPILifecycleOnce    sync.Once
	defaultAPILifecycleCatalog *apiLifecycleCatalog
	defaultAPILifecycleErr     error
	apiLifecycleScheme         = func() *runtime.Scheme {
		builtins := runtime.NewScheme()
		metav1.AddToGroupVersion(builtins, schema.GroupVersion{Version: "v1"})
		utilruntime.Must(scheme.AddToScheme(builtins))
		return builtins
	}()
)

// APILifecycleStatus describes the lifecycle state of a Kubernetes API version
// for a given target Kubernetes release.
type APILifecycleStatus string

const (
	// APILifecycleCurrent indicates a catalogue entry has not reached its
	// deprecation or removal release, or an uncatalogued GVK is recognized by
	// the private built-in scheme. It does not verify that
	// the API already existed in the target release (for example,
	// networking.k8s.io/v1 Ingress, introduced in 1.19, reports current at
	// target 1.18).
	APILifecycleCurrent APILifecycleStatus = "current"
	// APILifecycleDeprecated indicates the API version is deprecated but still
	// served in the target release.
	APILifecycleDeprecated APILifecycleStatus = "deprecated"
	// APILifecycleRemoved indicates the API version is no longer served in the
	// target release.
	APILifecycleRemoved APILifecycleStatus = "removed"
	// APILifecycleUnchecked indicates the API version is not present in the
	// lifecycle catalogue or the compiled Kubernetes scheme (for example, CRDs
	// or custom API groups).
	APILifecycleUnchecked APILifecycleStatus = "unchecked"
)

// APIGVK identifies a Kubernetes API resource by full Group, Version, and Kind.
type APIGVK struct {
	Group   string `json:"group,omitempty"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
}

// APILifecycleFinding records the lifecycle assessment for one resource.
// Expanded list items share their containing document's DocumentIndex.
type APILifecycleFinding struct {
	DocumentIndex int                `json:"documentIndex"`
	APIVersion    string             `json:"apiVersion"`
	Group         string             `json:"group,omitempty"`
	Version       string             `json:"version"`
	Kind          string             `json:"kind"`
	Name          string             `json:"name,omitempty"`
	Namespace     string             `json:"namespace,omitempty"`
	Status        APILifecycleStatus `json:"status"`
	DeprecatedIn  string             `json:"deprecatedIn,omitempty"`
	RemovedIn     string             `json:"removedIn,omitempty"`
	Replacement   *APIGVK            `json:"replacement,omitempty"`
	Guidance      string             `json:"guidance,omitempty"`
	SourceRef     string             `json:"sourceRef,omitempty"`
}

// APILifecycleReport summarizes offline API lifecycle checks for a rendered
// manifest stream against a normalized target Kubernetes release.
type APILifecycleReport struct {
	TargetVersion  string                `json:"targetVersion"`
	CatalogVersion string                `json:"catalogVersion"`
	MinVersion     string                `json:"minVersion"`
	MaxVersion     string                `json:"maxVersion"`
	Findings       []APILifecycleFinding `json:"findings"`
}

type apiLifecycleCatalogFile struct {
	CatalogVersion string                    `json:"catalogVersion"`
	MinVersion     string                    `json:"minVersion"`
	MaxVersion     string                    `json:"maxVersion"`
	SourceURL      string                    `json:"sourceUrl"`
	Entries        []apiLifecycleCatalogItem `json:"entries"`
}

type apiLifecycleCatalogItem struct {
	Group        string  `json:"group,omitempty"`
	Version      string  `json:"version"`
	Kind         string  `json:"kind"`
	DeprecatedIn string  `json:"deprecatedIn,omitempty"`
	RemovedIn    string  `json:"removedIn,omitempty"`
	Replacement  *APIGVK `json:"replacement,omitempty"`
	Guidance     string  `json:"guidance,omitempty"`
	SourceRef    string  `json:"sourceRef"`
}

type indexedCatalogEntry struct {
	item            apiLifecycleCatalogItem
	hasDeprecated   bool
	deprecatedMinor int
	hasRemoved      bool
	removedMinor    int
}

type apiLifecycleCatalog struct {
	catalogVersion string
	minVersion     string
	maxVersion     string
	minMinor       int
	maxMinor       int
	entries        []apiLifecycleCatalogItem
	index          map[schema.GroupVersionKind]indexedCatalogEntry
}

func loadDefaultAPILifecycleCatalog() (*apiLifecycleCatalog, error) {
	defaultAPILifecycleOnce.Do(func() {
		defaultAPILifecycleCatalog, defaultAPILifecycleErr = parseAPILifecycleCatalog(embeddedAPILifecycleCatalog)
	})
	return defaultAPILifecycleCatalog, defaultAPILifecycleErr
}

func parseAPILifecycleCatalog(raw []byte) (*apiLifecycleCatalog, error) {
	var file apiLifecycleCatalogFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("decode catalogue JSON: %w", err)
	}
	if strings.TrimSpace(file.CatalogVersion) == "" {
		return nil, fmt.Errorf("catalogVersion must not be empty")
	}
	minMinor, err := parseCatalogMinor(file.MinVersion)
	if err != nil {
		return nil, fmt.Errorf("invalid minVersion %q: %w", file.MinVersion, err)
	}
	maxMinor, err := parseCatalogMinor(file.MaxVersion)
	if err != nil {
		return nil, fmt.Errorf("invalid maxVersion %q: %w", file.MaxVersion, err)
	}
	if minMinor > maxMinor {
		return nil, fmt.Errorf("minVersion %q exceeds maxVersion %q", file.MinVersion, file.MaxVersion)
	}

	index := make(map[schema.GroupVersionKind]indexedCatalogEntry, len(file.Entries))
	for i, item := range file.Entries {
		entry, err := validateCatalogEntry(item)
		if err != nil {
			return nil, fmt.Errorf("entry %d (%s/%s %s): %w", i, item.Group, item.Version, item.Kind, err)
		}
		gvk := schema.GroupVersionKind{Group: item.Group, Version: item.Version, Kind: item.Kind}
		if _, exists := index[gvk]; exists {
			return nil, fmt.Errorf("duplicate catalogue entry for GVK %s", gvk.String())
		}
		index[gvk] = entry
	}

	return &apiLifecycleCatalog{
		catalogVersion: file.CatalogVersion,
		minVersion:     file.MinVersion,
		maxVersion:     file.MaxVersion,
		minMinor:       minMinor,
		maxMinor:       maxMinor,
		entries:        file.Entries,
		index:          index,
	}, nil
}

func validateCatalogEntry(item apiLifecycleCatalogItem) (indexedCatalogEntry, error) {
	if strings.TrimSpace(item.Version) == "" || strings.TrimSpace(item.Kind) == "" {
		return indexedCatalogEntry{}, fmt.Errorf("version and kind must not be empty")
	}
	if strings.TrimSpace(item.SourceRef) == "" {
		return indexedCatalogEntry{}, fmt.Errorf("sourceRef must not be empty")
	}
	if item.Replacement != nil {
		if strings.TrimSpace(item.Replacement.Version) == "" || strings.TrimSpace(item.Replacement.Kind) == "" {
			return indexedCatalogEntry{}, fmt.Errorf("replacement version and kind must not be empty")
		}
	}

	entry := indexedCatalogEntry{item: item}
	if item.DeprecatedIn != "" {
		minor, err := parseCatalogMinor(item.DeprecatedIn)
		if err != nil {
			return indexedCatalogEntry{}, fmt.Errorf("invalid deprecatedIn %q: %w", item.DeprecatedIn, err)
		}
		entry.hasDeprecated = true
		entry.deprecatedMinor = minor
	}
	if item.RemovedIn != "" {
		minor, err := parseCatalogMinor(item.RemovedIn)
		if err != nil {
			return indexedCatalogEntry{}, fmt.Errorf("invalid removedIn %q: %w", item.RemovedIn, err)
		}
		entry.hasRemoved = true
		entry.removedMinor = minor
	}
	if !entry.hasDeprecated && !entry.hasRemoved {
		return indexedCatalogEntry{}, fmt.Errorf("at least one of deprecatedIn or removedIn must be set")
	}
	if entry.hasDeprecated && entry.hasRemoved && entry.deprecatedMinor > entry.removedMinor {
		return indexedCatalogEntry{}, fmt.Errorf("deprecatedIn %q is later than removedIn %q", item.DeprecatedIn, item.RemovedIn)
	}
	return entry, nil
}

func parseCatalogMinor(v string) (int, error) {
	matches := kubeMajorMinorPattern.FindStringSubmatch(v)
	if matches == nil {
		return 0, fmt.Errorf("expected Kubernetes release in major.minor format")
	}
	major, err := strconv.Atoi(matches[1])
	if err != nil || major != 1 {
		return 0, fmt.Errorf("major version must be 1")
	}
	minor, err := strconv.Atoi(matches[2])
	if err != nil {
		return 0, fmt.Errorf("invalid minor version")
	}
	return minor, nil
}

func parseTargetKubeVersion(raw string, catalog *apiLifecycleCatalog) (int, string, error) {
	trimmed := strings.TrimSpace(raw)
	matches := kubeTargetVersionPattern.FindStringSubmatch(trimmed)
	if matches == nil {
		return 0, "", ErrInvalidTargetKubeVersion(raw, catalog.minVersion, catalog.maxVersion)
	}
	major, err := strconv.Atoi(matches[1])
	if err != nil || major != 1 {
		return 0, "", ErrInvalidTargetKubeVersion(raw, catalog.minVersion, catalog.maxVersion)
	}
	minor, err := strconv.Atoi(matches[2])
	if err != nil || minor < catalog.minMinor || minor > catalog.maxMinor {
		return 0, "", ErrInvalidTargetKubeVersion(raw, catalog.minVersion, catalog.maxVersion)
	}
	return minor, fmt.Sprintf("%d.%d", major, minor), nil
}

// CheckDeprecatedAPIs inspects rendered YAML or JSON Kubernetes manifests for
// deprecated or removed API versions relative to targetVersion without
// connecting to a cluster, making network requests, or modifying contents.
//
// targetVersion accepts major.minor or major.minor.patch strings with an
// optional leading "v" (for example, "1.22", "v1.22", or "1.22.3") within the
// embedded catalogue's supported range. Prerelease and build suffixes are
// rejected.
//
// Classification matches strictly by full GroupVersionKind (never Kind alone):
// catalogue entries take precedence, followed by built-in APIs recognized by
// a private scheme of client-go built-in types (reflecting k8s.io/api v0.35.12).
// Unrecognized APIs (including CRDs and custom groups) are reported as
// APILifecycleUnchecked.
func CheckDeprecatedAPIs(contents []byte, targetVersion string) (*APILifecycleReport, error) {
	catalog, err := loadDefaultAPILifecycleCatalog()
	if err != nil {
		return nil, ErrAPILifecycleCatalog(err)
	}

	targetMinor, normalizedTarget, err := parseTargetKubeVersion(targetVersion, catalog)
	if err != nil {
		return nil, err
	}

	report := &APILifecycleReport{
		TargetVersion:  normalizedTarget,
		CatalogVersion: catalog.catalogVersion,
		MinVersion:     catalog.minVersion,
		MaxVersion:     catalog.maxVersion,
		Findings:       make([]APILifecycleFinding, 0),
	}

	documentIndex := 0
	for _, manifest := range splitManifests(contents) {
		if isEmptyDocument(manifest) {
			continue
		}
		documentIndex++

		// The Kubernetes serializer reads only the first YAML document. Check
		// that the entire segment is consumed, including content after "...".
		if err := validateLifecycleDocument(manifest); err != nil {
			return nil, ErrDecodeManifestLifecycle(documentIndex, err)
		}

		_, obj, err := GetObjectFromManifest(manifest)
		if err != nil {
			return nil, ErrDecodeManifestLifecycle(documentIndex, err)
		}

		findings, err := collectObjectFindings(obj, documentIndex, targetMinor, catalog)
		if err != nil {
			return nil, ErrDecodeManifestLifecycle(documentIndex, err)
		}
		report.Findings = append(report.Findings, findings...)
	}

	return report, nil
}

func validateLifecycleDocument(manifest string) error {
	decoder := yaml.NewDecoder(strings.NewReader(manifest))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return err
	}
	if err := decoder.Decode(&document); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected additional YAML document")
	}
	return nil
}

func collectObjectFindings(obj *unstructured.Unstructured, documentIndex, targetMinor int, catalog *apiLifecycleCatalog) ([]APILifecycleFinding, error) {
	apiVersion := obj.GetAPIVersion()
	if strings.HasPrefix(apiVersion, "/") || strings.ContainsFunc(apiVersion, unicode.IsSpace) || strings.ContainsFunc(obj.GetKind(), unicode.IsSpace) {
		return nil, fmt.Errorf("invalid apiVersion or kind")
	}
	gvk := obj.GetObjectKind().GroupVersionKind()
	if gvk.Version == "" || gvk.Kind == "" {
		return nil, fmt.Errorf("missing required apiVersion or kind")
	}

	if isKubernetesList(gvk) {
		if obj.Object["items"] == nil {
			return nil, nil
		}
		rawItems, ok := obj.Object["items"].([]interface{})
		if !ok {
			return nil, fmt.Errorf("list items must be an array or null")
		}
		findings := make([]APILifecycleFinding, 0, len(rawItems))
		for i, rawItem := range rawItems {
			itemMap, ok := rawItem.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("list item %d is not a Kubernetes object", i+1)
			}
			item := &unstructured.Unstructured{Object: itemMap}
			itemAPIVersion, hasAPIVersion := itemMap["apiVersion"]
			kind, hasKind := itemMap["kind"]
			if _, ok := itemAPIVersion.(string); hasAPIVersion && !ok {
				return nil, fmt.Errorf("list item %d: apiVersion must be a string", i+1)
			}
			if _, ok := kind.(string); hasKind && !ok {
				return nil, fmt.Errorf("list item %d: kind must be a string", i+1)
			}
			if gvk.Kind != "List" && !hasAPIVersion && !hasKind {
				item.SetAPIVersion(apiVersion)
				item.SetKind(strings.TrimSuffix(gvk.Kind, "List"))
			}
			itemFindings, err := collectObjectFindings(item, documentIndex, targetMinor, catalog)
			if err != nil {
				return nil, fmt.Errorf("list item %d: %w", i+1, err)
			}
			findings = append(findings, itemFindings...)
		}
		return findings, nil
	}

	entry, inCatalog := catalog.index[gvk]
	status := classifyGVK(gvk, targetMinor, entry, inCatalog)

	finding := APILifecycleFinding{
		DocumentIndex: documentIndex,
		APIVersion:    apiVersion,
		Group:         gvk.Group,
		Version:       gvk.Version,
		Kind:          gvk.Kind,
		Name:          obj.GetName(),
		Namespace:     obj.GetNamespace(),
		Status:        status,
	}
	if inCatalog && (status == APILifecycleDeprecated || status == APILifecycleRemoved) {
		finding.DeprecatedIn = entry.item.DeprecatedIn
		finding.RemovedIn = entry.item.RemovedIn
		finding.Guidance = entry.item.Guidance
		finding.SourceRef = entry.item.SourceRef
		if entry.item.Replacement != nil {
			repl := *entry.item.Replacement
			finding.Replacement = &repl
		}
	}
	return []APILifecycleFinding{finding}, nil
}

func isKubernetesList(gvk schema.GroupVersionKind) bool {
	if gvk.Group == "" && gvk.Version == "v1" && gvk.Kind == "List" {
		return true
	}
	if !strings.HasSuffix(gvk.Kind, "List") {
		return false
	}
	registered, err := apiLifecycleScheme.New(gvk)
	return err == nil && meta.IsListType(registered)
}

func classifyGVK(gvk schema.GroupVersionKind, targetMinor int, entry indexedCatalogEntry, inCatalog bool) APILifecycleStatus {
	if inCatalog {
		if entry.hasRemoved && targetMinor >= entry.removedMinor {
			return APILifecycleRemoved
		}
		if entry.hasDeprecated && targetMinor >= entry.deprecatedMinor {
			return APILifecycleDeprecated
		}
		return APILifecycleCurrent
	}
	if apiLifecycleScheme.Recognizes(gvk) {
		return APILifecycleCurrent
	}
	return APILifecycleUnchecked
}
