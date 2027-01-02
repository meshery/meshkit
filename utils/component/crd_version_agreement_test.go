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
	type version struct {
		name   string
		served string // "true", "false", or empty to leave the field out
	}
	served := func(names ...string) []version {
		versions := make([]version, 0, len(names))
		for _, name := range names {
			versions = append(versions, version{name, "true"})
		}
		return versions
	}
	tests := []struct {
		name     string
		versions []version
	}{
		{"standard versions", served("v1alpha1", "v1beta1", "v1", "v2alpha1")},
		{"Azure dates", served("v1api20210401", "v1api20230101")},
		{"Azure dates, newest first", served("v1api20230101", "v1api20210401")},
		{"Azure dates with a preview", served("v1api20200801preview", "v1api20220401", "v1api20240801preview")},
		{"Azure dates with storage versions", served("v1api20210401storage", "v1api20210401", "v1api20230101storage", "v1api20230101")},
		{"Azure dates with and without the api prefix", served("v1api20240901", "v20250601")},
		{"dates next to a standard version", served("v1api20240901", "v1", "v1beta1")},
		{"newest version not served", []version{{"v1api20210401", "true"}, {"v1api20220401", "true"}, {"v1api20230101", "false"}}},
		{"served left out on the newest version", []version{{"v1api20210401", "true"}, {"v1api20230101", ""}}},
		{"served left out on an older version", []version{{"v1api20210401", ""}, {"v1api20230101", "true"}}},
		{"served left out next to a newer version not served", []version{{"v1api20220401", ""}, {"v1api20210401", ""}, {"v1api20230101", "false"}}},
		{"no version served", []version{{"v1api20210401", "false"}, {"v1api20230101", "false"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries := make([]string, 0, len(tt.versions))
			for _, v := range tt.versions {
				servedField := ""
				if v.served != "" {
					servedField = `"served":` + v.served + `,`
				}
				entries = append(entries, `{"name":"`+v.name+`",`+servedField+`"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"type":"object"}}}}}`)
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
