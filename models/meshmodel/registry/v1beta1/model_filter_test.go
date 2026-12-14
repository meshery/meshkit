package v1beta1

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/core"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupModelFilterTestDB(tb testing.TB) *database.Handler {
	tb.Helper()
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(tb, err)
	require.NoError(tb, db.AutoMigrate(
		&category.CategoryDefinition{},
		&connection.Connection{},
		&registry.Registry{},
		&model.ModelDefinition{},
		&component.ComponentDefinition{},
		&relationship.RelationshipDefinition{},
	))
	return &db
}

func seedModelGraph(tb testing.TB, db *database.Handler, numModels, compsPerModel, relsPerModel int) []core.Uuid {
	tb.Helper()

	catID, err := uuid.NewV4()
	require.NoError(tb, err)
	cat := category.CategoryDefinition{
		ID:   catID,
		Name: "Orchestration & Management",
	}
	require.NoError(tb, db.Create(&cat).Error)

	connID, err := uuid.NewV4()
	require.NoError(tb, err)
	conn := connection.Connection{
		ID:     connID,
		Kind:   "kubernetes",
		Name:   "k8s-registrant",
		Status: connection.ConnectionStatusRegistered,
	}
	require.NoError(tb, db.Create(&conn).Error)

	modelIDs := make([]core.Uuid, 0, numModels)
	for i := 0; i < numModels; i++ {
		mID, err := uuid.NewV4()
		require.NoError(tb, err)

		m := model.ModelDefinition{
			ID:           mID,
			Name:         fmt.Sprintf("model-%03d", i),
			DisplayName:  fmt.Sprintf("Model %03d", i),
			CategoryId:   catID,
			RegistrantId: connID,
			Status:       model.Enabled,
			Model:        model.Model{Version: "1.0.0"},
		}
		require.NoError(tb, db.Create(&m).Error)

		regID, err := uuid.NewV4()
		require.NoError(tb, err)
		reg := registry.Registry{
			ID:           regID,
			RegistrantID: connID,
			Entity:       mID,
			Type:         "model",
		}
		require.NoError(tb, db.Create(&reg).Error)

		// Vary counts for the first model (0 components) if compsPerModel > 0 to exercise zero-count models too.
		cCount := compsPerModel
		rCount := relsPerModel
		if numModels > 2 && i == 0 && compsPerModel > 1 {
			cCount = 0
		}
		if numModels > 2 && i == 1 && relsPerModel > 1 {
			rCount = 0
		}

		for j := 0; j < cCount; j++ {
			cID, err := uuid.NewV4()
			require.NoError(tb, err)
			cd := component.ComponentDefinition{
				ID:          cID,
				DisplayName: fmt.Sprintf("Comp-%d-%d", i, j),
				ModelID:     &mID,
				Styles:      &core.ComponentStyles{PrimaryColor: "#00b39f", SvgColor: "comp.svg"},
				Component: component.Component{
					Kind:    fmt.Sprintf("Kind%d_%d", i, j),
					Version: "v1",
					Schema:  strings.Repeat("x", 1024),
				},
			}
			require.NoError(tb, db.Create(&cd).Error)
		}

		for j := 0; j < rCount; j++ {
			rID, err := uuid.NewV4()
			require.NoError(tb, err)
			rel := relationship.RelationshipDefinition{
				ID:               rID,
				Kind:             relationship.Edge,
				RelationshipType: "parent",
				SubType:          fmt.Sprintf("sub-%d-%d", i, j),
				ModelId:          &mID,
			}
			require.NoError(tb, db.Create(&rel).Error)
		}

		modelIDs = append(modelIDs, mID)
	}
	return modelIDs
}

func registerQueryCounter(tb testing.TB, db *database.Handler) *atomic.Int64 {
	tb.Helper()
	var queries atomic.Int64
	cbName := "test:query_counter:" + tb.Name()
	require.NoError(tb, db.Callback().Query().After("gorm:query").Register(cbName+":query", func(_ *gorm.DB) {
		queries.Add(1)
	}))
	// Scan() (used by countByModelID) routes through Row callbacks rather than Query callbacks.
	require.NoError(tb, db.Callback().Row().After("gorm:row").Register(cbName+":row", func(_ *gorm.DB) {
		queries.Add(1)
	}))
	return &queries
}

func TestModelFilterGet_BatchedQueriesO1AndCorrectData(t *testing.T) {
	const numModels = 15
	db := setupModelFilterTestDB(t)
	modelIDs := seedModelGraph(t, db, numModels, 3, 2)
	queries := registerQueryCounter(t, db)

	t.Run("full fetch with components and relationships runs O(1) queries", func(t *testing.T) {
		queries.Store(0)
		mf := &ModelFilter{
			Components:    true,
			Relationships: true,
		}
		defs, count, uniqueCount, err := mf.Get(db)
		require.NoError(t, err)
		assert.Equal(t, int64(numModels), count)
		assert.Equal(t, numModels, uniqueCount)
		require.Len(t, defs, numModels)

		// Previously 4N+1 (>60 queries for N=15); batched must stay O(1) (<= 8 including Preloads & Count).
		assert.LessOrEqual(t, queries.Load(), int64(8), "expected O(1) queries, got %d", queries.Load())

		for _, e := range defs {
			m := e.(*model.ModelDefinition)
			switch m.ID {
			case modelIDs[0]:
				assert.Equal(t, 0, m.ComponentsCount)
				assert.Empty(t, m.Components)
				assert.Equal(t, 2, m.RelationshipsCount)
				assert.Len(t, m.Relationships, 2)
			case modelIDs[1]:
				assert.Equal(t, 3, m.ComponentsCount)
				assert.Len(t, m.Components, 3)
				assert.Equal(t, 0, m.RelationshipsCount)
				assert.Empty(t, m.Relationships)
			default:
				assert.Equal(t, 3, m.ComponentsCount)
				assert.Len(t, m.Components, 3)
				comps := m.Components.([]component.ComponentDefinition)
				for _, c := range comps {
					require.NotNil(t, c.Styles)
					assert.Equal(t, "#00b39f", c.Styles.PrimaryColor)
				}
				assert.Equal(t, 2, m.RelationshipsCount)
				assert.Len(t, m.Relationships, 2)
			}
		}
	})

	t.Run("trim mode returns counts without fetching component or relationship rows", func(t *testing.T) {
		queries.Store(0)
		mf := &ModelFilter{
			Trim:          true,
			Components:    true,
			Relationships: true,
		}
		defs, count, _, err := mf.Get(db)
		require.NoError(t, err)
		assert.Equal(t, int64(numModels), count)
		require.Len(t, defs, numModels)
		assert.LessOrEqual(t, queries.Load(), int64(4))

		for _, e := range defs {
			m := e.(*model.ModelDefinition)
			assert.Nil(t, m.Components)
			assert.Nil(t, m.Relationships)
			if m.ID == modelIDs[0] {
				assert.Equal(t, 0, m.ComponentsCount)
				assert.Equal(t, 2, m.RelationshipsCount)
			} else if m.ID == modelIDs[1] {
				assert.Equal(t, 3, m.ComponentsCount)
				assert.Equal(t, 0, m.RelationshipsCount)
			} else {
				assert.Equal(t, 3, m.ComponentsCount)
				assert.Equal(t, 2, m.RelationshipsCount)
			}
		}
	})

	t.Run("empty result skips batch queries", func(t *testing.T) {
		queries.Store(0)
		mf := &ModelFilter{
			Name:          "does-not-exist",
			Components:    true,
			Relationships: true,
		}
		defs, count, uniqueCount, err := mf.Get(db)
		require.NoError(t, err)
		assert.Empty(t, defs)
		assert.Equal(t, int64(0), count)
		assert.Equal(t, 0, uniqueCount)
		assert.LessOrEqual(t, queries.Load(), int64(2))
	})

	t.Run("pagination preserves total count and slices page", func(t *testing.T) {
		mf := &ModelFilter{
			Limit:      5,
			Offset:     3,
			Components: true,
		}
		defs, count, uniqueCount, err := mf.Get(db)
		require.NoError(t, err)
		assert.Equal(t, int64(numModels), count)
		assert.Equal(t, 5, uniqueCount)
		assert.Len(t, defs, 5)
	})
}

func TestModelFilterBatchHelpers_ChunkingOver500IDs(t *testing.T) {
	db := setupModelFilterTestDB(t)
	const total = 550
	ids := make([]core.Uuid, 0, total)
	for i := 0; i < total; i++ {
		mID, err := uuid.NewV4()
		require.NoError(t, err)
		cID, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, db.Create(&component.ComponentDefinition{
			ID:      cID,
			ModelID: &mID,
			Component: component.Component{
				Kind:    fmt.Sprintf("K%d", i),
				Version: "v1",
			},
		}).Error)
		rID, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, db.Create(&relationship.RelationshipDefinition{
			ID:               rID,
			Kind:             relationship.Edge,
			RelationshipType: "parent",
			SubType:          fmt.Sprintf("sub-%d", i),
			ModelId:          &mID,
		}).Error)
		ids = append(ids, mID)
	}

	counts, err := countByModelID(db, &component.ComponentDefinition{}, ids)
	require.NoError(t, err)
	assert.Len(t, counts, total)

	comps, err := fetchComponentsByModelID(db, ids)
	require.NoError(t, err)
	assert.Len(t, comps, total)

	rels, err := fetchRelationshipsByModelID(db, ids)
	require.NoError(t, err)
	assert.Len(t, rels, total)
}

func TestModelFilterGet_CountMatchesFetchedLengthWithDeletedAt(t *testing.T) {
	db := setupModelFilterTestDB(t)
	modelIDs := seedModelGraph(t, db, 1, 2, 1)
	require.Len(t, modelIDs, 1)

	// Mark one component with a non-null DeletedAt; ComponentDefinition.DeletedAt is
	// core.NullTime (not gorm.DeletedAt), so both countByModelID (Scan) and
	// fetchComponentsByModelID (Find) must treat it identically and never diverge.
	res := db.Exec(
		"UPDATE component_definition_dbs SET deleted_at = ? WHERE id = (SELECT id FROM component_definition_dbs WHERE model_id = ? LIMIT 1)",
		time.Now().UTC(), modelIDs[0],
	)
	require.NoError(t, res.Error)
	require.Equal(t, int64(1), res.RowsAffected)

	defs, _, _, err := (&ModelFilter{Components: true, Relationships: true}).Get(db)
	require.NoError(t, err)
	require.Len(t, defs, 1)
	m := defs[0].(*model.ModelDefinition)
	comps := m.Components.([]component.ComponentDefinition)
	assert.Equal(t, 2, m.ComponentsCount)
	assert.Len(t, comps, 2)
	assert.Equal(t, m.ComponentsCount, len(comps))
	assert.Equal(t, 1, m.RelationshipsCount)
	assert.Len(t, m.Relationships, 1)
}

func BenchmarkModelFilterGet_20Models(b *testing.B) {
	db := setupModelFilterTestDB(b)
	seedModelGraph(b, db, 20, 5, 2)
	mf := &ModelFilter{
		Components:    true,
		Relationships: true,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		defs, _, _, err := mf.Get(db)
		if err != nil {
			b.Fatal(err)
		}
		if len(defs) != 20 {
			b.Fatalf("expected 20 models, got %d", len(defs))
		}
	}
}
