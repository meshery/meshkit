package v1beta1

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/database"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestConnectionFilter_Get_PropagatesCountError(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.DBClose()) })
	require.NoError(t, db.AutoMigrate(&connectionv1beta3.ConnectionDefinition{}))

	wantErr := errors.New("connection count failed")
	var countCalls atomic.Int32
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_connection_count", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*int64); ok {
			if countCalls.Add(1) == 1 {
				_ = tx.AddError(wantErr)
			}
		}
	}))

	cf := ConnectionFilter{Limit: 10}
	entities, total, unique, err := cf.Get(&db)
	require.ErrorIs(t, err, wantErr)
	assert.Nil(t, entities)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, unique)
	assert.Equal(t, int32(1), countCalls.Load())
}
