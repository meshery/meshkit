package kubernetes

import (
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestGetGVRForCustomResourcesUsesThePreferredVersion(t *testing.T) {
	tests := []struct {
		name     string
		versions string
		want     string
	}{
		{
			// gatekeeper's Provider
			name:     "oldest first and deprecated",
			versions: `[{"name":"v1alpha1","served":true,"storage":false,"deprecated":true},{"name":"v1beta1","served":true,"storage":true}]`,
			want:     "v1beta1",
		},
		{
			name:     "newest first",
			versions: `[{"name":"v1","served":true},{"name":"v1beta1","served":true}]`,
			want:     "v1",
		},
		{
			// istio's Telemetry stores v1alpha1 and serves v1
			name:     "storage version is older",
			versions: `[{"name":"v1alpha1","served":true,"storage":true},{"name":"v1","served":true,"storage":false}]`,
			want:     "v1",
		},
		{
			name:     "stable before a later alpha",
			versions: `[{"name":"v2alpha1","served":true},{"name":"v1","served":true}]`,
			want:     "v1",
		},
		{
			name:     "numbers are not compared as text",
			versions: `[{"name":"v1beta2","served":true},{"name":"v1beta10","served":true}]`,
			want:     "v1beta10",
		},
		{
			name:     "first is not served",
			versions: `[{"name":"v1beta1","served":false},{"name":"v1beta2","served":true}]`,
			want:     "v1beta2",
		},
		{
			name:     "newest is not served",
			versions: `[{"name":"v1beta1","served":true},{"name":"v1","served":false}]`,
			want:     "v1beta1",
		},
		{
			name:     "served is missing",
			versions: `[{"name":"v1beta1"},{"name":"v1"}]`,
			want:     "v1",
		},
		{
			name:     "served is missing on one version",
			versions: `[{"name":"v1beta1","served":true},{"name":"v1"}]`,
			want:     "v1",
		},
		{
			name:     "none is served",
			versions: `[{"name":"v1beta1","served":false},{"name":"v1","served":false}]`,
			want:     "v1beta1",
		},
		{
			// a name that is not like v1 sorts after an empty one
			name:     "one version has no name",
			versions: `[{"name":"stable","served":true},{"name":"","served":true}]`,
			want:     "stable",
		},
		{
			// Azure Service Operator names its versions by date
			name:     "newest date",
			versions: `[{"name":"v1api20210401","served":true},{"name":"v1api20210401storage","served":true},{"name":"v1api20230101","served":true},{"name":"v1api20230101storage","served":true}]`,
			want:     "v1api20230101",
		},
		{
			name:     "stable date before a later preview",
			versions: `[{"name":"v1api20220401","served":true},{"name":"v1api20240801preview","served":true}]`,
			want:     "v1api20220401",
		},
		{
			name:     "newest date is not served",
			versions: `[{"name":"v1api20210401","served":true},{"name":"v1api20220401","served":true},{"name":"v1api20230101","served":false}]`,
			want:     "v1api20220401",
		},
		{
			name:     "newer date without the api prefix",
			versions: `[{"name":"v1api20240901","served":true},{"name":"v20250601","served":true}]`,
			want:     "v20250601",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// MeshSync fills CRDItem from the JSON of the CRD too
			var crd CRDItem
			data := `{"spec":{"group":"example.com","names":{"plural":"widgets"},"versions":` + tt.versions + `}}`
			if err := json.Unmarshal([]byte(data), &crd); err != nil {
				t.Fatalf("reading the CRD: %v", err)
			}
			got := GetGVRForCustomResources(&crd)
			if got == nil {
				t.Fatal("GetGVRForCustomResources returned nil")
			}
			want := schema.GroupVersionResource{Group: "example.com", Version: tt.want, Resource: "widgets"}
			if *got != want {
				t.Errorf("GetGVRForCustomResources() = %v, want %v", *got, want)
			}
		})
	}
}
