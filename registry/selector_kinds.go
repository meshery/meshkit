package registry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/meshery/meshkit/utils"
	_rel "github.com/meshery/schemas/models/v1alpha3/relationship"
)

// SelectorKindCorrection records a selector kind that was rewritten to the
// spelling its model registers, for example `Api` to `API`.
type SelectorKindCorrection struct {
	Model string
	From  string
	To    string
}

// UnresolvedSelectorKind records a selector kind that matches no component kind
// of its model, or that matches more than one kind case-insensitively.
// Candidates lists the kinds it matched in the ambiguous case.
type UnresolvedSelectorKind struct {
	Model      string
	Kind       string
	Candidates []string
}

// componentKindLookup returns the component kinds a model registers, and false
// when the model is not known.
type componentKindLookup func(modelName string) (map[string]struct{}, bool)

// CanonicalizeSelectorKinds checks every selector kind in selectors against the
// component kinds its model registers, as returned by lookup.
//
// A kind that matches a registered kind exactly is left as is. Otherwise, a kind
// that matches exactly one registered kind ignoring case is rewritten to that
// kind and returned as a correction. A kind that matches none, or more than one,
// is left unchanged and returned as unresolved, so the caller can report it.
//
// Selector items without a kind, with the `*` kind, without a model, with the
// `*` model, or naming a model lookup does not know (including one with no
// generated components) are skipped: there is nothing to check them against.
func CanonicalizeSelectorKinds(selectors *_rel.SelectorSet, lookup componentKindLookup) ([]SelectorKindCorrection, []UnresolvedSelectorKind) {
	if selectors == nil {
		return nil, nil
	}

	var corrections []SelectorKindCorrection
	var unresolved []UnresolvedSelectorKind

	check := func(items []_rel.SelectorItem) {
		for i := range items {
			item := &items[i]
			if item.Kind == nil || *item.Kind == "" || *item.Kind == "*" {
				continue
			}
			if item.Model == nil || item.Model.Name == "" || item.Model.Name == "*" {
				continue
			}
			registered, ok := lookup(item.Model.Name)
			if !ok {
				continue
			}

			kind := *item.Kind
			resolved, candidates := resolveSelectorKind(kind, registered)
			switch {
			case resolved == kind:
			case resolved != "":
				*item.Kind = resolved
				corrections = append(corrections, SelectorKindCorrection{Model: item.Model.Name, From: kind, To: resolved})
			default:
				unresolved = append(unresolved, UnresolvedSelectorKind{Model: item.Model.Name, Kind: kind, Candidates: candidates})
			}
		}
	}

	for i := range *selectors {
		set := &(*selectors)[i]
		check(set.Allow.From)
		check(set.Allow.To)
		if set.Deny != nil {
			check(set.Deny.From)
			check(set.Deny.To)
		}
	}

	return corrections, unresolved
}

// resolveSelectorKind returns the registered kind that kind refers to: the
// exact match if there is one, otherwise the single registered kind equal to it
// ignoring case. When more than one registered kind matches ignoring case, it
// returns no kind and those candidates, sorted; it never guesses between them.
func resolveSelectorKind(kind string, registered map[string]struct{}) (string, []string) {
	if _, ok := registered[kind]; ok {
		return kind, nil
	}

	var matches []string
	for candidate := range registered {
		if strings.EqualFold(candidate, kind) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	sort.Strings(matches)
	return "", matches
}

// newComponentKindLookup returns a lookup that reads the component kinds of a
// model from the generated definitions under outputPath, in the layout
// `<outputPath>/<model>/<version>/<definition version>/components/*.json`.
// Kinds from every version of a model are combined. Results are cached, so each
// model is read once per run.
//
// If any definition of a model cannot be read or decoded, the failure is logged
// and the model is treated as unknown: with a kind missing from the set, an
// ambiguous selector kind could look like a single match and be rewritten.
func newComponentKindLookup(outputPath string) componentKindLookup {
	cache := map[string]map[string]struct{}{}
	known := map[string]bool{}

	return func(modelName string) (map[string]struct{}, bool) {
		if kinds, ok := cache[modelName]; ok {
			return kinds, known[modelName]
		}

		kinds := map[string]struct{}{}
		cache[modelName] = kinds

		modelDir := filepath.Join(outputPath, modelName)
		if info, err := os.Stat(modelDir); err != nil || !info.IsDir() {
			return kinds, false
		}

		files, err := filepath.Glob(filepath.Join(modelDir, "*", "*", "components", "*.json"))
		if err != nil {
			return kinds, false
		}
		complete := true
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				Log.Error(utils.ErrReadFile(err, file))
				complete = false
				continue
			}
			var definition struct {
				Component struct {
					Kind string `json:"kind"`
				} `json:"component"`
			}
			if err := json.Unmarshal(raw, &definition); err != nil {
				Log.Error(utils.ErrUnmarshal(fmt.Errorf("%s: %w", file, err)))
				complete = false
				continue
			}
			if definition.Component.Kind != "" {
				kinds[definition.Component.Kind] = struct{}{}
			}
		}
		// A model with no generated components yet has nothing to check its
		// selectors against; treat it as unknown rather than flag every kind.
		known[modelName] = complete && len(kinds) > 0
		return kinds, known[modelName]
	}
}
