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
			name: "when no version is served",
			crd:  strings.Replace(retiredFirstVersionCRD, "served: true", "served: false", 1),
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

// crdVersion is one entry of spec.versions. Its schema has a single property
// named after the version, so a test can tell which schema was used.
func crdVersion(name, fields string) string {
	return "  - name: " + name + `
    schema:
      openAPIV3Schema:
        type: object
        properties:
          only-in-` + name + `:
            type: string
` + fields
}

func TestGenerateUsesThePreferredVersion(t *testing.T) {
	const served, retired = "    served: true\n", "    served: false\n"

	tests := []struct {
		name     string
		versions []string
		want     string
	}{
		{
			// gatekeeper's Provider
			name: "oldest first and deprecated",
			versions: []string{
				crdVersion("v1alpha1", served+"    storage: false\n    deprecated: true\n"),
				crdVersion("v1beta1", served+"    storage: true\n"),
			},
			want: "v1beta1",
		},
		{
			name:     "newest first",
			versions: []string{crdVersion("v1", served), crdVersion("v1beta1", served)},
			want:     "v1",
		},
		{
			// istio's Telemetry stores v1alpha1 and serves v1
			name: "storage version is older",
			versions: []string{
				crdVersion("v1alpha1", served+"    storage: true\n"),
				crdVersion("v1", served+"    storage: false\n"),
			},
			want: "v1",
		},
		{
			name:     "stable before a later alpha",
			versions: []string{crdVersion("v2alpha1", served), crdVersion("v1", served)},
			want:     "v1",
		},
		{
			name:     "numbers are not compared as text",
			versions: []string{crdVersion("v1beta2", served), crdVersion("v1beta10", served)},
			want:     "v1beta10",
		},
		{
			name:     "newest is not served",
			versions: []string{crdVersion("v1beta1", served), crdVersion("v1beta2", served), crdVersion("v1", retired)},
			want:     "v1beta2",
		},
		{
			name:     "served is missing",
			versions: []string{crdVersion("v1beta1", ""), crdVersion("v1", "")},
			want:     "v1",
		},
		{
			name:     "served is missing on one version",
			versions: []string{crdVersion("v1beta1", served), crdVersion("v1", "")},
			want:     "v1",
		},
		{
			name:     "two stable versions",
			versions: []string{crdVersion("v1", served), crdVersion("v2", served)},
			want:     "v2",
		},
		{
			// the API server prefers it too, deprecated only adds a warning
			name:     "highest version is deprecated",
			versions: []string{crdVersion("v1beta1", served), crdVersion("v1", served+"    deprecated: true\n")},
			want:     "v1",
		},
		{
			name:     "first version has no name",
			versions: []string{crdVersion("", served), crdVersion("v1beta1", served)},
			want:     "v1beta1",
		},
		{
			// a name that is not like v1 sorts after an empty one
			name:     "last version has no name",
			versions: []string{crdVersion("stable", served), crdVersion("", served)},
			want:     "stable",
		},
	}

	head, _, _ := strings.Cut(retiredFirstVersionCRD, "  - name: ")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			comp, err := Generate(head + strings.Join(tt.versions, ""))
			if err != nil {
				t.Fatalf("Generate returned an error: %v", err)
			}
			if want := "longhorn.io/" + tt.want; comp.Component.Version != want {
				t.Errorf("component version = %q, want %q", comp.Component.Version, want)
			}
			if want := `"only-in-` + tt.want + `"`; !strings.Contains(comp.Component.Schema, want) {
				t.Errorf("component schema is not the one of %s:\n%s", tt.want, comp.Component.Schema)
			}
		})
	}
}

func TestGenerateReportsAMissingVersionName(t *testing.T) {
	head, _, _ := strings.Cut(retiredFirstVersionCRD, "  - name: ")
	if _, err := Generate(head + crdVersion("", "    served: true\n")); err == nil {
		t.Error("Generate returned no error for a CRD whose only version has no name")
	}
}
