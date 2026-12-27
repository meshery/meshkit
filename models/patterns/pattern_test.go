package patterns

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	component "github.com/meshery/schemas/models/v1beta2/component"
	registrycomponent "github.com/meshery/schemas/models/v1beta3/component"
	pattern "github.com/meshery/schemas/models/v1beta3/design"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func widgetSchema(modelVersion string) string {
	return `{"title":"Widget from ` + modelVersion + `"}`
}

// newWidgetRegistry registers the same component (kind and apiVersion) under
// each of the given versions of one model, in the given order. It also returns
// the registry's database so tests can make lookups fail.
func newWidgetRegistry(t *testing.T, modelVersions []string) (*registry.RegistryManager, *database.Handler) {
	t.Helper()

	db, err := database.New(database.Options{
		Engine:   database.SQLITE,
		Filename: filepath.Join(t.TempDir(), "registry.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.DBClose() })

	rm, err := registry.NewRegistryManager(&db)
	require.NoError(t, err)

	for _, version := range modelVersions {
		m := model.ModelDefinition{
			Name:        "demo",
			DisplayName: "Demo",
			Version:     "v1.0.0",
			Status:      model.ModelDefinitionStatus("enabled"),
			Model:       model.Model{Version: version},
			Category:    category.CategoryDefinition{Name: "Test"},
			Registrant: connection.Connection{
				Name:   "github",
				Kind:   "github",
				Type:   "registry",
				Status: connection.ConnectionStatusRegistered,
			},
		}
		host := registry.RegistrantHostToV1beta3(m.Registrant)
		_, _, err := rm.RegisterEntity(host, &m)
		require.NoError(t, err)

		status := registrycomponent.ComponentDefinitionStatus("enabled")
		_, _, err = rm.RegisterEntity(host, &registrycomponent.ComponentDefinition{
			DisplayName: "Widget",
			Version:     "v1.0.0",
			Status:      &status,
			Model:       registry.ModelDefinitionToV1beta2(m),
			Component: registrycomponent.Component{
				Kind:    "Widget",
				Version: "demo.io/v1",
				Schema:  widgetSchema(version),
			},
		})
		require.NoError(t, err)
	}
	return rm, &db
}

func TestHydratePatternModelVersion(t *testing.T) {
	registered := []string{"v1.0.0", "v2.0.0"}

	orders := map[string][]string{
		"older registered first": {"v1.0.0", "v2.0.0"},
		"newer registered first": {"v2.0.0", "v1.0.0"},
	}
	tests := map[string]struct {
		pinned string
		// want is empty when any registered version is acceptable.
		want string
	}{
		"pinned to v1.0.0":                  {pinned: "v1.0.0", want: "v1.0.0"},
		"pinned to v2.0.0":                  {pinned: "v2.0.0", want: "v2.0.0"},
		"pinned to an unregistered version": {pinned: "v9.9.9"},
		"no model version":                  {pinned: ""},
	}

	for orderName, order := range orders {
		t.Run(orderName, func(t *testing.T) {
			rm, _ := newWidgetRegistry(t, order)

			for name, tt := range tests {
				t.Run(name, func(t *testing.T) {
					comp := &component.ComponentDefinition{
						DisplayName: "my-widget",
						Component:   component.Component{Kind: "Widget", Version: "demo.io/v1"},
						ModelReference: model.ModelReference{
							Name:  "demo",
							Model: model.Model{Version: tt.pinned},
						},
					}
					design := &pattern.PatternFile{Components: []*component.ComponentDefinition{comp}}

					require.Empty(t, HydratePattern(design, rm))
					require.NotNil(t, comp.Model)

					got := comp.Model.Model.Version
					if tt.want == "" {
						assert.Contains(t, registered, got)
					} else {
						assert.Equal(t, tt.want, got)
					}
					// The schema must come from the same version as the model.
					assert.Equal(t, widgetSchema(got), comp.Component.Schema)

					// Dehydrating writes the hydrated version into the saved reference.
					DehydratePattern(design)
					assert.Equal(t, got, comp.ModelReference.Model.Version)
				})
			}
		})
	}
}

func TestHydratePatternLookupError(t *testing.T) {
	tests := map[string]struct {
		pinned string
		// failPinned selects which lookup fails: the one restricted to the
		// pinned version, or the unrestricted fallback.
		failPinned bool
	}{
		"pinned lookup fails":   {pinned: "v1.0.0", failPinned: true},
		"fallback lookup fails": {pinned: "v9.9.9", failPinned: false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rm, db := newWidgetRegistry(t, []string{"v1.0.0", "v2.0.0"})

			errLookup := errors.New("database is locked")
			err := db.Callback().Query().After("gorm:query").Register("test:fail_lookup", func(tx *gorm.DB) {
				if slices.Contains(tx.Statement.Vars, any(tt.pinned)) == tt.failPinned {
					_ = tx.AddError(errLookup)
				}
			})
			require.NoError(t, err)

			comp := &component.ComponentDefinition{
				Component: component.Component{Kind: "Widget", Version: "demo.io/v1"},
				ModelReference: model.ModelReference{
					Name:  "demo",
					Model: model.Model{Version: tt.pinned},
				},
			}
			design := &pattern.PatternFile{Components: []*component.ComponentDefinition{comp}}

			errs := HydratePattern(design, rm)
			require.Len(t, errs, 1)
			assert.ErrorIs(t, errs[0], errLookup)
			assert.ErrorContains(t, errs[0], "Widget:demo.io/v1")

			// No other version is substituted, so the saved reference is unchanged.
			assert.Nil(t, comp.Model)
			DehydratePattern(design)
			assert.Equal(t, tt.pinned, comp.ModelReference.Model.Version)
		})
	}
}
