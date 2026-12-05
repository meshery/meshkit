package registry

import (
	"testing"
	"time"

	"github.com/meshery/meshkit/database"
	models "github.com/meshery/meshkit/models/meshmodel/core/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Order values that must never reach the query as SQL: each one either
// changes query semantics, errors, or writes when interpolated into
// ORDER BY. With allow-list validation they all fall back to the default
// kind ordering.
var maliciousRegistrantOrderValues = []string{
	"CASE WHEN (1=1) THEN 1 ELSE abs(-9223372036854775808) END",
	"CASE WHEN (1=0) THEN 1 ELSE abs(-9223372036854775808) END",
	"display_name; CREATE TABLE poc(x)",
	"display_name;--",
	"id DESC, (SELECT 1)",
}

func seedRegistrantOrderTestData(t *testing.T, db *database.Handler) {
	t.Helper()
	day := func(n int) time.Time { return time.Date(2024, time.January, n, 0, 0, 0, 0, time.UTC) }
	for _, row := range []struct {
		id, name, kind string
		createdAt      time.Time
	}{
		{"00000000-0000-0000-0000-0000000000f1", "Gamma Host", "zeta", day(1)},
		{"00000000-0000-0000-0000-0000000000f2", "Beta Host", "mu", day(3)},
		{"00000000-0000-0000-0000-0000000000f3", "Alpha Host", "alpha", day(2)},
	} {
		require.NoError(t, db.Table("connections").Create(map[string]interface{}{
			"id": row.id, "name": row.name, "kind": row.kind, "type": "direct", "sub_type": "", "status": "connected",
			"created_at": row.createdAt, "updated_at": row.createdAt,
		}).Error)
		require.NoError(t, db.Table("registries").Create(map[string]interface{}{
			"entity": "00000000-0000-0000-0000-0000000000f9", "registrant_id": row.id, "type": "model",
		}).Error)
	}
}

func TestGetRegistrants_OrderBy(t *testing.T) {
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
	seedRegistrantOrderTestData(t, &db)

	tests := []struct {
		name      string
		filter    models.HostFilter
		wantKinds []string
		wantNames []string
	}{
		{"given no order when getting then orders by kind", models.HostFilter{}, []string{"alpha", "mu", "zeta"}, nil},
		{"given kind descending when getting then reverses", models.HostFilter{OrderOn: "kind", Sort: "desc"}, []string{"zeta", "mu", "alpha"}, nil},
		{"given name ascending when getting then orders by name", models.HostFilter{OrderOn: "name"}, nil, []string{"Alpha Host", "Beta Host", "Gamma Host"}},
		{"given created at descending when getting then orders newest first", models.HostFilter{OrderOn: "created_at", Sort: "desc"}, nil, []string{"Beta Host", "Alpha Host", "Gamma Host"}},
		{"given camelCase createdAt when getting then orders by created_at", models.HostFilter{OrderOn: "createdAt"}, nil, []string{"Gamma Host", "Alpha Host", "Beta Host"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hosts, count, err := rm.GetRegistrants(&tt.filter)
			require.NoError(t, err)
			require.Equal(t, int64(3), count)
			require.Len(t, hosts, 3)
			for i := range hosts {
				if tt.wantKinds != nil {
					require.Equal(t, tt.wantKinds[i], hosts[i].Connection.Kind)
				}
				if tt.wantNames != nil {
					require.Equal(t, tt.wantNames[i], hosts[i].Connection.Name)
				}
			}
		})
	}

	t.Run("given an order value carrying anything but a plain identifier then falls back to kind ordering", func(t *testing.T) {
		for _, orderOn := range maliciousRegistrantOrderValues {
			hosts, count, err := rm.GetRegistrants(&models.HostFilter{OrderOn: orderOn})
			require.NoErrorf(t, err, "order %q must not error", orderOn)
			require.Equal(t, int64(3), count)
			require.Len(t, hosts, 3)
			require.Equal(t, "alpha", hosts[0].Connection.Kind)
			require.Equal(t, "mu", hosts[1].Connection.Kind)
			require.Equal(t, "zeta", hosts[2].Connection.Kind)
			var pocCount int64
			require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'poc'").Scan(&pocCount).Error)
			require.Zero(t, pocCount, "order value must not create a table")
		}
	})
}
