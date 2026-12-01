package v1beta1

import (
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	assert.Len(t, entities, 2)
	assert.Equal(t, int64(2), total)
	assert.Equal(t, 2, unique)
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
