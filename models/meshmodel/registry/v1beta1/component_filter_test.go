package v1beta1

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	"github.com/meshery/schemas/models/core"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The four-table `SELECT *` scan in Get() drops the serializer-backed `styles`
// column: GORM cannot apply the json serializer through a multi-embedded
// composite scan, so components come back with Styles == nil even though the
// column holds valid JSON. hydrateComponentStyles must restore it from the
// authoritative single-table row.
func TestHydrateComponentStylesRestoresDroppedStyles(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&component.ComponentDefinition{}))

	wantSvg := map[string]string{}
	var stored []component.ComponentDefinition
	for _, kind := range []string{"BGPPolicy", "Egress", "Tier"} {
		id, err := uuid.NewV4()
		require.NoError(t, err)
		svg := "ui/public/static/img/meshmodels/antrea/color/" + kind + "-color.svg"
		cd := component.ComponentDefinition{
			ID:        id,
			Component: component.Component{Kind: kind, Version: "v1"},
			Styles:    &core.ComponentStyles{PrimaryColor: "#00c1d5", SvgColor: svg},
		}
		require.NoError(t, db.Create(&cd).Error)
		stored = append(stored, cd)
		wantSvg[id.String()] = svg
	}

	// Simulate the join scan dropping Styles on every returned component.
	defs := make([]entity.Entity, 0, len(stored))
	for i := range stored {
		dropped := stored[i]
		dropped.Styles = nil
		defs = append(defs, &dropped)
	}

	require.NoError(t, hydrateComponentStyles(&db, defs))

	for _, e := range defs {
		cd := e.(*component.ComponentDefinition)
		require.NotNilf(t, cd.Styles, "styles not re-hydrated for %s", cd.Component.Kind)
		assert.Equal(t, "#00c1d5", cd.Styles.PrimaryColor)
		assert.Equal(t, wantSvg[cd.ID.String()], cd.Styles.SvgColor)
	}
}

// Duplicate component rows in the input (the join can return duplicates) must be
// de-duplicated and still hydrated correctly.
func TestHydrateComponentStylesDeduplicatesIDs(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&component.ComponentDefinition{}))

	id, err := uuid.NewV4()
	require.NoError(t, err)
	require.NoError(t, db.Create(&component.ComponentDefinition{
		ID:        id,
		Component: component.Component{Kind: "Egress", Version: "v1"},
		Styles:    &core.ComponentStyles{PrimaryColor: "#00c1d5", SvgColor: "egress-color.svg"},
	}).Error)

	first := &component.ComponentDefinition{ID: id, Component: component.Component{Kind: "Egress", Version: "v1"}}
	second := &component.ComponentDefinition{ID: id, Component: component.Component{Kind: "Egress", Version: "v1"}}
	require.NoError(t, hydrateComponentStyles(&db, []entity.Entity{first, second}))

	for _, cd := range []*component.ComponentDefinition{first, second} {
		require.NotNil(t, cd.Styles)
		assert.Equal(t, "egress-color.svg", cd.Styles.SvgColor)
	}
}

// hydrateComponentStyles must be a no-op for components that already have styles
// and must tolerate an empty input slice.
func TestHydrateComponentStylesNoopWhenPopulated(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&component.ComponentDefinition{}))

	require.NoError(t, hydrateComponentStyles(&db, nil)) // must not error on empty input

	existing := &core.ComponentStyles{PrimaryColor: "#123456", SvgColor: "keep.svg"}
	cd := &component.ComponentDefinition{
		Component: component.Component{Kind: "Keep", Version: "v1"},
		Styles:    existing,
	}
	require.NoError(t, hydrateComponentStyles(&db, []entity.Entity{cd}))
	assert.Same(t, existing, cd.Styles, "already-populated styles must be left untouched")
}

func seedComponentFilterTestDB(tb testing.TB, count int, schemaSize int) *database.Handler {
	tb.Helper()
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(tb, err)
	require.NoError(tb, db.AutoMigrate(
		&category.CategoryDefinition{},
		&connection.Connection{},
		&model.ModelDefinition{},
		&component.ComponentDefinition{},
	))

	catID, err := uuid.NewV4()
	require.NoError(tb, err)
	require.NoError(tb, db.Create(&category.CategoryDefinition{ID: catID, Name: "Orchestration"}).Error)

	connID, err := uuid.NewV4()
	require.NoError(tb, err)
	require.NoError(tb, db.Create(&connection.Connection{
		ID:     connID,
		Kind:   "kubernetes",
		Name:   "k8s",
		Status: connection.ConnectionStatusRegistered,
	}).Error)

	modelID, err := uuid.NewV4()
	require.NoError(tb, err)
	require.NoError(tb, db.Create(&model.ModelDefinition{
		ID:           modelID,
		Name:         "kubernetes",
		DisplayName:  "Kubernetes",
		CategoryId:   catID,
		RegistrantId: connID,
		Status:       model.Enabled,
		Model:        model.Model{Version: "1.28.0"},
	}).Error)

	largeSchema := `{"type":"object","description":"` + strings.Repeat("a", schemaSize) + `"}`
	enabled := component.Enabled
	for i := 0; i < count; i++ {
		cID, err := uuid.NewV4()
		require.NoError(tb, err)
		require.NoError(tb, db.Create(&component.ComponentDefinition{
			ID:          cID,
			DisplayName: fmt.Sprintf("Pod-%d", i),
			ModelID:     &modelID,
			Status:      &enabled,
			Styles:      &core.ComponentStyles{PrimaryColor: "#326ce5", SvgColor: "pod.svg"},
			Component: component.Component{
				Kind:    fmt.Sprintf("Pod%d", i),
				Version: "v1",
				Schema:  largeSchema,
			},
		}).Error)
	}
	return &db
}

func TestComponentFilterGet_TrimStripsSchemaAtDBLayer(t *testing.T) {
	db := seedComponentFilterTestDB(t, 4, 16*1024)

	trimmed, total, uniqueCount, err := (&ComponentFilter{Trim: true}).Get(db)
	require.NoError(t, err)
	assert.Equal(t, int64(4), total)
	assert.Equal(t, 4, uniqueCount)
	require.Len(t, trimmed, 4)

	for _, e := range trimmed {
		cd := e.(*component.ComponentDefinition)
		assert.NotEmpty(t, cd.Component.Kind)
		assert.Equal(t, "v1", cd.Component.Version)
		assert.Empty(t, cd.Component.Schema)
		require.NotNil(t, cd.Styles)
		assert.Equal(t, "#326ce5", cd.Styles.PrimaryColor)
	}

	full, totalFull, _, err := (&ComponentFilter{Trim: false}).Get(db)
	require.NoError(t, err)
	assert.Equal(t, int64(4), totalFull)
	require.Len(t, full, 4)
	for _, e := range full {
		cd := e.(*component.ComponentDefinition)
		assert.Greater(t, len(cd.Component.Schema), 16*1024)
	}
}

func TestHydrateComponentStylesChunkingOver500IDs(t *testing.T) {
	const total = 1050
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&component.ComponentDefinition{}))

	defs := make([]entity.Entity, 0, total)
	for i := 0; i < total; i++ {
		id, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, db.Create(&component.ComponentDefinition{
			ID:        id,
			Component: component.Component{Kind: fmt.Sprintf("Kind%d", i), Version: "v1"},
			Styles:    &core.ComponentStyles{PrimaryColor: "#00b39f"},
		}).Error)
		defs = append(defs, &component.ComponentDefinition{ID: id})
	}

	require.NoError(t, hydrateComponentStyles(&db, defs))
	for _, e := range defs {
		cd := e.(*component.ComponentDefinition)
		require.NotNil(t, cd.Styles)
		assert.Equal(t, "#00b39f", cd.Styles.PrimaryColor)
	}
}

func TestComponentFilterGet_TrimHandlesNullOrEmptyComponentJSON(t *testing.T) {
	db := seedComponentFilterTestDB(t, 1, 64)
	// Corrupt/blank out the component JSON on the seeded row to verify json_valid guard.
	require.NoError(t, db.Exec("UPDATE component_definition_dbs SET component = ''").Error)

	trimmed, total, _, err := (&ComponentFilter{Trim: true}).Get(db)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, trimmed, 1)
	cd := trimmed[0].(*component.ComponentDefinition)
	assert.Empty(t, cd.Component.Schema)
}

func TestComponentSelectClause_Dialects(t *testing.T) {
	sqliteDB, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)

	assert.Equal(t, "component_definition_dbs.*, model_dbs.*,category_dbs.*, connections.*", componentSelectClause(&sqliteDB, false))
	assert.Contains(t, componentSelectClause(&sqliteDB, true), "json_remove(")

	pgDB := &database.Handler{DB: &gorm.DB{Config: &gorm.Config{Dialector: postgres.New(postgres.Config{})}}}
	assert.Contains(t, componentSelectClause(pgDB, true), "::jsonb - 'schema'")
}

func BenchmarkComponentFilterGet_Trim(b *testing.B) {
	db := seedComponentFilterTestDB(b, 50, 16*1024)
	b.Run("TrimTrue", func(b *testing.B) {
		cf := &ComponentFilter{Trim: true}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			defs, _, _, err := cf.Get(db)
			if err != nil || len(defs) != 50 {
				b.Fatalf("unexpected result: len=%d err=%v", len(defs), err)
			}
		}
	})
	b.Run("TrimFalse", func(b *testing.B) {
		cf := &ComponentFilter{Trim: false}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			defs, _, _, err := cf.Get(db)
			if err != nil || len(defs) != 50 {
				b.Fatalf("unexpected result: len=%d err=%v", len(defs), err)
			}
		}
	})
}
