package policies

import (
	"context"
	"fmt"
	"sync"

	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/meshkit/models/meshmodel/registry/v1alpha3"
	"github.com/meshery/meshkit/utils"
	patching "github.com/meshery/meshkit/utils/patching"
	// NOTE: This file continues to reference v1beta1/pattern for `PatternFile`
	// and `EvaluationResponse` because the evaluation helper types live only
	// in v1beta1/pattern today. v1beta3/design does not yet ship an
	// EvaluationResponse equivalent (its Design field is
	// v1beta1/pattern.PatternFile). Migrating this handler is a follow-up
	// that requires a schemas-side change to add an evaluation package
	// parallel to v1beta3/design. Tracked in meshery/schemas.
	"github.com/meshery/schemas/models/v1beta1/pattern"
	"github.com/open-policy-agent/opa/v1/rego"
	storagepkg "github.com/open-policy-agent/opa/v1/storage"
	inmem "github.com/open-policy-agent/opa/v1/storage/inmem"
	printpkg "github.com/open-policy-agent/opa/v1/topdown/print"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/singleflight"
)

// Deprecated: RegoPolicyHandler is concurrency-safe without external locking.
var SyncRelationship sync.Mutex

// Rego evaluates MeshModel relationship policies using a pre-compiled query cache.
//
// Compiled PreparedEvalQuery entries are cached for the lifetime of this Rego
// instance and are never evicted or reloaded from disk. Callers must create a
// new instance via NewRegoInstance to pick up policy file edits or updated
// relationships. The cache is keyed by query string and assumes a small, fixed
// set of evaluation queries per instance.
type Rego struct {
	store     storagepkg.Store
	ctx       context.Context
	policyDir string
	mu        sync.RWMutex
	// prepGroup coalesces concurrent cache misses for the same query string.
	prepGroup singleflight.Group
	// preparedQueries caches compiled queries for the lifetime of Rego; assumes a
	// small fixed set of queries and static policyDir contents.
	preparedQueries map[string]rego.PreparedEvalQuery
}

// NewRegoInstance creates a new Rego evaluator with relationships loaded.
// Policy files in policyDir are loaded and compiled lazily per query on first
// evaluation and cached for the lifetime of the returned Rego instance; create a
// new instance to pick up policy file changes on disk.
func NewRegoInstance(policyDir string, regManager *registry.RegistryManager) (*Rego, error) {
	if regManager == nil {
		return nil, ErrNilRegistryManager()
	}
	ctx := context.Background()

	registeredRels, _, _, err := regManager.GetEntities(&v1alpha3.RelationshipFilter{})
	if err != nil {
		return nil, err
	}

	// initialize in-memory store with relationships; omit an open write transaction
	// so each PreparedEvalQuery.Eval acquires its own read-only transaction safely.
	data := map[string]interface{}{"relationships": registeredRels}
	store := inmem.NewFromObject(data)

	return &Rego{
		store:           store,
		ctx:             ctx,
		policyDir:       policyDir,
		preparedQueries: make(map[string]rego.PreparedEvalQuery),
	}, nil
}

// CustomPrint implements the print.Hook interface to capture print statements
type CustomPrint struct {
	Messages []string
}

func (cp *CustomPrint) Print(ctx printpkg.Context, msg string) error {
	cp.Messages = append(cp.Messages, msg)
	logrus.Info("[OPA] ", msg)
	return nil
}

// ComponentUpdateActionPayload describes patch action from policy
type ComponentUpdateActionPayload struct {
	Id    string      `json:"id"`
	Value interface{} `json:"value"`
	Path  []string    `json:"path"`
}

func (r *Rego) preparedQuery(query string) (rego.PreparedEvalQuery, error) {
	r.mu.RLock()
	pq, ok := r.preparedQueries[query]
	r.mu.RUnlock()
	if ok {
		return pq, nil
	}

	// Coalesce concurrent cache misses for the same query while keeping r.mu
	// unlocked during preparation so cache hits for other queries never stall.
	v, err, _ := r.prepGroup.Do(query, func() (interface{}, error) {
		r.mu.RLock()
		cached, exists := r.preparedQueries[query]
		r.mu.RUnlock()
		if exists {
			return cached, nil
		}

		txn, err := r.store.NewTransaction(r.ctx, storagepkg.WriteParams)
		if err != nil {
			return rego.PreparedEvalQuery{}, ErrPrepareForEval(fmt.Errorf("failed to start transaction: %w", err))
		}

		compiled, err := rego.New(
			rego.Query(query),
			rego.Load([]string{r.policyDir}, nil),
			rego.Store(r.store),
			rego.Transaction(txn),
			rego.EnablePrintStatements(true),
		).PrepareForEval(r.ctx)
		if err != nil {
			r.store.Abort(r.ctx, txn)
			logrus.Error("error preparing Rego evaluation:", err)
			return rego.PreparedEvalQuery{}, ErrPrepareForEval(err)
		}
		if err := r.store.Commit(r.ctx, txn); err != nil {
			return rego.PreparedEvalQuery{}, ErrPrepareForEval(fmt.Errorf("failed to commit transaction: %w", err))
		}

		r.mu.Lock()
		if r.preparedQueries == nil {
			r.preparedQueries = make(map[string]rego.PreparedEvalQuery)
		}
		r.preparedQueries[query] = compiled
		r.mu.Unlock()
		return compiled, nil
	})
	if err != nil {
		return rego.PreparedEvalQuery{}, err
	}
	return v.(rego.PreparedEvalQuery), nil
}

// RegoPolicyHandler evaluates the given policy query against the design
func (r *Rego) RegoPolicyHandler(
	design pattern.PatternFile,
	query string,
) (pattern.EvaluationResponse, error) {
	var resp pattern.EvaluationResponse
	if r == nil || r.store == nil {
		return resp, fmt.Errorf("policy engine is not initialized")
	}

	pq, err := r.preparedQuery(query)
	if err != nil {
		return resp, err
	}

	// Attach a fresh CustomPrint per evaluation so concurrent Eval calls never race.
	printHook := &CustomPrint{}
	evalResult, err := pq.Eval(
		r.ctx,
		rego.EvalInput(design),
		rego.EvalPrintHook(printHook),
	)
	if err != nil {
		return resp, err
	}
	if len(evalResult) == 0 || len(evalResult[0].Expressions) == 0 {
		return resp, fmt.Errorf("evaluation returned no results")
	}

	// Extract `evaluate` key
	outMap, err := utils.Cast[map[string]interface{}](evalResult[0].Expressions[0].Value)
	if err != nil {
		return resp, err
	}
	rawEval, ok := outMap["evaluate"]
	if !ok {
		return resp, fmt.Errorf("evaluate key missing in result")
	}

	// Unmarshal into EvaluationResponse
	resp, err = utils.MarshalAndUnmarshal[interface{}, pattern.EvaluationResponse](rawEval)
	if err != nil {
		return resp, err
	}

	// Gather component configuration updates
	var updates []ComponentUpdateActionPayload
	for _, action := range resp.Actions {
		if action.Op == "update_component_configuration" {
			pl, err := utils.MarshalAndUnmarshal[map[string]interface{}, ComponentUpdateActionPayload](action.Value)
			if err != nil {
				logrus.Warn("failed to parse payload:", err)
				continue
			}
			updates = append(updates, pl)
		}
	}

	// Apply patches to components
	for _, comp := range resp.Design.Components {
		var patches []patching.Patch
		for _, up := range updates {
			if up.Id == comp.ID.String() {
				if len(up.Path) < 2 {
					logrus.Warn("ignoring update_component_configuration action with missing configuration path")
					continue
				}
				patches = append(patches, patching.Patch{Path: up.Path[1:], Value: up.Value})
			}
		}
		if len(patches) == 0 {
			continue
		}
		updatedConfig, err := patching.ApplyPatches(comp.Configuration, patches)
		if err != nil {
			logrus.Errorf("error applying patches: %v", err)
			continue
		}
		comp.Configuration = updatedConfig
	}

	return resp, nil
}
