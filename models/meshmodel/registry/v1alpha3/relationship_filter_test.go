package v1alpha3

import (
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

func TestRelationshipFilterUsesTheStatusOfTheRelationship(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.DBClose()) })
	require.NoError(t, db.AutoMigrate(&category.CategoryDefinition{}, &model.ModelDefinition{}, &relationship.RelationshipDefinition{}))

	categoryID := uuid.Must(uuid.NewV4())
	require.NoError(t, db.Create(&category.CategoryDefinition{ID: categoryID, Name: "test"}).Error)

	// The sub type names the row in the results.
	add := func(modelID uuid.UUID, subType string, status *relationship.RelationshipDefinitionStatus) {
		require.NoError(t, db.Omit(clause.Associations).Create(&relationship.RelationshipDefinition{
			ID: uuid.Must(uuid.NewV4()), ModelId: &modelID, SubType: subType, Status: status,
		}).Error)
	}
	for _, modelStatus := range []model.ModelDefinitionStatus{model.Enabled, model.Ignored} {
		modelID := uuid.Must(uuid.NewV4())
		require.NoError(t, db.Omit(clause.Associations).Create(&model.ModelDefinition{
			ID: modelID, Name: string(modelStatus), Status: modelStatus, CategoryId: categoryID,
		}).Error)
		prefix := string(modelStatus) + " model, "
		add(modelID, prefix+"no status", nil)
		for _, status := range []relationship.RelationshipDefinitionStatus{
			"", relationship.Enabled, relationship.Approved, relationship.Ignored, relationship.Pending, relationship.Deleted,
			// Not in the schema, but azure-documentdb v2.14.0 ships a relationship with this status.
			"disabled",
		} {
			add(modelID, prefix+"status "+string(status), &status)
		}
	}

	enabled := []string{"enabled model, no status", "enabled model, status ", "enabled model, status enabled", "enabled model, status approved"}
	for _, tt := range []struct {
		status string
		want   []string
	}{
		{"", enabled},
		{"enabled", enabled},
		{"approved", []string{"enabled model, status approved"}},
		{"ignored", []string{"enabled model, status ignored"}},
		{"pending", []string{"enabled model, status pending"}},
		{"deleted", []string{"enabled model, status deleted"}},
		{"disabled", []string{"enabled model, status disabled"}},
		{"unknown", []string{}},
	} {
		t.Run("status "+tt.status, func(t *testing.T) {
			entities, count, _, err := (&RelationshipFilter{Status: tt.status}).Get(&db)
			require.NoError(t, err)
			got := make([]string, 0, len(entities))
			for _, e := range entities {
				got = append(got, e.(*relationship.RelationshipDefinition).SubType)
			}
			assert.ElementsMatch(t, tt.want, got)
			assert.EqualValues(t, len(tt.want), count)
		})
	}
}
