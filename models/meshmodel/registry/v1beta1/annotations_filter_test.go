package v1beta1

import (
	"strings"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func boolPtr(b bool) *bool {
	return &b
}

func seedAnnotationsTestDB(t *testing.T, includeInvalidJSON bool) *database.Handler {
	t.Helper()
	db := setupModelFilterTestDB(t)

	catID, err := uuid.NewV4()
	require.NoError(t, err)
	require.NoError(t, db.Create(&category.CategoryDefinition{
		ID:   catID,
		Name: "Orchestration & Management",
	}).Error)

	connID, err := uuid.NewV4()
	require.NoError(t, err)
	require.NoError(t, db.Create(&connection.Connection{
		ID:     connID,
		Kind:   "kubernetes",
		Name:   "k8s-registrant",
		Status: connection.ConnectionStatusRegistered,
	}).Error)

	type modelSeed struct {
		name      string
		metadata  *model.ModelDefinition_Metadata
		rawUpdate *string // optional raw SQL override for metadata column
	}
	omittedJSON := `{}`
	modelSeeds := []modelSeed{
		{name: "model-nil-metadata", metadata: nil},
		{name: "model-omitted-isAnnotation", metadata: nil, rawUpdate: &omittedJSON},
		{name: "model-null-isAnnotation", metadata: &model.ModelDefinition_Metadata{IsAnnotation: nil}},
		{name: "model-false-isAnnotation", metadata: &model.ModelDefinition_Metadata{IsAnnotation: boolPtr(false)}},
		{name: "model-true-isAnnotation", metadata: &model.ModelDefinition_Metadata{IsAnnotation: boolPtr(true)}},
	}
	if includeInvalidJSON {
		invalidJSON := `not-valid-json`
		emptyBytes := ``
		modelSeeds = append(modelSeeds,
			modelSeed{name: "model-invalid-json", metadata: nil, rawUpdate: &invalidJSON},
			modelSeed{name: "model-empty-metadata", metadata: nil, rawUpdate: &emptyBytes},
		)
	}

	var parentModelID uuid.UUID
	for i, ms := range modelSeeds {
		mID, err := uuid.NewV4()
		require.NoError(t, err)
		if i == 0 {
			parentModelID = mID
		}

		m := model.ModelDefinition{
			ID:           mID,
			Name:         ms.name,
			DisplayName:  ms.name,
			CategoryId:   catID,
			RegistrantId: connID,
			Status:       model.Enabled,
			Model:        model.Model{Version: "1.0.0"},
			Metadata:     ms.metadata,
		}
		require.NoError(t, db.Create(&m).Error)
		if ms.rawUpdate != nil {
			res := db.Exec("UPDATE model_dbs SET metadata = CAST(? AS BLOB) WHERE id = ?", *ms.rawUpdate, mID)
			require.NoError(t, res.Error)
			require.Equal(t, int64(1), res.RowsAffected)
		}

		regID, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, db.Create(&registry.Registry{
			ID:           regID,
			RegistrantID: connID,
			Entity:       mID,
			Type:         "model",
		}).Error)
	}

	type compSeed struct {
		kind      string
		isAnnot   bool
		setNull   bool
		rawUpdate *string
	}
	nullIsAnnotJSON := `{"isAnnotation":null}`
	compSeeds := []compSeed{
		{kind: "CompNullMetadata", setNull: true},
		{kind: "CompOmittedIsAnnotation", rawUpdate: &omittedJSON},
		{kind: "CompNullIsAnnotation", rawUpdate: &nullIsAnnotJSON},
		{kind: "CompFalseIsAnnotation", isAnnot: false},
		{kind: "CompTrueIsAnnotation", isAnnot: true},
	}
	if includeInvalidJSON {
		invalidJSON := `not-valid-json`
		emptyBytes := ``
		compSeeds = append(compSeeds,
			compSeed{kind: "CompInvalidJSON", rawUpdate: &invalidJSON},
			compSeed{kind: "CompEmptyMetadata", rawUpdate: &emptyBytes},
		)
	}

	enabled := component.Enabled
	for _, cs := range compSeeds {
		cID, err := uuid.NewV4()
		require.NoError(t, err)
		cd := component.ComponentDefinition{
			ID:          cID,
			DisplayName: cs.kind,
			ModelID:     &parentModelID,
			Status:      &enabled,
			Metadata:    component.ComponentDefinition_Metadata{IsAnnotation: cs.isAnnot},
			Component: component.Component{
				Kind:    cs.kind,
				Version: "v1",
			},
		}
		require.NoError(t, db.Create(&cd).Error)
		if cs.setNull {
			res := db.Exec("UPDATE component_definition_dbs SET metadata = NULL WHERE id = ?", cID)
			require.NoError(t, res.Error)
			require.Equal(t, int64(1), res.RowsAffected)
		} else if cs.rawUpdate != nil {
			res := db.Exec("UPDATE component_definition_dbs SET metadata = CAST(? AS BLOB) WHERE id = ?", *cs.rawUpdate, cID)
			require.NoError(t, res.Error)
			require.Equal(t, int64(1), res.RowsAffected)
		}
	}

	return db
}

func TestModelFilterGet_Annotations(t *testing.T) {
	db := seedAnnotationsTestDB(t, false)

	modelNames := func(t *testing.T, annotations string) ([]string, int64) {
		t.Helper()
		defs, count, _, err := (&ModelFilter{Annotations: annotations}).Get(db)
		require.NoError(t, err)
		names := make([]string, 0, len(defs))
		for _, e := range defs {
			names = append(names, e.(*model.ModelDefinition).Name)
		}
		return names, count
	}

	t.Run("annotations=false returns all non-annotation models including NULL and omitted metadata", func(t *testing.T) {
		names, count := modelNames(t, "false")
		assert.Equal(t, int64(4), count)
		assert.ElementsMatch(t, []string{
			"model-nil-metadata",
			"model-omitted-isAnnotation",
			"model-null-isAnnotation",
			"model-false-isAnnotation",
		}, names)
	})

	t.Run("annotations=true returns only models with isAnnotation=true", func(t *testing.T) {
		names, count := modelNames(t, "true")
		assert.Equal(t, int64(1), count)
		assert.ElementsMatch(t, []string{"model-true-isAnnotation"}, names)
	})

	t.Run("annotations empty returns all models", func(t *testing.T) {
		names, count := modelNames(t, "")
		assert.Equal(t, int64(5), count)
		assert.Len(t, names, 5)
	})

	t.Run("annotations unrecognized value returns all models", func(t *testing.T) {
		names, count := modelNames(t, "all")
		assert.Equal(t, int64(5), count)
		assert.Len(t, names, 5)
	})
}

func TestComponentFilterGet_Annotations(t *testing.T) {
	db := seedAnnotationsTestDB(t, false)

	compKinds := func(t *testing.T, annotations string) ([]string, int64) {
		t.Helper()
		defs, count, _, err := (&ComponentFilter{Annotations: annotations}).Get(db)
		require.NoError(t, err)
		kinds := make([]string, 0, len(defs))
		for _, e := range defs {
			kinds = append(kinds, e.(*component.ComponentDefinition).Component.Kind)
		}
		return kinds, count
	}

	t.Run("annotations=false returns all non-annotation components including NULL and omitted metadata", func(t *testing.T) {
		kinds, count := compKinds(t, "false")
		assert.Equal(t, int64(4), count)
		assert.ElementsMatch(t, []string{
			"CompNullMetadata",
			"CompOmittedIsAnnotation",
			"CompNullIsAnnotation",
			"CompFalseIsAnnotation",
		}, kinds)
	})

	t.Run("annotations=true returns only components with isAnnotation=true", func(t *testing.T) {
		kinds, count := compKinds(t, "true")
		assert.Equal(t, int64(1), count)
		assert.ElementsMatch(t, []string{"CompTrueIsAnnotation"}, kinds)
	})

	t.Run("annotations empty returns all components", func(t *testing.T) {
		kinds, count := compKinds(t, "")
		assert.Equal(t, int64(5), count)
		assert.Len(t, kinds, 5)
	})

	t.Run("annotations unrecognized value returns all components", func(t *testing.T) {
		kinds, count := compKinds(t, "all")
		assert.Equal(t, int64(5), count)
		assert.Len(t, kinds, 5)
	})
}

func TestAnnotationsFilter_InvalidOrEmptyMetadataJSON(t *testing.T) {
	db := seedAnnotationsTestDB(t, true)

	t.Run("ModelFilter annotations=false SQL includes invalid and empty metadata without SQLite error", func(t *testing.T) {
		var names []string
		err := db.Table("model_dbs").
			Where(annotationsWhereClause(db, "model_dbs", false)).
			Pluck("name", &names).Error
		require.NoError(t, err)
		assert.Len(t, names, 6)
		assert.Contains(t, names, "model-invalid-json")
		assert.Contains(t, names, "model-empty-metadata")
		assert.NotContains(t, names, "model-true-isAnnotation")

		// Full Get returns the corrupt row to GORM's serializer:json decoder
		// (matching unfiltered Get), not a SQLite "malformed JSON" error.
		_, _, _, getErr := (&ModelFilter{Annotations: "false"}).Get(db)
		require.Error(t, getErr)
		assert.NotContains(t, getErr.Error(), "malformed JSON")
	})

	t.Run("ModelFilter annotations=true ignores invalid and empty metadata rows", func(t *testing.T) {
		defs, count, _, err := (&ModelFilter{Annotations: "true"}).Get(db)
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
		require.Len(t, defs, 1)
		assert.Equal(t, "model-true-isAnnotation", defs[0].(*model.ModelDefinition).Name)
	})

	t.Run("ComponentFilter annotations=false SQL includes invalid and empty metadata without SQLite error", func(t *testing.T) {
		var displayNames []string
		err := db.Table("component_definition_dbs").
			Where(annotationsWhereClause(db, "component_definition_dbs", false)).
			Pluck("display_name", &displayNames).Error
		require.NoError(t, err)
		assert.Len(t, displayNames, 6)
		assert.Contains(t, displayNames, "CompInvalidJSON")
		assert.Contains(t, displayNames, "CompEmptyMetadata")
		assert.NotContains(t, displayNames, "CompTrueIsAnnotation")

		_, _, _, getErr := (&ComponentFilter{Annotations: "false"}).Get(db)
		require.Error(t, getErr)
		assert.NotContains(t, getErr.Error(), "malformed JSON")
	})

	t.Run("ComponentFilter annotations=true ignores invalid and empty metadata rows", func(t *testing.T) {
		defs, count, _, err := (&ComponentFilter{Annotations: "true"}).Get(db)
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
		require.Len(t, defs, 1)
		assert.Equal(t, "CompTrueIsAnnotation", defs[0].(*component.ComponentDefinition).Component.Kind)
	})

	t.Run("empty metadata bytes succeed end-to-end when annotations=false", func(t *testing.T) {
		cleanDB := seedAnnotationsTestDB(t, false)
		emptyBytes := ""
		mID, err := uuid.NewV4()
		require.NoError(t, err)
		var cat category.CategoryDefinition
		require.NoError(t, cleanDB.First(&cat).Error)
		var conn connection.Connection
		require.NoError(t, cleanDB.First(&conn).Error)
		require.NoError(t, cleanDB.Create(&model.ModelDefinition{
			ID:           mID,
			Name:         "model-empty-metadata",
			DisplayName:  "model-empty-metadata",
			CategoryId:   cat.ID,
			RegistrantId: conn.ID,
			Status:       model.Enabled,
			Model:        model.Model{Version: "1.0.0"},
		}).Error)
		require.NoError(t, cleanDB.Exec("UPDATE model_dbs SET metadata = CAST(? AS BLOB) WHERE id = ?", emptyBytes, mID).Error)
		regID, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, cleanDB.Create(&registry.Registry{
			ID:           regID,
			RegistrantID: conn.ID,
			Entity:       mID,
			Type:         "model",
		}).Error)

		defs, count, _, err := (&ModelFilter{Annotations: "false"}).Get(cleanDB)
		require.NoError(t, err)
		assert.Equal(t, int64(5), count)
		names := make([]string, 0, len(defs))
		for _, e := range defs {
			names = append(names, e.(*model.ModelDefinition).Name)
		}
		assert.Contains(t, names, "model-empty-metadata")

		var parentModel model.ModelDefinition
		require.NoError(t, cleanDB.First(&parentModel, "name = ?", "model-nil-metadata").Error)
		cID, err := uuid.NewV4()
		require.NoError(t, err)
		enabled := component.Enabled
		require.NoError(t, cleanDB.Create(&component.ComponentDefinition{
			ID:          cID,
			DisplayName: "CompEmptyMetadata",
			ModelID:     &parentModel.ID,
			Status:      &enabled,
			Component: component.Component{
				Kind:    "CompEmptyMetadata",
				Version: "v1",
			},
		}).Error)
		require.NoError(t, cleanDB.Exec("UPDATE component_definition_dbs SET metadata = CAST(? AS BLOB) WHERE id = ?", emptyBytes, cID).Error)

		compDefs, compCount, _, err := (&ComponentFilter{Annotations: "false"}).Get(cleanDB)
		require.NoError(t, err)
		assert.Equal(t, int64(5), compCount)
		kinds := make([]string, 0, len(compDefs))
		for _, e := range compDefs {
			kinds = append(kinds, e.(*component.ComponentDefinition).Component.Kind)
		}
		assert.Contains(t, kinds, "CompEmptyMetadata")
	})
}

func TestAnnotationsFilter_NonBooleanExactPartition(t *testing.T) {
	db := seedAnnotationsTestDB(t, false)

	var cat category.CategoryDefinition
	require.NoError(t, db.First(&cat).Error)
	var conn connection.Connection
	require.NoError(t, db.First(&conn).Error)

	nonBoolCases := []struct {
		name string
		raw  string
	}{
		{name: "model-str-true", raw: `{"isAnnotation":"true"}`},
		{name: "model-int-1", raw: `{"isAnnotation":1}`},
		{name: "model-int-2", raw: `{"isAnnotation":2}`},
		{name: "model-obj", raw: `{"isAnnotation":{}}`},
	}

	allExpected := []string{
		"model-nil-metadata",
		"model-omitted-isAnnotation",
		"model-null-isAnnotation",
		"model-false-isAnnotation",
		"model-true-isAnnotation",
	}
	for _, tc := range nonBoolCases {
		mID, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, db.Create(&model.ModelDefinition{
			ID:           mID,
			Name:         tc.name,
			DisplayName:  tc.name,
			CategoryId:   cat.ID,
			RegistrantId: conn.ID,
			Status:       model.Enabled,
			Model:        model.Model{Version: "1.0.0"},
		}).Error)
		require.NoError(t, db.Exec("UPDATE model_dbs SET metadata = CAST(? AS BLOB) WHERE id = ?", tc.raw, mID).Error)
		allExpected = append(allExpected, tc.name)
	}

	var trueNames []string
	require.NoError(t, db.Table("model_dbs").
		Where(annotationsWhereClause(db, "model_dbs", true)).
		Pluck("name", &trueNames).Error)
	assert.ElementsMatch(t, []string{"model-true-isAnnotation"}, trueNames)

	var falseNames []string
	require.NoError(t, db.Table("model_dbs").
		Where(annotationsWhereClause(db, "model_dbs", false)).
		Pluck("name", &falseNames).Error)
	assert.NotContains(t, falseNames, "model-true-isAnnotation")
	for _, tc := range nonBoolCases {
		assert.Contains(t, falseNames, tc.name)
	}

	union := append(append([]string{}, trueNames...), falseNames...)
	assert.ElementsMatch(t, allExpected, union)
	assert.Len(t, union, len(allExpected))
}

func TestAnnotationsFilter_PostgresSQLGeneration(t *testing.T) {
	gdb, err := gorm.Open(postgres.New(postgres.Config{
		DSN: "host=localhost user=test dbname=test sslmode=disable",
	}), &gorm.Config{
		DryRun:               true,
		DisableAutomaticPing: true,
	})
	require.NoError(t, err)

	var capturedSQL []string
	require.NoError(t, gdb.Callback().Query().After("gorm:query").Register("test:capture_pg_query", func(tx *gorm.DB) {
		capturedSQL = append(capturedSQL, tx.Statement.SQL.String())
	}))
	require.NoError(t, gdb.Callback().Row().After("gorm:row").Register("test:capture_pg_row", func(tx *gorm.DB) {
		capturedSQL = append(capturedSQL, tx.Statement.SQL.String())
	}))

	pgDB := &database.Handler{DB: gdb}

	t.Run("ModelFilter annotations=true generates Postgres CASE WHEN jsonb boolean comparison", func(t *testing.T) {
		capturedSQL = nil
		_, _, _, _ = (&ModelFilter{Annotations: "true"}).Get(pgDB)
		joined := strings.Join(capturedSQL, "\n")
		require.NotEmpty(t, joined)
		assert.Contains(t, joined, "CASE WHEN model_dbs.metadata IS NOT NULL AND octet_length(model_dbs.metadata) > 0 THEN (convert_from(model_dbs.metadata, 'UTF8')::jsonb->'isAnnotation') IS NOT DISTINCT FROM 'true'::jsonb ELSE false END")
		assert.NotContains(t, joined, "model_dbs.metadata->>'isAnnotation' = true")
	})

	t.Run("ModelFilter annotations=false generates Postgres CASE WHEN NULL-safe jsonb complement", func(t *testing.T) {
		capturedSQL = nil
		_, _, _, _ = (&ModelFilter{Annotations: "false"}).Get(pgDB)
		joined := strings.Join(capturedSQL, "\n")
		require.NotEmpty(t, joined)
		assert.Contains(t, joined, "CASE WHEN model_dbs.metadata IS NOT NULL AND octet_length(model_dbs.metadata) > 0 THEN (convert_from(model_dbs.metadata, 'UTF8')::jsonb->'isAnnotation') IS DISTINCT FROM 'true'::jsonb ELSE true END")
		assert.NotContains(t, joined, "model_dbs.metadata->>'isAnnotation' = false")
	})

	t.Run("ComponentFilter annotations=true generates Postgres CASE WHEN jsonb boolean comparison", func(t *testing.T) {
		capturedSQL = nil
		_, _, _, _ = (&ComponentFilter{Annotations: "true"}).Get(pgDB)
		joined := strings.Join(capturedSQL, "\n")
		require.NotEmpty(t, joined)
		assert.Contains(t, joined, "CASE WHEN component_definition_dbs.metadata IS NOT NULL AND octet_length(component_definition_dbs.metadata) > 0 THEN (convert_from(component_definition_dbs.metadata, 'UTF8')::jsonb->'isAnnotation') IS NOT DISTINCT FROM 'true'::jsonb ELSE false END")
		assert.NotContains(t, joined, "component_definition_dbs.metadata->>'isAnnotation' = true")
	})

	t.Run("ComponentFilter annotations=false generates Postgres CASE WHEN NULL-safe jsonb complement", func(t *testing.T) {
		capturedSQL = nil
		_, _, _, _ = (&ComponentFilter{Annotations: "false"}).Get(pgDB)
		joined := strings.Join(capturedSQL, "\n")
		require.NotEmpty(t, joined)
		assert.Contains(t, joined, "CASE WHEN component_definition_dbs.metadata IS NOT NULL AND octet_length(component_definition_dbs.metadata) > 0 THEN (convert_from(component_definition_dbs.metadata, 'UTF8')::jsonb->'isAnnotation') IS DISTINCT FROM 'true'::jsonb ELSE true END")
		assert.NotContains(t, joined, "component_definition_dbs.metadata->>'isAnnotation' = false")
	})
}
