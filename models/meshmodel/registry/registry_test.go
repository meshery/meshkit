package registry

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	meshkiterrors "github.com/meshery/meshkit/errors"
	models "github.com/meshery/meshkit/models/meshmodel/core/v1beta1"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	"github.com/meshery/schemas/models/v1beta1"
	"github.com/meshery/schemas/models/v1beta1/category"
	connectionv1beta1 "github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestRegisterEntityRollsBackWhenRegistryInsertFails(t *testing.T) {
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

	// Force the final registry insertion to fail.
	err = db.Exec(`
        CREATE TRIGGER fail_registry_insert
        BEFORE INSERT ON registries
        BEGIN
            SELECT RAISE(ABORT, 'forced registry insertion failure');
        END;
    `).Error
	require.NoError(t, err)

	host := connectionv1beta3.Connection{
		Name:           "transaction-test-host",
		Kind:           "transaction-test",
		ConnectionType: "test",
	}

	modelDef := model.ModelDefinition{
		SchemaVersion: v1beta1.ModelSchemaVersion,
		Version:       "1.0.0",
		Name:          "transaction-test-model",
		DisplayName:   "Transaction Test Model",
		Status:        model.Enabled,
		Category: category.CategoryDefinition{
			Name: "transaction-test-category",
		},
		Model: model.Model{
			Version: "1.0.0",
		},
	}

	registrantFailed, entityFailed, err := rm.RegisterEntity(host, &modelDef)

	require.Error(t, err)
	assert.False(t, registrantFailed)
	assert.False(t, entityFailed)

	var registrantCount int64
	require.NoError(t, db.Model(&connectionv1beta1.Connection{}).Count(&registrantCount).Error)
	assert.Zero(t, registrantCount, "registrant should be rolled back")

	var modelCount int64
	require.NoError(t, db.Model(&model.ModelDefinition{}).Count(&modelCount).Error)
	assert.Zero(t, modelCount, "model should be rolled back")

	var categoryCount int64
	require.NoError(t, db.Model(&category.CategoryDefinition{}).Count(&categoryCount).Error)
	assert.Zero(t, categoryCount, "category should be rolled back")

	var registryCount int64
	require.NoError(t, db.Model(&Registry{}).Count(&registryCount).Error)
	assert.Zero(t, registryCount, "registry should not contain a row")
}

func TestRegisterEntityCreatesAllRecordsSuccessfully(t *testing.T) {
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

	host := connectionv1beta3.Connection{
		Name:           "success-test-host",
		Kind:           "success-test",
		ConnectionType: "test",
	}

	modelDef := model.ModelDefinition{
		SchemaVersion: v1beta1.ModelSchemaVersion,
		Version:       "1.0.0",
		Name:          "success-test-model",
		DisplayName:   "Success Test Model",
		Status:        model.Enabled,
		Category: category.CategoryDefinition{
			Name: "success-test-category",
		},
		Model: model.Model{
			Version: "1.0.0",
		},
	}

	registrantFailed, entityFailed, err := rm.RegisterEntity(host, &modelDef)

	require.NoError(t, err)
	assert.False(t, registrantFailed)
	assert.False(t, entityFailed)

	var registrantCount int64
	require.NoError(t, db.Model(&connectionv1beta1.Connection{}).Count(&registrantCount).Error)
	assert.Equal(t, int64(1), registrantCount)

	var modelCount int64
	require.NoError(t, db.Model(&model.ModelDefinition{}).Count(&modelCount).Error)
	assert.Equal(t, int64(1), modelCount)

	var categoryCount int64
	require.NoError(t, db.Model(&category.CategoryDefinition{}).Count(&categoryCount).Error)
	assert.Equal(t, int64(1), categoryCount)

	var registryCount int64
	require.NoError(t, db.Model(&Registry{}).Count(&registryCount).Error)
	assert.Equal(t, int64(1), registryCount)
}

func TestRegisterEntityPreservesExistingRegistrantOnRollback(t *testing.T) {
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

	host := connectionv1beta3.Connection{
		ID:             uuid.Must(uuid.NewV4()),
		Name:           "existing-registrant",
		Kind:           "existing-test",
		ConnectionType: "test",
	}
	existingRegistrant := RegistrantHostToV1beta1(host)
	hostID, err := existingRegistrant.GenerateID()
	require.NoError(t, err)
	existingRegistrant.ID = hostID
	require.NoError(t, db.Create(&existingRegistrant).Error)

	require.NoError(t, db.Exec(`
                CREATE TRIGGER fail_registry_insert
                BEFORE INSERT ON registries
                BEGIN
                    SELECT RAISE(ABORT, 'forced registry insertion failure');
                END;
        `).Error)

	modelDef := model.ModelDefinition{
		SchemaVersion: v1beta1.ModelSchemaVersion,
		Version:       "1.0.0",
		Name:          "existing-registrant-model",
		DisplayName:   "Existing Registrant Model",
		Status:        model.Enabled,
		Category: category.CategoryDefinition{
			Name: "existing-registrant-category",
		},
		Model: model.Model{
			Version: "1.0.0",
		},
	}

	registrantFailed, entityFailed, err := rm.RegisterEntity(host, &modelDef)

	require.Error(t, err)
	assert.False(t, registrantFailed)
	assert.False(t, entityFailed)

	var registrantCount int64
	require.NoError(t, db.Model(&connectionv1beta1.Connection{}).
		Where("id = ?", hostID).Count(&registrantCount).Error)
	assert.Equal(t, int64(1), registrantCount, "existing registrant must survive rollback")

	var modelCount int64
	require.NoError(t, db.Model(&model.ModelDefinition{}).Count(&modelCount).Error)
	assert.Zero(t, modelCount)

	var categoryCount int64
	require.NoError(t, db.Model(&category.CategoryDefinition{}).Count(&categoryCount).Error)
	assert.Zero(t, categoryCount)

	var registryCount int64
	require.NoError(t, db.Model(&Registry{}).Count(&registryCount).Error)
	assert.Zero(t, registryCount)
}

func TestRegisterEntityRollsBackRegistrantWhenEntityCreationFails(t *testing.T) {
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

	require.NoError(t, db.Exec(`
                CREATE TRIGGER fail_model_insert
                BEFORE INSERT ON model_dbs
                BEGIN
                    SELECT RAISE(ABORT, 'forced model insertion failure');
                END;
        `).Error)

	host := connectionv1beta3.Connection{
		Name:           "entity-failure-host",
		Kind:           "entity-failure-test",
		ConnectionType: "test",
	}

	modelDef := model.ModelDefinition{
		SchemaVersion: v1beta1.ModelSchemaVersion,
		Version:       "1.0.0",
		Name:          "entity-failure-model",
		DisplayName:   "Entity Failure Model",
		Status:        model.Enabled,
		Category: category.CategoryDefinition{
			Name: "entity-failure-category",
		},
		Model: model.Model{
			Version: "1.0.0",
		},
	}

	registrantFailed, entityFailed, err := rm.RegisterEntity(host, &modelDef)

	require.Error(t, err)
	assert.False(t, registrantFailed)
	assert.True(t, entityFailed)

	var registrantCount int64
	require.NoError(t, db.Model(&connectionv1beta1.Connection{}).Count(&registrantCount).Error)
	assert.Zero(t, registrantCount, "new registrant should be rolled back")

	var modelCount int64
	require.NoError(t, db.Model(&model.ModelDefinition{}).Count(&modelCount).Error)
	assert.Zero(t, modelCount)

	var categoryCount int64
	require.NoError(t, db.Model(&category.CategoryDefinition{}).Count(&categoryCount).Error)
	assert.Zero(t, categoryCount)

	var registryCount int64
	require.NoError(t, db.Model(&Registry{}).Count(&registryCount).Error)
	assert.Zero(t, registryCount)
}

func TestRegisterEntityConcurrentCalls(t *testing.T) {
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

	const workers = 8

	start := make(chan struct{})
	results := make(chan error, workers)

	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			<-start

			host := connectionv1beta3.Connection{
				Name:           fmt.Sprintf("concurrent-host-%d", i),
				Kind:           fmt.Sprintf("concurrent-kind-%d", i),
				ConnectionType: "test",
			}

			modelDef := model.ModelDefinition{
				SchemaVersion: v1beta1.ModelSchemaVersion,
				Version:       "1.0.0",
				Name:          fmt.Sprintf("concurrent-model-%d", i),
				DisplayName:   fmt.Sprintf("Concurrent Model %d", i),
				Status:        model.Enabled,
				Category: category.CategoryDefinition{
					Name: category.CategoryDefinitionName(fmt.Sprintf("concurrent-category-%d", i)),
				},
				Model: model.Model{
					Version: "1.0.0",
				},
			}

			registrantFailed, entityFailed, err := rm.RegisterEntity(host, &modelDef)

			if err != nil {
				results <- fmt.Errorf("worker %d: %w", i, err)
				return
			}

			if registrantFailed || entityFailed {
				results <- fmt.Errorf(
					"worker %d: registrantFailed=%v, entityFailed=%v",
					i, registrantFailed, entityFailed,
				)
				return
			}

			results <- nil
		}(i)
	}

	close(start)
	wg.Wait()
	close(results)

	for err := range results {
		require.NoError(t, err)
	}

	var registrantCount int64
	require.NoError(t, db.Model(&connectionv1beta1.Connection{}).Count(&registrantCount).Error)
	assert.Equal(t, int64(workers), registrantCount)

	var modelCount int64
	require.NoError(t, db.Model(&model.ModelDefinition{}).Count(&modelCount).Error)
	assert.Equal(t, int64(workers), modelCount)

	var categoryCount int64
	require.NoError(t, db.Model(&category.CategoryDefinition{}).Count(&categoryCount).Error)
	assert.Equal(t, int64(workers), categoryCount)

	var registryCount int64
	require.NoError(t, db.Model(&Registry{}).Count(&registryCount).Error)
	assert.Equal(t, int64(workers), registryCount)
}


func TestNewRegistryManagerDeduplicatesExistingRegistryRows(t *testing.T) {
	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: ":memory:",
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.DBClose()) })

	registrantID := uuid.Must(uuid.NewV4())
	entityID := uuid.Must(uuid.NewV4())
	firstID := uuid.Must(uuid.NewV4())
	secondID := uuid.Must(uuid.NewV4())

	require.NoError(t, db.Exec(`
		CREATE TABLE registries (
			id text PRIMARY KEY,
			registrant_id text NOT NULL,
			entity text NOT NULL,
			type text NOT NULL,
			created_at datetime,
			updated_at datetime
		)
	`).Error)
	require.NoError(t, db.Exec(`
		INSERT INTO registries (id, registrant_id, entity, type, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?), (?, ?, ?, ?, ?, ?)
	`,
		firstID.String(), registrantID.String(), entityID.String(), string(entity.Model), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z",
		secondID.String(), registrantID.String(), entityID.String(), string(entity.Model), "2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z",
	).Error)

	rm, err := NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(rm.Cleanup)

	var rows []Registry
	require.NoError(t, db.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, firstID, rows[0].ID)
	assert.True(t, db.Migrator().HasIndex(&Registry{}, "idx_registry_entity"))
}
