package registry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveOrderColumn(t *testing.T) {
	allowed := map[string]string{
		"display_name": "display_name",
		"name":         "name",
		"created_at":   "created_at",
		"id":           "id",
	}

	t.Run("given a snake_case column then returns a table-qualified ascending order", func(t *testing.T) {
		order, ok := ResolveOrderColumn("display_name", "", "model_dbs", allowed)
		require.True(t, ok)
		require.Equal(t, "model_dbs", order.Column.Table)
		require.Equal(t, "display_name", order.Column.Name)
		require.False(t, order.Desc)
	})

	t.Run("given sort desc then returns a descending order", func(t *testing.T) {
		order, ok := ResolveOrderColumn("name", "desc", "model_dbs", allowed)
		require.True(t, ok)
		require.Equal(t, "name", order.Column.Name)
		require.True(t, order.Desc)
	})

	t.Run("given a camelCase column then folds it to the snake_case column", func(t *testing.T) {
		order, ok := ResolveOrderColumn("displayName", "", "model_dbs", allowed)
		require.True(t, ok)
		require.Equal(t, "display_name", order.Column.Name)

		order, ok = ResolveOrderColumn("createdAt", "", "model_dbs", allowed)
		require.True(t, ok)
		require.Equal(t, "created_at", order.Column.Name)
	})

	t.Run("given any other sort value then orders ascending", func(t *testing.T) {
		for _, sort := range []string{"", "asc", "DESC", "descending"} {
			order, ok := ResolveOrderColumn("id", sort, "model_dbs", allowed)
			require.True(t, ok)
			require.Falsef(t, order.Desc, "sort %q must not order descending", sort)
		}
	})

	t.Run("given an empty or unknown value then rejects it", func(t *testing.T) {
		for _, orderOn := range []string{"", "unknown", "model", "kind", "status"} {
			_, ok := ResolveOrderColumn(orderOn, "", "model_dbs", allowed)
			require.Falsef(t, ok, "expected %q to be rejected", orderOn)
		}
	})

	t.Run("given a value carrying anything but a plain identifier then rejects it", func(t *testing.T) {
		for _, orderOn := range []string{
			"CASE WHEN (1=1) THEN 1 ELSE abs(-9223372036854775808) END",
			"display_name; CREATE TABLE poc(x)",
			"display_name;--",
			"id DESC, (SELECT 1)",
			"id DESC",
			"model_dbs.name",
			"name; DROP TABLE model_dbs",
			"1=1",
			"display_name ",
			" display_name",
		} {
			_, ok := ResolveOrderColumn(orderOn, "", "model_dbs", allowed)
			require.Falsef(t, ok, "expected %q to be rejected", orderOn)
		}
	})
}
