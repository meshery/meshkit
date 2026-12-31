package v1beta1

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCategoryFilter_Get_ReturnsCategoriesAndCounts(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&category.CategoryDefinition{}))

	for _, name := range []string{"Observability and Analysis", "Cloud Native Network"} {
		id, err := uuid.NewV4()
		require.NoError(t, err)
		require.NoError(t, db.Create(&category.CategoryDefinition{ID: id, Name: category.CategoryDefinitionName(name)}).Error)
	}

	cf := CategoryFilter{OrderOn: "name"}
	entities, total, unique, err := cf.Get(&db)
	require.NoError(t, err)
	require.Len(t, entities, 2)
	assert.Equal(t, int64(2), total)
	assert.Equal(t, 2, unique)

	first, ok := entities[0].(*category.CategoryDefinition)
	require.True(t, ok)
	second, ok := entities[1].(*category.CategoryDefinition)
	require.True(t, ok)
	assert.Equal(t, category.CategoryDefinitionName("Cloud Native Network"), first.Name)
	assert.Equal(t, category.CategoryDefinitionName("Observability and Analysis"), second.Name)
}

func TestCategoryFilter_Get_PropagatesDBError(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&category.CategoryDefinition{}))

	cf := CategoryFilter{
		OrderOn: "non_existent_column_for_testing",
	}

	entities, total, count, err := cf.Get(&db)
	assert.Error(t, err, "Expected database query error to be propagated")
	assert.Nil(t, entities)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, count)
}

func TestCategoryFilter_Get_PropagatesCountError(t *testing.T) {
	for _, tt := range []struct {
		name      string
		failOnNth int32
		limit     int
	}{
		{name: "first count query fails", failOnNth: 1},
		{name: "second count query fails when count is zero", failOnNth: 2, limit: 10},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
			require.NoError(t, err)
			require.NoError(t, db.AutoMigrate(&category.CategoryDefinition{}))

			wantErr := errors.New(tt.name)
			var countCalls atomic.Int32
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_category_count", func(tx *gorm.DB) {
				if _, ok := tx.Statement.Dest.(*int64); ok {
					if countCalls.Add(1) == tt.failOnNth {
						tx.AddError(wantErr)
					}
				}
			}))

			cf := CategoryFilter{Limit: tt.limit}
			entities, total, count, err := cf.Get(&db)
			require.ErrorIs(t, err, wantErr)
			assert.Nil(t, entities)
			assert.Equal(t, int64(0), total)
			assert.Equal(t, 0, count)
		})
	}
}

func TestCategoryFilter_Create_MissingOrNonStringName(t *testing.T) {
	cf := &CategoryFilter{}
	cf.Create(map[string]interface{}{})
	assert.Equal(t, "", string(cf.Name))
	cf.Create(map[string]interface{}{"name": 42})
	assert.Equal(t, "", string(cf.Name))
	cf.Create(map[string]interface{}{"name": "Observability"})
	assert.Equal(t, category.CategoryDefinitionName("Observability"), cf.Name)
}

func TestCategoryFilter_Create_ClearsStaleName(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{name: "missing name clears stale name", input: map[string]interface{}{}, want: ""},
		{name: "non-string name clears stale name", input: map[string]interface{}{"name": 42}, want: ""},
		{name: "nil map clears stale name", input: nil, want: ""},
		{name: "valid name replaces stale name", input: map[string]interface{}{"name": "Observability"}, want: "Observability"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cf := &CategoryFilter{Name: "Stale"}
			cf.Create(tt.input)
			assert.Equal(t, tt.want, string(cf.Name))
		})
	}
}
