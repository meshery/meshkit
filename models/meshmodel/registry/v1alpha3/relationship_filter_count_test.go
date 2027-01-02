package v1alpha3

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/database"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRelationshipFilter_Get_PropagatesCountError(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.DBClose()) })
	require.NoError(t, db.AutoMigrate(
		&category.CategoryDefinition{},
		&model.ModelDefinition{},
		&relationship.RelationshipDefinition{},
	))

	wantErr := errors.New("relationship count failed")
	var countCalls atomic.Int32
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_relationship_count", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*int64); ok {
			if countCalls.Add(1) == 1 {
				_ = tx.AddError(wantErr)
			}
		}
	}))

	rf := RelationshipFilter{Limit: 10}
	entities, total, unique, err := rf.Get(&db)
	require.ErrorIs(t, err, wantErr)
	assert.Nil(t, entities)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, unique)
	assert.Equal(t, int32(1), countCalls.Load())
}
