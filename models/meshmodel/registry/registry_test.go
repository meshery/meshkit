package registry

import (
	"errors"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	meshkiterrors "github.com/meshery/meshkit/errors"
	models "github.com/meshery/meshkit/models/meshmodel/core/v1beta1"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1"
	"github.com/meshery/schemas/models/v1beta1/category"
	connectionv1beta1 "github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

func TestUpdateEntityStatusUpdatesModel(t *testing.T) {
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(t, err)

	rm, err := NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})

	hostID := uuid.Must(uuid.NewV4())

	modelDef := model.ModelDefinition{
		SchemaVersion: v1beta1.ModelSchemaVersion,
		Version:       "1.0.0",
		Name:          "test-model",
		DisplayName:   "Test Model",
		Status:        model.Enabled,
		Category: category.CategoryDefinition{
			Name: "test-category",
		},
		Model: model.Model{
			Version: "1.0.0",
		},
	}

	modelID, err := modelDef.Create(&db, hostID)
	require.NoError(t, err)

	err = rm.UpdateEntityStatus(modelID.String(), string(entity.Ignored), "models")
	require.NoError(t, err)

	var updated model.ModelDefinition
	err = db.First(&updated, "id = ?", modelID).Error
	require.NoError(t, err)
	assert.Equal(t, model.Ignored, updated.Status)
}

func TestUpdateEntityStatusReturnsErrorForInvalidUUID(t *testing.T) {
	rm := &RegistryManager{}

	err := rm.UpdateEntityStatus("not-a-uuid", string(entity.Ignored), "models")

	require.Error(t, err)
}

func TestUpdateEntityStatusUpdatesComponentsAndRelationships(t *testing.T) {
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(t, err)

	rm, err := NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})

	// Two of each, to see that only the row with the given ID changes.
	compEnabled, relEnabled := component.Enabled, relationship.Enabled
	var compIDs, relIDs [2]uuid.UUID
	for i := range compIDs {
		compIDs[i], relIDs[i] = uuid.Must(uuid.NewV4()), uuid.Must(uuid.NewV4())
		require.NoError(t, db.Omit(clause.Associations).Create(&component.ComponentDefinition{ID: compIDs[i], Status: &compEnabled}).Error)
		require.NoError(t, db.Omit(clause.Associations).Create(&relationship.RelationshipDefinition{ID: relIDs[i], Status: &relEnabled}).Error)
	}

	statusOf := func(table string, id uuid.UUID) (status string) {
		require.NoError(t, db.Table(table).Select("status").Where("id = ?", id).Scan(&status).Error)
		return status
	}

	for _, tt := range []struct {
		entityType, table string
		ids               [2]uuid.UUID
	}{
		{"components", component.ComponentDefinition{}.TableName(), compIDs},
		{"relationships", relationship.RelationshipDefinition{}.TableName(), relIDs},
	} {
		t.Run(tt.entityType, func(t *testing.T) {
			require.NoError(t, rm.UpdateEntityStatus(tt.ids[0].String(), string(entity.Ignored), tt.entityType))
			assert.Equal(t, "ignored", statusOf(tt.table, tt.ids[0]))
			assert.Equal(t, "enabled", statusOf(tt.table, tt.ids[1]))
		})
	}
}

func TestUpdateEntityStatusReturnsErrorWhenNothingMatches(t *testing.T) {
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(t, err)

	rm, err := NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})

	for _, entityType := range []string{"models", "components", "relationships"} {
		err := rm.UpdateEntityStatus(uuid.Must(uuid.NewV4()).String(), string(entity.Ignored), entityType)
		assert.Equal(t, entity.ErrUpdateEntityStatusCode, meshkiterrors.GetCode(err), entityType)
	}
}

func TestUpdateEntityStatusValidatesStatus(t *testing.T) {
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(t, err)

	rm, err := NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})

	id := uuid.Must(uuid.NewV4())
	require.NoError(t, db.Omit(clause.Associations).Create(&model.ModelDefinition{ID: id, Status: model.Enabled}).Error)
	require.NoError(t, db.Omit(clause.Associations).Create(&component.ComponentDefinition{ID: id}).Error)
	require.NoError(t, db.Omit(clause.Associations).Create(&relationship.RelationshipDefinition{ID: id}).Error)

	// Each type has its own set of statuses.
	for _, tt := range []struct {
		entityType, table string
		valid, invalid    []string
	}{
		{"models", model.ModelDefinition{}.TableName(), []string{"duplicate", "ignored", "enabled"}, []string{"ingored", "", "open", "pending"}},
		{"components", component.ComponentDefinition{}.TableName(), []string{"duplicate", "ignored", "open", "resolved", "enabled"}, []string{"ingored", "", "pending"}},
		{"relationships", relationship.RelationshipDefinition{}.TableName(), []string{"approved", "deleted", "ignored", "pending", "enabled"}, []string{"ingored", "", "duplicate", "open"}},
	} {
		t.Run(tt.entityType, func(t *testing.T) {
			for _, status := range tt.valid {
				assert.NoError(t, rm.UpdateEntityStatus(id.String(), status, tt.entityType), "status %q", status)
			}
			for _, status := range tt.invalid {
				err := rm.UpdateEntityStatus(id.String(), status, tt.entityType)
				assert.Equal(t, entity.ErrUpdateEntityStatusCode, meshkiterrors.GetCode(err), "status %q", status)
			}

			var stored string
			require.NoError(t, db.Table(tt.table).Select("status").Where("id = ?", id).Scan(&stored).Error)
			assert.Equal(t, "enabled", stored, "a rejected status must not be stored")
		})
	}
}

func TestUpdateEntityStatusReturnsErrorForUnsupportedType(t *testing.T) {
	rm := &RegistryManager{}

	for _, entityType := range []string{"policies", "connections", "bananas", ""} {
		err := rm.UpdateEntityStatus(uuid.Must(uuid.NewV4()).String(), string(entity.Ignored), entityType)
		assert.Equal(t, entity.ErrUpdateEntityStatusCode, meshkiterrors.GetCode(err), "entity type %q", entityType)
	}
}

func TestGetRegistrants_PaginationFilterAndPolicies(t *testing.T) {
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(t, err)

	rm, err := NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})
	require.NoError(t, db.AutoMigrate(&connectionv1beta1.Connection{}))

	// Seed two non-registrant connections whose kinds sort before the registrants,
	// so post-pagination filtering in Go would have returned an empty page 1.
	nonReg1 := connectionv1beta1.Connection{ID: uuid.Must(uuid.NewV4()), Kind: "aaa-cluster-1", Name: "cluster-1"}
	nonReg2 := connectionv1beta1.Connection{ID: uuid.Must(uuid.NewV4()), Kind: "aab-cluster-2", Name: "cluster-2"}
	regA := connectionv1beta1.Connection{ID: uuid.Must(uuid.NewV4()), Kind: "artifacthub", Name: "ah-1"}
	regB := connectionv1beta1.Connection{ID: uuid.Must(uuid.NewV4()), Kind: "github", Name: "gh-1"}
	for _, c := range []connectionv1beta1.Connection{nonReg1, nonReg2, regA, regB} {
		require.NoError(t, db.Create(&c).Error)
	}

	entries := []Registry{
		{ID: uuid.Must(uuid.NewV4()), RegistrantID: regA.ID, Entity: uuid.Must(uuid.NewV4()), Type: entity.Model},
		{ID: uuid.Must(uuid.NewV4()), RegistrantID: regA.ID, Entity: uuid.Must(uuid.NewV4()), Type: entity.ComponentDefinition},
		{ID: uuid.Must(uuid.NewV4()), RegistrantID: regA.ID, Entity: uuid.Must(uuid.NewV4()), Type: entity.RelationshipDefinition},
		{ID: uuid.Must(uuid.NewV4()), RegistrantID: regA.ID, Entity: uuid.Must(uuid.NewV4()), Type: entity.PolicyDefinition},
		{ID: uuid.Must(uuid.NewV4()), RegistrantID: regB.ID, Entity: uuid.Must(uuid.NewV4()), Type: entity.Model},
	}
	for _, entry := range entries {
		require.NoError(t, db.Create(&entry).Error)
	}

	// Page 1 with Limit 1 must return the first actual registrant (not non-registrants) and total=2.
	page1, total, err := rm.GetRegistrants(&models.HostFilter{Limit: 1, Offset: 0})
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)
	require.Len(t, page1, 1)
	assert.Equal(t, "artifacthub", page1[0].Kind)
	assert.Equal(t, int64(1), page1[0].Summary.Models)
	assert.Equal(t, int64(1), page1[0].Summary.Components)
	assert.Equal(t, int64(1), page1[0].Summary.Relationships)
	assert.Equal(t, int64(1), page1[0].Summary.Policies)

	// Filtering by DisplayName must update total count to match filtered registrants.
	filtered, filteredTotal, err := rm.GetRegistrants(&models.HostFilter{DisplayName: "git"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), filteredTotal)
	require.Len(t, filtered, 1)
	assert.Equal(t, "github", filtered[0].Kind)

	// Nil RegistryManager returns an error instead of panicking.
	var nilRM *RegistryManager
	_, _, err = nilRM.GetRegistrants(&models.HostFilter{})
	require.Error(t, err)
}

// A failed lookup by ID is not an unsupported host, so the two must not share a code.
func TestErrGetByIdHasItsOwnCode(t *testing.T) {
	cause := errors.New("record not found")
	assert.Equal(t, ErrGetByIdCode, meshkiterrors.GetCode(ErrGetById(cause, "some-id")))
	assert.Equal(t, ErrUnknownHostCode, meshkiterrors.GetCode(ErrUnknownHost(cause)))
	assert.NotEqual(t, ErrUnknownHostCode, ErrGetByIdCode)
}
