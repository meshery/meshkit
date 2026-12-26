package converter_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/meshery/meshkit/converter"
	"sigs.k8s.io/yaml"
)

func TestK8sConverter_Metadata(t *testing.T) {
	testCases := []struct {
		name        string
		displayName string
		metadata    map[string]any
		want        map[string]any
	}{
		{
			name:     "generateName without a name",
			metadata: map[string]any{"generateName": "task-", "namespace": "shop"},
			want:     map[string]any{"generateName": "task-", "namespace": "shop"},
		},
		{
			name:        "generateName with a name",
			displayName: "task",
			metadata:    map[string]any{"generateName": "task-"},
			want:        map[string]any{"name": "task", "generateName": "task-", "namespace": "default"},
		},
		{
			name:        "finalizers",
			displayName: "app",
			metadata:    map[string]any{"finalizers": []any{"example.com/one", "example.com/two"}},
			want:        map[string]any{"name": "app", "namespace": "default", "finalizers": []any{"example.com/one", "example.com/two"}},
		},
		{
			name:        "empty generateName and finalizers",
			displayName: "app",
			metadata:    map[string]any{"generateName": "", "finalizers": nil},
			want:        map[string]any{"name": "app", "namespace": "default"},
		},
		{
			name:        "fields set by the cluster stay out",
			displayName: "app",
			metadata: map[string]any{
				"uid":               "1",
				"resourceVersion":   "2",
				"generation":        3,
				"creationTimestamp": "2026-01-02T03:04:05Z",
				"managedFields":     []any{map[string]any{"manager": "kubectl"}},
				"ownerReferences":   []any{map[string]any{"kind": "ConfigMap", "name": "owner", "uid": "4"}},
			},
			want: map[string]any{"name": "app", "namespace": "default"},
		},
		{
			name: "no name and no metadata",
			want: map[string]any{"name": "", "namespace": "default"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			configuration := map[string]any{"spec": map[string]any{}}
			if tc.metadata != nil {
				configuration["metadata"] = tc.metadata
			}
			design, err := json.Marshal(map[string]any{
				"name":    "demo",
				"version": "0.0.1",
				"components": []any{map[string]any{
					"displayName":   tc.displayName,
					"component":     map[string]any{"kind": "Job", "version": "batch/v1"},
					"configuration": configuration,
				}},
			})
			if err != nil {
				t.Fatalf("failed to build the design: %v", err)
			}

			manifest, err := (&converter.K8sConverter{}).Convert(string(design))
			if err != nil {
				t.Fatalf("failed to export the design: %v", err)
			}
			var got struct {
				Metadata map[string]any `json:"metadata"`
			}
			if err := yaml.Unmarshal([]byte(manifest), &got); err != nil {
				t.Fatalf("exported manifest is not valid YAML: %v", err)
			}

			// Labels and annotations are always exported, also when empty.
			tc.want["labels"] = map[string]any{}
			tc.want["annotations"] = map[string]any{}
			if !reflect.DeepEqual(got.Metadata, tc.want) {
				t.Errorf("metadata = %v, want %v", got.Metadata, tc.want)
			}
		})
	}
}
