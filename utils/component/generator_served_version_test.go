package component

import (
	"strings"
	"testing"
)

// The layout of longhorn's CRDs since v1.9: the retired v1beta1 stays first in
// spec.versions, no longer served and with a placeholder schema, and v1beta2 is
// the version the API server serves.
const retiredFirstVersionCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: volumes.longhorn.io
spec:
  group: longhorn.io
  names:
    kind: Volume
    listKind: VolumeList
    plural: volumes
    singular: volume
  scope: Namespaced
  versions:
  - name: v1beta1
    schema:
      openAPIV3Schema:
        type: object
        x-kubernetes-preserve-unknown-fields: true
    served: false
    storage: false
  - name: v1beta2
    schema:
      openAPIV3Schema:
        properties:
          spec:
            properties:
              numberOfReplicas:
                type: integer
              size:
                type: string
            type: object
        type: object
    served: true
    storage: true
`

// A resource can only be created in a version the API server serves, so the
// component must carry that version and its schema, not a retired one that
// happens to be listed first.
func TestGenerateUsesAServedVersion(t *testing.T) {
	comp, err := Generate(retiredFirstVersionCRD)
	if err != nil {
		t.Fatalf("Generate returned an error: %v", err)
	}

	if want := "longhorn.io/v1beta2"; comp.Component.Version != want {
		t.Errorf("component version = %q, want %q", comp.Component.Version, want)
	}
	for _, property := range []string{"numberOfReplicas", "size"} {
		if !strings.Contains(comp.Component.Schema, property) {
			t.Errorf("component schema has no %q property:\n%s", property, comp.Component.Schema)
		}
	}
}

func TestGenerateKeepsTheFirstVersion(t *testing.T) {
	tests := []struct {
		name string
		crd  string
	}{
		{
			// Both versions are served: the first one is used, as before.
			name: "when it is served",
			crd:  strings.Replace(retiredFirstVersionCRD, "served: false", "served: true", 1),
		},
		{
			name: "when no version is served",
			crd:  strings.Replace(retiredFirstVersionCRD, "served: true", "served: false", 1),
		},
		{
			name: "when it does not say whether it is served",
			crd:  strings.Replace(retiredFirstVersionCRD, "    served: false\n", "", 1),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			comp, err := Generate(tt.crd)
			if err != nil {
				t.Fatalf("Generate returned an error: %v", err)
			}
			if want := "longhorn.io/v1beta1"; comp.Component.Version != want {
				t.Errorf("component version = %q, want %q", comp.Component.Version, want)
			}
		})
	}
}
