package registry

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_rel "github.com/meshery/schemas/models/v1alpha3/relationship"
	modelv1beta1 "github.com/meshery/schemas/models/v1beta1/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// registeredKinds holds, per model, the component kinds the generated models
// register for the selector kinds reported in meshery/meshery#25107.
var registeredKinds = map[string][]string{
	"aws-apigatewayv2-controller": {"API", "APIMapping", "Stage"},
	"aws-ec2-controller":          {"TransitGateway", "TransitGatewayVPCAttachment"},
	"aws-ecs-controller":          {"Cluster", "TaskDefinition"},
	"azure-compute":               {"VirtualMachineScaleSet"},
	"azure-service-bus":           {"Namespace", "NamespacesTopic", "NamespacesTopicsSubscription"},
	"azure-storage": {
		"StorageAccount", "StorageAccountsBlobService", "StorageAccountsFileService",
		"StorageAccountsQueueService", "StorageAccountsTableService",
	},
}

func mapLookup(kinds map[string][]string) componentKindLookup {
	return func(modelName string) (map[string]struct{}, bool) {
		list, ok := kinds[modelName]
		if !ok {
			return nil, false
		}
		set := map[string]struct{}{}
		for _, k := range list {
			set[k] = struct{}{}
		}
		return set, true
	}
}

func item(modelName, kind string) _rel.SelectorItem {
	k := kind
	return _rel.SelectorItem{Kind: &k, Model: &modelv1beta1.ModelReference{Name: modelName}}
}

func TestResolveSelectorKind(t *testing.T) {
	registered := map[string]struct{}{"API": {}, "APIMapping": {}}

	resolved, candidates := resolveSelectorKind("API", registered)
	assert.Equal(t, "API", resolved, "an exact match is kept")
	assert.Nil(t, candidates)

	resolved, _ = resolveSelectorKind("ApiMapping", registered)
	assert.Equal(t, "APIMapping", resolved, "a single case-insensitive match is used")

	resolved, candidates = resolveSelectorKind("Taskdefination", registered)
	assert.Empty(t, resolved, "a kind that matches nothing is not resolved")
	assert.Empty(t, candidates)

	// Two registered kinds that differ only by case: never guess between them.
	ambiguous := map[string]struct{}{"Api": {}, "API": {}}
	resolved, candidates = resolveSelectorKind("api", ambiguous)
	assert.Empty(t, resolved)
	assert.Equal(t, []string{"API", "Api"}, candidates)

	// An exact match still wins when another kind differs only by case.
	resolved, _ = resolveSelectorKind("Api", ambiguous)
	assert.Equal(t, "Api", resolved)
}

// The 16 sheet rows reported in meshery/meshery#25107, as selector items.
// The casing typos are corrected; the misspellings are reported, not guessed.
func TestCanonicalizeSelectorKindsIssue25107Rows(t *testing.T) {
	rows := []struct {
		model, kind, want string
		resolves          bool
	}{
		// aws-apigatewayv2-controller, rows 4, 5, 6, 8, 9
		{"aws-apigatewayv2-controller", "Api", "API", true},
		{"aws-apigatewayv2-controller", "Api", "API", true},
		{"aws-apigatewayv2-controller", "ApiMapping", "APIMapping", true},
		{"aws-apigatewayv2-controller", "Api", "API", true},
		{"aws-apigatewayv2-controller", "ApiMapping", "APIMapping", true},
		// aws-ec2-controller, row 68
		{"aws-ec2-controller", "TransitGatewayVpcAttachment", "TransitGatewayVPCAttachment", true},
		// aws-ecs-controller, row 73: a misspelling, not a casing difference
		{"aws-ecs-controller", "Taskdefination", "Taskdefination", false},
		// azure-insights, rows 295, 296
		{"azure-compute", "virtualMachineScaleSet", "VirtualMachineScaleSet", true},
		{"azure-compute", "virtualMachineScaleSet", "VirtualMachineScaleSet", true},
		// azure-service-bus, rows 372, 373, 374: missing letters
		{"azure-service-bus", "NamespaceTopic", "NamespaceTopic", false},
		{"azure-service-bus", "NamespaceTopic", "NamespaceTopic", false},
		{"azure-service-bus", "NamespaceTopicsSubscription", "NamespaceTopicsSubscription", false},
		// azure-storage, rows 404, 406, 409, 411: missing letters
		{"azure-storage", "StorageAccountBlobService", "StorageAccountBlobService", false},
		{"azure-storage", "StorageAccountFileService", "StorageAccountFileService", false},
		{"azure-storage", "StorageAccountQueueService", "StorageAccountQueueService", false},
		{"azure-storage", "StorageAccountTableService", "StorageAccountTableService", false},
	}
	require.Len(t, rows, 16)

	var from []_rel.SelectorItem
	wantCorrections, wantUnresolved := 0, 0
	for _, r := range rows {
		from = append(from, item(r.model, r.kind))
		if r.resolves {
			wantCorrections++
		} else {
			wantUnresolved++
		}
	}
	selectors := _rel.SelectorSet{{Allow: _rel.Selector{From: from}}}

	corrections, unresolved := CanonicalizeSelectorKinds(&selectors, mapLookup(registeredKinds))

	assert.Len(t, corrections, wantCorrections)
	assert.Len(t, unresolved, wantUnresolved)
	for i, r := range rows {
		assert.Equal(t, r.want, *selectors[0].Allow.From[i].Kind, "row %d (%s/%s)", i, r.model, r.kind)
	}
	assert.Contains(t, unresolved, UnresolvedSelectorKind{Model: "aws-ecs-controller", Kind: "Taskdefination"})
	assert.Contains(t, corrections, SelectorKindCorrection{Model: "aws-ec2-controller", From: "TransitGatewayVpcAttachment", To: "TransitGatewayVPCAttachment"})
}

func TestCanonicalizeSelectorKindsChecksEverySelectorAndSkipsUncheckable(t *testing.T) {
	star := "*"
	selectors := _rel.SelectorSet{{
		Allow: _rel.Selector{
			From: []_rel.SelectorItem{
				item("aws-ecs-controller", "taskdefinition"),
				{Kind: &star, Model: &modelv1beta1.ModelReference{Name: "aws-ecs-controller"}},
				{Kind: nil, Model: &modelv1beta1.ModelReference{Name: "aws-ecs-controller"}},
				{Kind: strPtr("cluster")},
			},
			To: []_rel.SelectorItem{
				item("*", "cluster"),
				item("unknown-model", "cluster"),
				item("aws-ecs-controller", "cluster"),
			},
		},
		Deny: &_rel.Selector{
			From: []_rel.SelectorItem{item("aws-ec2-controller", "transitgateway")},
			To:   []_rel.SelectorItem{item("aws-ec2-controller", "Nope")},
		},
	}}

	corrections, unresolved := CanonicalizeSelectorKinds(&selectors, mapLookup(registeredKinds))

	set := selectors[0]
	assert.Equal(t, "TaskDefinition", *set.Allow.From[0].Kind)
	assert.Equal(t, "*", *set.Allow.From[1].Kind, "the wildcard kind is left alone")
	assert.Nil(t, set.Allow.From[2].Kind)
	assert.Equal(t, "cluster", *set.Allow.From[3].Kind, "an item without a model is left alone")
	assert.Equal(t, "cluster", *set.Allow.To[0].Kind, "the wildcard model is left alone")
	assert.Equal(t, "cluster", *set.Allow.To[1].Kind, "an unknown model is left alone")
	assert.Equal(t, "Cluster", *set.Allow.To[2].Kind)
	assert.Equal(t, "TransitGateway", *set.Deny.From[0].Kind, "deny selectors are checked too")
	assert.Equal(t, "Nope", *set.Deny.To[0].Kind)

	assert.Len(t, corrections, 3)
	assert.Equal(t, []UnresolvedSelectorKind{{Model: "aws-ec2-controller", Kind: "Nope"}}, unresolved)

	none, nothing := CanonicalizeSelectorKinds(nil, mapLookup(registeredKinds))
	assert.Nil(t, none)
	assert.Nil(t, nothing)
}

func strPtr(s string) *string { return &s }

func writeComponent(t *testing.T, dir, kind string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	raw, err := json.Marshal(map[string]any{"component": map[string]string{"kind": kind}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, kind+".json"), raw, 0o644))
}

func TestComponentKindLookupReadsGeneratedDefinitions(t *testing.T) {
	root := t.TempDir()
	writeComponent(t, filepath.Join(root, "aws-ecs-controller", "v1.0.0", "v1.0.0", "components"), "TaskDefinition")
	writeComponent(t, filepath.Join(root, "aws-ecs-controller", "v1.1.0", "v1.0.0", "components"), "Cluster")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "not-generated-yet", "v1.0.0", "v1.0.0"), 0o755))

	lookup := newComponentKindLookup(root)

	kinds, ok := lookup("aws-ecs-controller")
	require.True(t, ok)
	assert.Equal(t, map[string]struct{}{"TaskDefinition": {}, "Cluster": {}}, kinds, "kinds from every version are combined")

	_, ok = lookup("not-generated-yet")
	assert.False(t, ok, "a model with no generated components is unknown")

	_, ok = lookup("missing")
	assert.False(t, ok)
}

// With API unreadable, only Api would be left and `api` would look like a single
// match, so an incomplete model must not be used to correct anything.
func TestComponentKindLookupTreatsIncompleteModelAsUnknown(t *testing.T) {
	for name, breakDefinition := range map[string]func(t *testing.T, dir string){
		"undecodable definition": func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{"), 0o644))
		},
		"unreadable definition": func(t *testing.T, dir string) {
			require.NoError(t, os.Mkdir(filepath.Join(dir, "broken.json"), 0o755))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			previousLog := Log
			Log = SetupLogger("selector-kinds-test", false, &out)
			t.Cleanup(func() { Log = previousLog })

			root := t.TempDir()
			dir := filepath.Join(root, "some-model", "v1.0.0", "v1.0.0", "components")
			writeComponent(t, dir, "Api")
			breakDefinition(t, dir)

			lookup := newComponentKindLookup(root)
			selectors := _rel.SelectorSet{{Allow: _rel.Selector{From: []_rel.SelectorItem{item("some-model", "api")}}}}
			corrections, unresolved := CanonicalizeSelectorKinds(&selectors, lookup)

			assert.Empty(t, corrections)
			assert.Empty(t, unresolved)
			assert.Equal(t, "api", *selectors[0].Allow.From[0].Kind)

			_, ok := lookup("some-model")
			assert.False(t, ok, "the cached result stays unknown")
			reported := 0
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "broken.json") {
					reported++
				}
			}
			assert.Equal(t, 1, reported, "the failure is reported once")
		})
	}
}

// A directory that cannot be read hides the kinds under it, whichever level it is
// at, so the model is unknown rather than checked against the kinds left over.
func TestComponentKindLookupTreatsUnreadableDirectoryAsUnknown(t *testing.T) {
	for name, unreadable := range map[string]string{
		"model":              "",
		"version":            "v1.1.0",
		"definition version": filepath.Join("v1.1.0", "v1.0.0"),
		"components":         filepath.Join("v1.1.0", "v1.0.0", "components"),
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			previousLog := Log
			Log = SetupLogger("selector-kinds-test", false, &out)
			t.Cleanup(func() { Log = previousLog })

			root := t.TempDir()
			modelDir := filepath.Join(root, "some-model")
			writeComponent(t, filepath.Join(modelDir, "v1.0.0", "v1.0.0", "components"), "Api")
			writeComponent(t, filepath.Join(modelDir, "v1.1.0", "v1.0.0", "components"), "API")

			dir := filepath.Join(modelDir, unreadable)
			require.NoError(t, os.Chmod(dir, 0))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			if _, err := os.ReadDir(dir); err == nil {
				t.Skip("directory permissions are not enforced for this user")
			}

			selectors := _rel.SelectorSet{{Allow: _rel.Selector{From: []_rel.SelectorItem{item("some-model", "api")}}}}
			corrections, unresolved := CanonicalizeSelectorKinds(&selectors, newComponentKindLookup(root))

			assert.Empty(t, corrections)
			assert.Empty(t, unresolved)
			assert.Equal(t, "api", *selectors[0].Allow.From[0].Kind)
			assert.Contains(t, out.String(), dir, "the failure is logged")
		})
	}
}

// Files beside the version directories, and a version without components, are
// normal in a models tree and do not make a model unknown.
func TestComponentKindLookupIgnoresUnrelatedEntries(t *testing.T) {
	root := t.TempDir()
	modelDir := filepath.Join(root, "some-model")
	components := filepath.Join(modelDir, "v1.0.0", "v1.0.0", "components")
	writeComponent(t, components, "API")
	require.NoError(t, os.WriteFile(filepath.Join(modelDir, "README.md"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(components, "notes.txt"), []byte("{"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(modelDir, "v1.1.0", "v1.0.0"), 0o755))

	kinds, ok := newComponentKindLookup(root)("some-model")
	assert.True(t, ok)
	assert.Equal(t, map[string]struct{}{"API": {}}, kinds)
}

// A `*` version row is written for every version of the model, but its
// selectors are the same each time, so they are reported once.
func TestProcessRelationshipsReportsSelectorKindsOncePerRow(t *testing.T) {
	var out bytes.Buffer
	previousLog := Log
	Log = SetupLogger("relationship-test", false, &out)
	t.Cleanup(func() { Log = previousLog })

	outputDir := t.TempDir()
	versions := []string{"v1.0.0", "v1.1.0", "v1.2.0"}
	for _, version := range versions {
		writeComponent(t, filepath.Join(outputDir, "some-model", version, "v1.0.0", "components"), "API")
	}
	helper := &RelationshipCSVHelper{Relationships: []RelationshipCSV{{
		RowIndex:          4,
		Model:             "some-model",
		Version:           "*",
		KIND:              "edge",
		Type:              "non-binding",
		SubType:           "reference",
		Status:            "enabled",
		PublishToRegistry: "true",
		Selector:          `[{"allow":{"from":[{"kind":"Api","model":{"name":"some-model"}}],"to":[{"kind":"Nope","model":{"name":"some-model"}}]}}]`,
		Filename:          "relationship.json",
	}}}

	ProcessRelationships(helper, make(chan RelationshipCSV, 1), outputDir)

	for _, version := range versions {
		written, err := os.ReadFile(filepath.Join(outputDir, "some-model", version, "v1.0.0", "relationships", "relationship.json"))
		require.NoError(t, err)
		var rel _rel.RelationshipDefinition
		require.NoError(t, json.Unmarshal(written, &rel))
		assert.Equal(t, "API", *(*rel.Selectors)[0].Allow.From[0].Kind, "%s is corrected", version)
	}
	assert.Equal(t, 1, strings.Count(out.String(), "corrected to"))
	assert.Equal(t, 1, strings.Count(out.String(), "selects kind Nope"))
}

// ProcessRelationships writes the corrected kind and reports the unresolved one
// in the sync output, instead of writing a typo through silently.
func TestProcessRelationshipsCanonicalizesAndReportsSelectorKinds(t *testing.T) {
	var out bytes.Buffer
	Log = SetupLogger("relationship-test", false, &out)
	t.Cleanup(func() { Log = SetupLogger("relationship-test", false, io.Discard) })

	outputDir := t.TempDir()
	writeComponent(t, filepath.Join(outputDir, "aws-apigatewayv2-controller", "v1.0.0", "v1.0.0", "components"), "API")
	writeComponent(t, filepath.Join(outputDir, "aws-apigatewayv2-controller", "v1.0.0", "v1.0.0", "components"), "APIMapping")

	selector := `[{"allow":{"from":[{"kind":"ApiMapping","model":{"name":"aws-apigatewayv2-controller"}}],` +
		`"to":[{"kind":"Api","model":{"name":"aws-apigatewayv2-controller"}},{"kind":"Apii","model":{"name":"aws-apigatewayv2-controller"}}]}}]`
	helper := &RelationshipCSVHelper{
		Relationships: []RelationshipCSV{{
			RowIndex:          4,
			Model:             "aws-apigatewayv2-controller",
			Version:           "v1.0.0",
			KIND:              "edge",
			Type:              "non-binding",
			Status:            "enabled",
			SubType:           "reference",
			PublishToRegistry: "true",
			Selector:          selector,
			Filename:          "edge-non-binding-reference.json",
		}},
	}

	ProcessRelationships(helper, make(chan RelationshipCSV, 1), outputDir)

	written, err := os.ReadFile(filepath.Join(outputDir, "aws-apigatewayv2-controller", "v1.0.0", "v1.0.0", "relationships", "edge-non-binding-reference.json"))
	require.NoError(t, err)
	var rel _rel.RelationshipDefinition
	require.NoError(t, json.Unmarshal(written, &rel))
	require.NotNil(t, rel.Selectors)
	allow := (*rel.Selectors)[0].Allow
	assert.Equal(t, "APIMapping", *allow.From[0].Kind)
	assert.Equal(t, "API", *allow.To[0].Kind)
	assert.Equal(t, "Apii", *allow.To[1].Kind, "an unresolved kind is left as the sheet has it")

	assert.Contains(t, out.String(), "selects kind Apii, which model aws-apigatewayv2-controller does not register",
		"the unresolved kind is reported in the sync output")
	assert.Contains(t, out.String(), `selector kind "Api" corrected to "API"`, "each correction is reported too")
}
