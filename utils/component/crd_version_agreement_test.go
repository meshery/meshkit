package component

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/meshery/meshkit/utils/kubernetes"
)

// MeshSync watches the version GetGVRForCustomResources returns, and Meshery
// Server finds the component of a discovered resource by its exact apiVersion.
// So for the same CRD, both have to pick the same version as Generate.
func TestGenerateAndGetGVRForCustomResourcesPickTheSameVersion(t *testing.T) {
	tests := []struct {
		name     string
		versions []string
	}{
		{"standard versions", []string{"v1alpha1", "v1beta1", "v1", "v2alpha1"}},
		{"Azure dates", []string{"v1api20210401", "v1api20230101"}},
		{"Azure dates, newest first", []string{"v1api20230101", "v1api20210401"}},
		{"Azure dates with a preview", []string{"v1api20200801preview", "v1api20220401", "v1api20240801preview"}},
		{"Azure dates with storage versions", []string{"v1api20210401storage", "v1api20210401", "v1api20230101storage", "v1api20230101"}},
		{"Azure dates with and without the api prefix", []string{"v1api20240901", "v20250601"}},
		{"dates next to a standard version", []string{"v1api20240901", "v1", "v1beta1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries := make([]string, 0, len(tt.versions))
			for _, v := range tt.versions {
				entries = append(entries, `{"name":"`+v+`","served":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"type":"object"}}}}}`)
			}
			crd := `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition",` +
				`"spec":{"group":"example.com","scope":"Namespaced","names":{"kind":"Widget","plural":"widgets"},"versions":[` + strings.Join(entries, ",") + `]}}`

			comp, err := Generate(crd)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			var item kubernetes.CRDItem
			if err := json.Unmarshal([]byte(crd), &item); err != nil {
				t.Fatalf("reading the CRD: %v", err)
			}
			watched := kubernetes.GetGVRForCustomResources(&item).GroupVersion().String()
			if watched != comp.Component.Version {
				t.Errorf("GetGVRForCustomResources picks %s, Generate picks %s", watched, comp.Component.Version)
			}
		})
	}
}
