package registry

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	core "github.com/meshery/schemas/models/core"
	"github.com/meshery/schemas/models/v1beta1"
	"github.com/meshery/schemas/models/v1beta1/category"
	connectionv1beta1 "github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta1/subcategory"
	modelv1beta2 "github.com/meshery/schemas/models/v1beta2/model"
	"github.com/meshery/schemas/models/v1beta3"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelDefinitionToV1beta2(t *testing.T) {
	modelID := uuid.Must(uuid.NewV4())
	registrantID := uuid.Must(uuid.NewV4())
	orgID := uuid.Must(uuid.NewV4())
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	updated := created.Add(time.Hour)
	color := "#00B39F"

	in := model.ModelDefinition{
		ID:            modelID,
		SchemaVersion: "models.meshery.io/v1beta1",
		Version:       "v1.0.0",
		Name:          "kubernetes",
		DisplayName:   "Kubernetes",
		Status:        model.ModelDefinitionStatus("enabled"),
		Registrant: connectionv1beta1.Connection{
			ID:             registrantID,
			Kind:           "github",
			Type:           "registry",
			CreatedAt:      created,
			UpdatedAt:      updated,
			OrganizationID: &orgID,
		},
		RegistrantId: registrantID,
		Category:     category.CategoryDefinition{Name: "Orchestration"},
		Metadata: &model.ModelDefinition_Metadata{
			PrimaryColor:         &color,
			AdditionalProperties: map[string]interface{}{"source_uri": "git://x"},
		},
		Model:           model.Model{Version: "v1.31.0"},
		ComponentsCount: 3,
	}

	out := ModelDefinitionToV1beta2(in)
	require.NotNil(t, out)

	assert.Equal(t, modelID, out.ID)
	// The label names the v1beta2 model, matching its camelCase body.
	assert.Equal(t, v1beta3.ModelSchemaVersion, string(out.SchemaVersion))
	assert.Equal(t, "kubernetes", out.Name)
	assert.Equal(t, "Kubernetes", out.DisplayName)
	assert.Equal(t, "enabled", string(out.Status))
	assert.Equal(t, "Orchestration", string(out.Category.Name))
	assert.Equal(t, "v1.31.0", string(out.Model.Version))
	assert.Equal(t, 3, out.ComponentsCount)
	assert.Equal(t, registrantID, out.RegistrantId)

	// Registrant is adapted to the v1beta3 connection.
	assert.Equal(t, registrantID, out.Registrant.ID)
	assert.Equal(t, "github", out.Registrant.Kind)
	assert.Equal(t, "registry", out.Registrant.ConnectionType)
	assert.Equal(t, created, out.Registrant.CreatedAt)
	assert.Equal(t, updated, out.Registrant.UpdatedAt)
	assert.Equal(t, orgID, out.Registrant.OrganizationID)

	require.NotNil(t, out.Metadata)
	assert.Equal(t, &color, out.Metadata.PrimaryColor)
	assert.Equal(t, "git://x", out.Metadata.AdditionalProperties["source_uri"])

	// The embedded model serializes with the camelCase wire format.
	b, err := json.Marshal(out)
	require.NoError(t, err)
	var wire map[string]interface{}
	require.NoError(t, json.Unmarshal(b, &wire))
	assert.Contains(t, wire, "registrantId")
	assert.Contains(t, wire, "componentsCount")
	assert.NotContains(t, wire, "connection_id")
	assert.NotContains(t, wire, "components_count")
}

// A registrant without an organization converts to the zero organization id
// rather than panicking on the nil pointer.
func TestRegistrantHostToV1beta3WithoutOrganization(t *testing.T) {
	out := RegistrantHostToV1beta3(connectionv1beta1.Connection{Kind: "github"})
	assert.Equal(t, uuid.Nil, out.OrganizationID)
	assert.Equal(t, "github", out.Kind)
}

// requireEveryFieldSet fails for each zero field of v that is not in except, so
// that a field added by a schemas bump can't be dropped by a conversion unnoticed.
func requireEveryFieldSet(t *testing.T, v any, except ...string) {
	t.Helper()
	val := reflect.ValueOf(v)
	for i := range val.NumField() {
		name := val.Type().Field(i).Name
		if val.Field(i).IsZero() && !slices.Contains(except, name) {
			t.Errorf("%T.%s is not set in the fixture, so the round trip does not check it", v, name)
		}
	}
}

// A v1beta1 model taken to v1beta2 and back is unchanged apart from the
// schema version label, registrant timestamps and organization included.
func TestModelDefinitionToV1beta1RoundTrip(t *testing.T) {
	registrantID := uuid.Must(uuid.NewV4())
	orgID := uuid.Must(uuid.NewV4())
	credentialID := uuid.Must(uuid.NewV4())
	userID := uuid.Must(uuid.NewV4())
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	color := "#00B39F"

	in := model.ModelDefinition{
		ID:            uuid.Must(uuid.NewV4()),
		SchemaVersion: "models.meshery.io/v1beta1",
		Version:       "v1.0.0",
		Name:          "kubernetes",
		DisplayName:   "Kubernetes",
		Description:   "Container orchestration",
		Status:        model.ModelDefinitionStatus("enabled"),
		CategoryId:    uuid.Must(uuid.NewV4()),
		Registrant: connectionv1beta1.Connection{
			ID:             registrantID,
			Name:           "GitHub",
			CredentialID:   &credentialID,
			Kind:           "github",
			Type:           "registry",
			SubType:        "git",
			Metadata:       core.Map{"url": "https://github.com/meshery/meshery"},
			Status:         connectionv1beta1.ConnectionStatus("registered"),
			UserID:         &userID,
			CreatedAt:      created,
			UpdatedAt:      created.Add(time.Hour),
			DeletedAt:      core.NullTime{Time: created.Add(3 * time.Hour), Valid: true},
			SchemaVersion:  v1beta1.ConnectionSchemaVersion,
			OrganizationID: &orgID,
		},
		RegistrantId:       registrantID,
		Category:           category.CategoryDefinition{Name: "Orchestration"},
		SubCategory:        subcategory.SchedulingOrchestration,
		Metadata:           &model.ModelDefinition_Metadata{PrimaryColor: &color},
		Model:              model.Model{Version: "v1.31.0"},
		ComponentsCount:    3,
		RelationshipsCount: 2,
		CreatedAt:          created,
		UpdatedAt:          created.Add(2 * time.Hour),
		Components:         []string{"Deployment", "Service", "Pod"},
		Relationships:      []string{"edge-network", "hierarchical-parent"},
	}

	// Environments is not a connections column, and RegistrantHostToV1beta3 does
	// not carry it.
	requireEveryFieldSet(t, in)
	requireEveryFieldSet(t, in.Registrant, "Environments")

	out := ModelDefinitionToV1beta1(*ModelDefinitionToV1beta2(in))
	require.NotNil(t, out)
	assert.Equal(t, v1beta1.ModelSchemaVersion, string(out.SchemaVersion))

	want := in
	want.SchemaVersion = out.SchemaVersion
	assert.Equal(t, want, *out)
	assert.Same(t, in.Metadata, out.Metadata)
}

// v1beta3 holds the organization by value, so a missing organization and a
// pointer to the zero id both reach it as uuid.Nil, and both come back as nil.
func TestModelDefinitionToV1beta1WithoutOrganization(t *testing.T) {
	zeroID := uuid.Nil
	tests := []struct {
		name  string
		orgID *uuid.UUID
	}{
		{"nil organization", nil},
		{"zero organization id", &zeroID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := model.ModelDefinition{
				Name:       "kubernetes",
				Registrant: connectionv1beta1.Connection{Kind: "github", OrganizationID: tt.orgID},
			}
			out := ModelDefinitionToV1beta1(*ModelDefinitionToV1beta2(in))
			assert.Nil(t, out.Registrant.OrganizationID)
			assert.Equal(t, "github", out.Registrant.Kind)
		})
	}
}

// The registrant label follows the connection it ends up on: the v1beta3 label
// a v1beta2 model's registrant carries becomes the v1beta1 one, and every
// other label is kept because Connection.GenerateID hashes it.
func TestModelDefinitionToV1beta1RegistrantSchemaVersion(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"v1beta3 relabelled", v1beta3.ConnectionSchemaVersion, v1beta1.ConnectionSchemaVersion},
		{"v1beta1 kept", v1beta1.ConnectionSchemaVersion, v1beta1.ConnectionSchemaVersion},
		{"empty kept", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := modelv1beta2.ModelDefinition{
				SchemaVersion: v1beta3.ModelSchemaVersion,
				Name:          "kubernetes",
				Registrant: connectionv1beta3.Connection{
					Kind:          "github",
					SchemaVersion: core.VersionString(tt.in),
				},
			}
			out := ModelDefinitionToV1beta1(in)
			assert.Equal(t, v1beta1.ModelSchemaVersion, string(out.SchemaVersion))
			assert.Equal(t, tt.want, string(out.Registrant.SchemaVersion))
		})
	}
}
