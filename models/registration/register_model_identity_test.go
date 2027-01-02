package registration

import (
	"testing"

	"github.com/meshery/meshkit/database"
	meshmodel "github.com/meshery/meshkit/models/meshmodel/registry"
	regv1alpha3 "github.com/meshery/meshkit/models/meshmodel/registry/v1alpha3"
	regv1beta1 "github.com/meshery/meshkit/models/meshmodel/registry/v1beta1"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func identityTestPackage() PackagingUnit {
	enabled := component.Enabled
	return PackagingUnit{
		Model: model.ModelDefinition{
			SchemaVersion: v1beta1.ModelSchemaVersion,
			Version:       "v1.0.0",
			Name:          "identity-test",
			DisplayName:   "Identity Test",
			Status:        model.Enabled,
			Registrant: connection.Connection{
				Kind: "github",
				Type: "registry",
				Name: "github",
			},
			Category: category.CategoryDefinition{Name: "Uncategorized"},
			Model:    model.Model{Version: "v1.2.3"},
		},
		Components: []component.ComponentDefinition{
			{
				SchemaVersion: v1beta3.ComponentSchemaVersion,
				Version:       "v1.0.0",
				DisplayName:   "Widget",
				Status:        &enabled,
				Component: component.Component{
					Kind:    "Widget",
					Version: "v1",
					Schema:  `{"type":"object"}`,
				},
			},
		},
	}
}

// Components embed a v1beta2 model while the model itself is registered as
// v1beta1. Both must resolve to the same model_dbs row: registering a package,
// and registering it again, leaves exactly one model, and every component
// points at it. (Component IDs are random, so a second registration adds a
// second component row; that is the component construct's own behavior.) The
// component filter then serves that model, converted to v1beta2.
func TestRegisterStoresOneModelRowForModelAndComponents(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	rm, err := meshmodel.NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})

	errStore := &recordingErrStore{}
	rh := NewRegistrationHelper(t.TempDir(), rm, errStore)
	rh.register(identityTestPackage())
	rh.register(identityTestPackage())
	require.Empty(t, errStore.errs)

	var models []model.ModelDefinition
	require.NoError(t, db.Find(&models).Error)
	require.Len(t, models, 1, "the v1beta2 model embedded in components must not create a second model row")

	var comps []component.ComponentDefinition
	require.NoError(t, db.Find(&comps).Error)
	require.Len(t, comps, 2)
	for _, c := range comps {
		require.NotNil(t, c.ModelID)
		assert.Equal(t, models[0].ID, *c.ModelID)
	}

	got, _, _, err := (&regv1beta1.ComponentFilter{Name: "Widget"}).Get(&db)
	require.NoError(t, err)
	require.NotEmpty(t, got)
	cd, ok := got[0].(*component.ComponentDefinition)
	require.True(t, ok)
	require.NotNil(t, cd.Model)
	assert.Equal(t, models[0].ID, cd.Model.ID)
	assert.Equal(t, "identity-test", cd.Model.Name)
	assert.Equal(t, v1beta3.ModelSchemaVersion, string(cd.Model.SchemaVersion))
	assert.Equal(t, "github", cd.Model.Registrant.Kind)
}

// Registering a package whose model is already in the registry reuses the stored
// model, so the package's relationships must be linked to that model. The
// relationship filter joins on the link and drops a relationship without one.
func TestRegisterLinksRelationshipsToAlreadyRegisteredModel(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	rm, err := meshmodel.NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() {
		rm.Cleanup()
		assert.NoError(t, db.DBClose())
	})

	errStore := &recordingErrStore{}
	rh := NewRegistrationHelper(t.TempDir(), rm, errStore)
	rh.register(identityTestPackage())

	pkg := identityTestPackage()
	pkg.Relationships = []relationship.RelationshipDefinition{{
		Kind:             relationship.Edge,
		RelationshipType: "non-binding",
		SubType:          "network",
	}}
	rh.register(pkg)
	require.Empty(t, errStore.errs)

	var models []model.ModelDefinition
	require.NoError(t, db.Find(&models).Error)
	require.Len(t, models, 1)

	got, _, _, err := (&regv1alpha3.RelationshipFilter{ModelName: "identity-test"}).Get(&db)
	require.NoError(t, err)
	require.Len(t, got, 1, "the relationship must be found through its model")
	rel, ok := got[0].(*relationship.RelationshipDefinition)
	require.True(t, ok)
	require.NotNil(t, rel.ModelId)
	assert.Equal(t, models[0].ID, *rel.ModelId)

	require.Len(t, rh.PkgUnits, 2)
	assert.Equal(t, models[0].ID, rh.PkgUnits[1].Model.ID)
}
