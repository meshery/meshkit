package converter

import (
	"testing"

	"github.com/meshery/meshkit/converter"
	"github.com/meshery/schemas/models/v1beta2/component"
)

func TestCreateK8sResourceStructureNamespace(t *testing.T) {
	for _, tc := range []struct {
		name, apiVersion, kind string
		metadata               map[string]any
		want                   any // nil when the resource must have no namespace
	}{
		{"core cluster-scoped kind", "v1", "Namespace", nil, nil},
		{"custom resource definition", "apiextensions.k8s.io/v1", "CustomResourceDefinition", map[string]any{"labels": map[string]any{"a": "b"}}, nil},
		{"cluster role", "rbac.authorization.k8s.io/v1", "ClusterRole", nil, nil},
		{"configured namespace is kept", "rbac.authorization.k8s.io/v1", "ClusterRole", map[string]any{"namespace": "shop"}, "shop"},
		{"empty namespace on a cluster-scoped kind", "rbac.authorization.k8s.io/v1", "ClusterRole", map[string]any{"namespace": ""}, nil},
		{"empty namespace on a namespaced kind", "apps/v1", "Deployment", map[string]any{"namespace": ""}, "default"},
		{"namespace that is not a string", "apps/v1", "Deployment", map[string]any{"namespace": 7}, "default"},
		{"namespaced kind", "apps/v1", "Deployment", nil, "default"},
		{"same kind name in another group", "example.com/v1", "ClusterRole", nil, "default"},
		{"custom kind of unknown scope", "example.com/v1", "Widget", nil, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comp := &component.ComponentDefinition{
				DisplayName: "app",
				Component:   component.Component{Version: tc.apiVersion, Kind: tc.kind},
			}
			if tc.metadata != nil {
				comp.Configuration = map[string]any{"metadata": tc.metadata}
			}
			metadata, ok := converter.CreateK8sResourceStructure(comp)["metadata"].(map[string]any)
			if !ok {
				t.Fatal("resource has no metadata")
			}
			got, found := metadata["namespace"]
			if found != (tc.want != nil) || got != tc.want {
				t.Errorf("namespace = %v (present: %v), want %v", got, found, tc.want)
			}
		})
	}
}
