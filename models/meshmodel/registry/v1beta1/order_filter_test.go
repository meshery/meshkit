package v1beta1

import (
	"testing"
	"time"

	"github.com/meshery/meshkit/database"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
	"github.com/stretchr/testify/require"
)

// Order values that must never reach the query as SQL: each one either
// changes query semantics, errors, or writes when interpolated into
// ORDER BY. With allow-list validation they all fall back to the filter's
// default ordering.
var maliciousOrderValues = []string{
	"CASE WHEN (1=1) THEN 1 ELSE abs(-9223372036854775808) END",
	"CASE WHEN (1=0) THEN 1 ELSE abs(-9223372036854775808) END",
	"display_name; CREATE TABLE poc(x)",
	"display_name;--",
	"id DESC, (SELECT 1)",
}

func assertNoPocTable(t *testing.T, db *database.Handler) {
	t.Helper()
	var count int64
	require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'poc'").Scan(&count).Error)
	require.Zero(t, count, "order value must not create a table")
}

func seedOrderTestCategory(t *testing.T, db *database.Handler, id, name string) {
	t.Helper()
	require.NoError(t, db.Table("category_dbs").Create(map[string]interface{}{
		"id": id, "name": name,
	}).Error)
}

func seedOrderTestConnection(t *testing.T, db *database.Handler, id, name, kind string) {
	t.Helper()
	require.NoError(t, db.Table("connections").Create(map[string]interface{}{
		"id": id, "name": name, "kind": kind, "type": "direct", "sub_type": "", "status": "connected",
	}).Error)
}

func seedOrderTestModel(t *testing.T, db *database.Handler, id, name, displayName, categoryID, connectionID string, createdAt time.Time) {
	t.Helper()
	require.NoError(t, db.Table("model_dbs").Create(map[string]interface{}{
		"id": id, "name": name, "display_name": displayName, "status": "enabled",
		"category_id": categoryID, "connection_id": connectionID,
		"version": "1.0.0", "schema_version": "v1beta1",
		"created_at": createdAt, "updated_at": createdAt,
	}).Error)
	require.NoError(t, db.Table("registries").Create(map[string]interface{}{
		"entity": id, "registrant_id": connectionID, "type": "model",
	}).Error)
}

func seedOrderTestComponent(t *testing.T, db *database.Handler, id, displayName, kind, modelID string, createdAt time.Time) {
	t.Helper()
	require.NoError(t, db.Table("component_definition_dbs").Create(map[string]interface{}{
		"id": id, "display_name": displayName, "version": "1.0.0", "status": "enabled",
		"model_id": modelID, "component": `{"kind":"` + kind + `","version":"v1"}`,
		"created_at": createdAt, "updated_at": createdAt,
	}).Error)
}

func seedOrderTestConnectionDefinition(t *testing.T, db *database.Handler, id, name, kind, connectionType string, createdAt time.Time) {
	t.Helper()
	require.NoError(t, db.Table("connection_definition_dbs").Create(map[string]interface{}{
		"id": id, "name": name, "kind": kind, "connection_type": connectionType, "sub_type": "", "status": "connected",
		"created_at": createdAt, "updated_at": createdAt,
	}).Error)
}

// seedOrderTestRegistry builds one shared category and connection plus three
// models (alpha/beta/gamma by display name and creation time) and three
// components on the first model, for the model and component filter tests.
func seedOrderTestRegistry(t *testing.T, db *database.Handler) string {
	t.Helper()
	categoryID := "00000000-0000-0000-0000-0000000000a1"
	connectionID := "00000000-0000-0000-0000-0000000000a2"
	modelID := "00000000-0000-0000-0000-0000000000a3"
	seedOrderTestCategory(t, db, categoryID, "test-category")
	seedOrderTestConnection(t, db, connectionID, "test-connection", "kubernetes")
	day := func(n int) time.Time { return time.Date(2024, time.January, n, 0, 0, 0, 0, time.UTC) }
	seedOrderTestModel(t, db, modelID, "alpha-model", "Alpha Model", categoryID, connectionID, day(1))
	seedOrderTestModel(t, db, "00000000-0000-0000-0000-0000000000a4", "beta-model", "Beta Model", categoryID, connectionID, day(2))
	seedOrderTestModel(t, db, "00000000-0000-0000-0000-0000000000a5", "gamma-model", "Gamma Model", categoryID, connectionID, day(3))
	seedOrderTestComponent(t, db, "00000000-0000-0000-0000-0000000000b1", "Alpha Component", "Zeta", modelID, day(1))
	seedOrderTestComponent(t, db, "00000000-0000-0000-0000-0000000000b2", "Beta Component", "Mu", modelID, day(3))
	seedOrderTestComponent(t, db, "00000000-0000-0000-0000-0000000000b3", "Gamma Component", "Alpha", modelID, day(2))
	return modelID
}

func TestModelFilterGet_OrderBy(t *testing.T) {
	db := newPolicyFilterTestDB(t)
	seedOrderTestRegistry(t, &db)

	tests := []struct {
		name       string
		filter     ModelFilter
		wantModels []string
	}{
		{"given no order when getting then orders by display name", ModelFilter{}, []string{"Alpha Model", "Beta Model", "Gamma Model"}},
		{"given display name ascending when getting then orders by display name", ModelFilter{OrderOn: "display_name"}, []string{"Alpha Model", "Beta Model", "Gamma Model"}},
		{"given display name descending when getting then reverses", ModelFilter{OrderOn: "display_name", Sort: "desc"}, []string{"Gamma Model", "Beta Model", "Alpha Model"}},
		{"given name when getting then orders by the model table name without an ambiguous-column error", ModelFilter{OrderOn: "name"}, []string{"Alpha Model", "Beta Model", "Gamma Model"}},
		{"given created at descending when getting then orders newest first", ModelFilter{OrderOn: "created_at", Sort: "desc"}, []string{"Gamma Model", "Beta Model", "Alpha Model"}},
		{"given camelCase createdAt when getting then orders by created_at", ModelFilter{OrderOn: "createdAt"}, []string{"Alpha Model", "Beta Model", "Gamma Model"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defs, count, _, err := (&tt.filter).Get(&db)
			require.NoError(t, err)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			for i, want := range tt.wantModels {
				require.Equal(t, want, defs[i].(*model.ModelDefinition).DisplayName)
			}
		})
	}

	t.Run("given an order value carrying anything but a plain identifier then falls back to display name ordering", func(t *testing.T) {
		for _, orderOn := range maliciousOrderValues {
			defs, count, _, err := (&ModelFilter{OrderOn: orderOn}).Get(&db)
			require.NoErrorf(t, err, "order %q must not error", orderOn)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			require.Equal(t, "Alpha Model", defs[0].(*model.ModelDefinition).DisplayName)
			require.Equal(t, "Beta Model", defs[1].(*model.ModelDefinition).DisplayName)
			require.Equal(t, "Gamma Model", defs[2].(*model.ModelDefinition).DisplayName)
			assertNoPocTable(t, &db)
		}
	})
}

func TestComponentFilterGet_OrderBy(t *testing.T) {
	db := newPolicyFilterTestDB(t)
	seedOrderTestRegistry(t, &db)

	tests := []struct {
		name           string
		filter         ComponentFilter
		wantComponents []string
	}{
		{"given no order when getting then orders by display name", ComponentFilter{}, []string{"Alpha Component", "Beta Component", "Gamma Component"}},
		{"given display name descending when getting then reverses", ComponentFilter{OrderOn: "display_name", Sort: "desc"}, []string{"Gamma Component", "Beta Component", "Alpha Component"}},
		{"given created at descending when getting then orders newest first", ComponentFilter{OrderOn: "created_at", Sort: "desc"}, []string{"Beta Component", "Gamma Component", "Alpha Component"}},
		{"given camelCase createdAt when getting then orders by created_at", ComponentFilter{OrderOn: "createdAt"}, []string{"Alpha Component", "Gamma Component", "Beta Component"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defs, count, _, err := (&tt.filter).Get(&db)
			require.NoError(t, err)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			for i, want := range tt.wantComponents {
				require.Equal(t, want, defs[i].(*component.ComponentDefinition).DisplayName)
			}
		})
	}

	t.Run("given an order value carrying anything but a plain identifier then falls back to display name ordering", func(t *testing.T) {
		for _, orderOn := range maliciousOrderValues {
			defs, count, _, err := (&ComponentFilter{OrderOn: orderOn}).Get(&db)
			require.NoErrorf(t, err, "order %q must not error", orderOn)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			require.Equal(t, "Alpha Component", defs[0].(*component.ComponentDefinition).DisplayName)
			require.Equal(t, "Beta Component", defs[1].(*component.ComponentDefinition).DisplayName)
			require.Equal(t, "Gamma Component", defs[2].(*component.ComponentDefinition).DisplayName)
			assertNoPocTable(t, &db)
		}
	})
}

func TestCategoryFilterGet_OrderBy(t *testing.T) {
	db := newPolicyFilterTestDB(t)
	seedOrderTestCategory(t, &db, "00000000-0000-0000-0000-0000000000c1", "zeta")
	seedOrderTestCategory(t, &db, "00000000-0000-0000-0000-0000000000c2", "mu")
	seedOrderTestCategory(t, &db, "00000000-0000-0000-0000-0000000000c3", "alpha")

	t.Run("given name ascending when getting then orders by name", func(t *testing.T) {
		defs, count, _, err := (&CategoryFilter{OrderOn: "name"}).Get(&db)
		require.NoError(t, err)
		require.Equal(t, int64(3), count)
		require.Len(t, defs, 3)
		require.Equal(t, "alpha", string(defs[0].(*category.CategoryDefinition).Name))
		require.Equal(t, "mu", string(defs[1].(*category.CategoryDefinition).Name))
		require.Equal(t, "zeta", string(defs[2].(*category.CategoryDefinition).Name))
	})

	t.Run("given name descending when getting then reverses", func(t *testing.T) {
		defs, count, _, err := (&CategoryFilter{OrderOn: "name", Sort: "desc"}).Get(&db)
		require.NoError(t, err)
		require.Equal(t, int64(3), count)
		require.Len(t, defs, 3)
		require.Equal(t, "zeta", string(defs[0].(*category.CategoryDefinition).Name))
		require.Equal(t, "mu", string(defs[1].(*category.CategoryDefinition).Name))
		require.Equal(t, "alpha", string(defs[2].(*category.CategoryDefinition).Name))
	})

	t.Run("given an order value carrying anything but a plain identifier then returns all rows without applying it", func(t *testing.T) {
		for _, orderOn := range maliciousOrderValues {
			defs, count, _, err := (&CategoryFilter{OrderOn: orderOn}).Get(&db)
			require.NoErrorf(t, err, "order %q must not error", orderOn)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			assertNoPocTable(t, &db)
		}
	})
}

func TestConnectionFilterGet_OrderBy(t *testing.T) {
	db := newPolicyFilterTestDB(t)
	day := func(n int) time.Time { return time.Date(2024, time.January, n, 0, 0, 0, 0, time.UTC) }
	seedOrderTestConnectionDefinition(t, &db, "00000000-0000-0000-0000-0000000000d1", "alpha-conn", "zeta", "direct", day(1))
	seedOrderTestConnectionDefinition(t, &db, "00000000-0000-0000-0000-0000000000d2", "beta-conn", "mu", "indirect", day(3))
	seedOrderTestConnectionDefinition(t, &db, "00000000-0000-0000-0000-0000000000d3", "gamma-conn", "alpha", "managed", day(2))

	tests := []struct {
		name      string
		filter    ConnectionFilter
		wantNames []string
	}{
		{"given no order when getting then orders by name", ConnectionFilter{}, []string{"alpha-conn", "beta-conn", "gamma-conn"}},
		{"given kind ascending when getting then orders by kind", ConnectionFilter{OrderOn: "kind"}, []string{"gamma-conn", "beta-conn", "alpha-conn"}},
		{"given created at descending when getting then orders newest first", ConnectionFilter{OrderOn: "created_at", Sort: "desc"}, []string{"beta-conn", "gamma-conn", "alpha-conn"}},
		{"given camelCase createdAt when getting then orders by created_at", ConnectionFilter{OrderOn: "createdAt"}, []string{"alpha-conn", "gamma-conn", "beta-conn"}},
		{"given camelCase connectionType when getting then orders by connection_type", ConnectionFilter{OrderOn: "connectionType"}, []string{"alpha-conn", "beta-conn", "gamma-conn"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defs, count, _, err := (&tt.filter).Get(&db)
			require.NoError(t, err)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			for i, want := range tt.wantNames {
				require.Equal(t, want, defs[i].(*connectionv1beta3.ConnectionDefinition).Name)
			}
		})
	}

	t.Run("given an order value carrying anything but a plain identifier then falls back to name ordering", func(t *testing.T) {
		for _, orderOn := range maliciousOrderValues {
			defs, count, _, err := (&ConnectionFilter{OrderOn: orderOn}).Get(&db)
			require.NoErrorf(t, err, "order %q must not error", orderOn)
			require.Equal(t, int64(3), count)
			require.Len(t, defs, 3)
			require.Equal(t, "alpha-conn", defs[0].(*connectionv1beta3.ConnectionDefinition).Name)
			require.Equal(t, "beta-conn", defs[1].(*connectionv1beta3.ConnectionDefinition).Name)
			require.Equal(t, "gamma-conn", defs[2].(*connectionv1beta3.ConnectionDefinition).Name)
			assertNoPocTable(t, &db)
		}
	})
}
