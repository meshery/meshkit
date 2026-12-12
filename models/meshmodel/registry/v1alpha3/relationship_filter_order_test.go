package v1alpha3

import (
	"testing"

	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/stretchr/testify/require"
)

// Order values that must never reach the query as SQL: each one either
// changes query semantics, errors, or writes when interpolated into
// ORDER BY. With allow-list validation they all leave results unordered,
// as an empty order value does.
var maliciousRelationshipOrderValues = []string{
	"CASE WHEN (1=1) THEN 1 ELSE abs(-9223372036854775808) END",
	"CASE WHEN (1=0) THEN 1 ELSE abs(-9223372036854775808) END",
	"display_name; CREATE TABLE poc(x)",
	"display_name;--",
	"id DESC, (SELECT 1)",
}

func newRelationshipOrderTestDB(t *testing.T) database.Handler {
	t.Helper()
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	require.NoError(t, err)
	_, err = registry.NewRegistryManager(&db)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.DBClose() })
	return db
}

func seedRelationshipOrderTestData(t *testing.T, db *database.Handler) {
	t.Helper()
	categoryID := "00000000-0000-0000-0000-0000000000e1"
	modelID := "00000000-0000-0000-0000-0000000000e2"
	require.NoError(t, db.Table("category_dbs").Create(map[string]interface{}{
		"id": categoryID, "name": "test-category",
	}).Error)
	require.NoError(t, db.Table("model_dbs").Create(map[string]interface{}{
		"id": modelID, "name": "test-model", "display_name": "Test Model", "status": "enabled",
		"category_id": categoryID, "version": "1.0.0", "schema_version": "v1beta1",
	}).Error)
	for _, row := range []map[string]interface{}{
		{"id": "00000000-0000-0000-0000-0000000000e3", "kind": "zeta", "sub_type": "a", "type": "edge", "version": "1.0.0", "status": "enabled", "model_id": modelID},
		{"id": "00000000-0000-0000-0000-0000000000e4", "kind": "mu", "sub_type": "z", "type": "binding", "version": "2.0.0", "status": "enabled", "model_id": modelID},
		{"id": "00000000-0000-0000-0000-0000000000e5", "kind": "alpha", "sub_type": "m", "type": "edge", "version": "1.5.0", "status": "enabled", "model_id": modelID},
	} {
		require.NoError(t, db.Table("relationship_definition_dbs").Create(row).Error)
	}
}

func TestRelationshipFilterGet_OrderBy(t *testing.T) {
	db := newRelationshipOrderTestDB(t)
	seedRelationshipOrderTestData(t, &db)

	tests := []struct {
		name      string
		filter    RelationshipFilter
		wantKinds []string
	}{
		{"given kind ascending when getting then orders by kind", RelationshipFilter{OrderOn: "kind"}, []string{"alpha", "mu", "zeta"}},
		{"given kind descending when getting then reverses", RelationshipFilter{OrderOn: "kind", Sort: "desc"}, []string{"zeta", "mu", "alpha"}},
		{"given sub type ascending when getting then orders by sub_type", RelationshipFilter{OrderOn: "sub_type"}, []string{"a", "m", "z"}},
		{"given camelCase subType when getting then orders by sub_type", RelationshipFilter{OrderOn: "subType"}, []string{"a", "m", "z"}},
		{"given version ascending when getting then orders by version", RelationshipFilter{OrderOn: "version"}, []string{"1.0.0", "1.5.0", "2.0.0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defs, count, _, err := (&tt.filter).Get(&db)
			require.NoError(t, err)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			for i, want := range tt.wantKinds {
				got := defs[i].(*relationship.RelationshipDefinition)
				switch tt.filter.OrderOn {
				case "sub_type", "subType":
					require.Equal(t, want, got.SubType)
				case "version":
					require.Equal(t, want, string(got.Version))
				default:
					require.Equal(t, want, string(got.Kind))
				}
			}
		})
	}

	t.Run("given an order value carrying anything but a plain identifier then returns all rows without applying it", func(t *testing.T) {
		for _, orderOn := range maliciousRelationshipOrderValues {
			defs, count, _, err := (&RelationshipFilter{OrderOn: orderOn}).Get(&db)
			require.NoErrorf(t, err, "order %q must not error", orderOn)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			var pocCount int64
			require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'poc'").Scan(&pocCount).Error)
			require.Zero(t, pocCount, "order value must not create a table")
		}
	})
}
