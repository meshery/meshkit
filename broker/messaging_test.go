package broker

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInfraDetectedConstants(t *testing.T) {
	assert.Equal(t, ObjectType("infra-detected"), InfraDetected)
	assert.Equal(t, RequestEntity("infra-discovery"), InfraDiscoveryRequestEntity)
}

func TestDetectedInfraPayloadJSONRoundTrip(t *testing.T) {
	payload := DetectedInfraPayload{
		Name:          "istio",
		MatchedCRDs:   []string{"virtualservices.networking.istio.io", "gateways.networking.istio.io"},
		MatchedLabels: []string{"istio=pilot"},
		ClusterID:     "cluster-123",
	}

	for _, eventType := range []EventType{Add, Delete} {
		t.Run(string(eventType), func(t *testing.T) {
			msg := Message{
				ObjectType: InfraDetected,
				EventType:  eventType,
				Object:     payload,
			}

			data, err := json.Marshal(msg)
			require.NoError(t, err)

			var raw map[string]any
			require.NoError(t, json.Unmarshal(data, &raw))
			assert.Equal(t, string(InfraDetected), raw["ObjectType"])
			assert.Equal(t, string(eventType), raw["EventType"])

			rawObj, ok := raw["Object"].(map[string]any)
			require.True(t, ok, "Object should serialize as a JSON object")
			assert.Equal(t, "istio", rawObj["name"])
			assert.Equal(t, "cluster-123", rawObj["clusterId"])
			assert.Contains(t, rawObj, "matchedCRDs")
			assert.Contains(t, rawObj, "matchedLabels")
			_, hasUpperID := rawObj["clusterID"]
			assert.False(t, hasUpperID, "wire JSON key must be camelCase clusterId, not clusterID")

			var decodedPayload DetectedInfraPayload
			objBytes, err := json.Marshal(raw["Object"])
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(objBytes, &decodedPayload))
			assert.Equal(t, payload, decodedPayload)
		})
	}
}

func TestDetectedInfraPayloadOmitEmptyAndRequestEnvelope(t *testing.T) {
	payload := DetectedInfraPayload{
		Name: "prometheus-operator",
	}

	reqMsg := Message{
		ObjectType: Request,
		EventType:  Delete,
		Request: &RequestObject{
			Entity:  InfraDiscoveryRequestEntity,
			Payload: payload,
		},
	}

	data, err := json.Marshal(reqMsg)
	require.NoError(t, err)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))

	reqMap, ok := raw["Request"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, string(InfraDiscoveryRequestEntity), reqMap["Entity"])

	payloadMap, ok := reqMap["Payload"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "prometheus-operator", payloadMap["name"])
	assert.NotContains(t, payloadMap, "matchedCRDs")
	assert.NotContains(t, payloadMap, "matchedLabels")
	assert.NotContains(t, payloadMap, "clusterId")
}
