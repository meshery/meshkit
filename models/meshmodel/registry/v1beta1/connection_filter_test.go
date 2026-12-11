package v1beta1

import (
	"testing"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	modelv1beta1 "github.com/meshery/schemas/models/v1beta1/model"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
)

func TestConnectionFilter_Get_FiltersByType(t *testing.T) {
	db, err := database.New(database.Options{Engine: database.SQLITE, Filename: ":memory:"})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&connectionv1beta3.ConnectionDefinition{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}

	platformID := uuid.Must(uuid.NewV4())
	for _, d := range []struct {
		id                      uuid.UUID
		kind, connType, subType string
	}{
		{platformID, "kubernetes", "platform", "orchestration"},
		{uuid.Must(uuid.NewV4()), "prometheus", "telemetry", "metrics"},
	} {
		def := connectionv1beta3.ConnectionDefinition{
			ID:             d.id,
			Name:           d.kind,
			Kind:           d.kind,
			ConnectionType: d.connType,
			SubType:        d.subType,
			ModelReference: &modelv1beta1.ModelReference{Name: "meshery-core"},
		}
		if err := db.Create(&def).Error; err != nil {
			t.Fatalf("insert %s: %v", d.kind, err)
		}
	}

	cf := &ConnectionFilter{Type: "platform"}
	defs, count, _, err := cf.Get(&db)
	if err != nil {
		t.Fatalf("filter by type: %v", err)
	}
	if count != 1 || len(defs) != 1 {
		t.Fatalf("filter by type platform: count=%d len=%d, want 1 and 1", count, len(defs))
	}
	got, ok := defs[0].(*connectionv1beta3.ConnectionDefinition)
	if !ok {
		t.Fatalf("filter by type platform returned %T, want *ConnectionDefinition", defs[0])
	}
	if got.ID != platformID || got.ConnectionType != "platform" {
		t.Fatalf("filter by type platform returned %s (%q), want the platform definition %s", got.ID, got.ConnectionType, platformID)
	}
}
