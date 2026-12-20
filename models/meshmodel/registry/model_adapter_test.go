package registry

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/meshery/schemas/models/v1beta1/category"
	connectionv1beta1 "github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3"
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
