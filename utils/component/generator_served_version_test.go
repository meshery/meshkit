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

func TestGenerateUsesPreferredDateVersion(t *testing.T) {
	const served, retired = "    served: true\n", "    served: false\n"

	tests := []struct {
		name     string
		versions []string
		want     string
	}{
		{
			// ASO StorageAccount example from #1442
			name:     "oldest date listed first",
			versions: []string{crdVersion("v1api20210401", served), crdVersion("v1api20230101", served)},
			want:     "v1api20230101",
		},
		{
			// ASO ManagedCluster example from #1442
			name:     "newest date listed first",
			versions: []string{crdVersion("v1api20240901", served), crdVersion("v1api20210501", served)},
			want:     "v1api20240901",
		},
		{
			name:     "preview listed before newer stable",
			versions: []string{crdVersion("v1api20200801preview", served), crdVersion("v1api20220401", served)},
			want:     "v1api20220401",
		},
		{
			name:     "stable beats newer preview",
			versions: []string{crdVersion("v1api20220401", served), crdVersion("v1api20240901preview", served)},
			want:     "v1api20220401",
		},
		{
			name:     "newest preview wins when only previews exist",
			versions: []string{crdVersion("v1api20200801preview", served), crdVersion("v1api20240901preview", served)},
			want:     "v1api20240901preview",
		},
		{
			name:     "newer vYYYYMMDD beats older v1apiYYYYMMDD",
			versions: []string{crdVersion("v1api20230101", served), crdVersion("v20250601", served)},
			want:     "v20250601",
		},
		{
			name:     "newer v1apiYYYYMMDD beats older vYYYYMMDD",
			versions: []string{crdVersion("v20220101", served), crdVersion("v1api20240901", served)},
			want:     "v1api20240901",
		},
		{
			name:     "vYYYYMMDD stable beats preview",
			versions: []string{crdVersion("v20250601preview", served), crdVersion("v20250601", served)},
			want:     "v20250601",
		},
		{
			name:     "storage version skipped even when newer",
			versions: []string{crdVersion("v1api20240901storage", served), crdVersion("v1api20210401", served)},
			want:     "v1api20210401",
		},
		{
			name:     "storage version skipped in favor of preview",
			versions: []string{crdVersion("v1api20240901storage", served), crdVersion("v1api20200801preview", served)},
			want:     "v1api20200801preview",
		},
		{
			name:     "vYYYYMMDDstorage skipped",
			versions: []string{crdVersion("v20250601storage", served), crdVersion("v20240901", served)},
			want:     "v20240901",
		},
		{
			name:     "newest stable date is not served",
			versions: []string{crdVersion("v1api20210401", served), crdVersion("v1api20230101", retired)},
			want:     "v1api20210401",
		},
		{
			name:     "same date prefers higher API major",
			versions: []string{crdVersion("v1api20230101", served), crdVersion("v2api20230101", served)},
			want:     "v2api20230101",
		},
		{
			// The calendar date identifies the Azure API release, so a newer date
			// outranks a higher API major prefix.
			name:     "newer date beats higher API major",
			versions: []string{crdVersion("v2api20230101", served), crdVersion("v1api20240901", served)},
			want:     "v1api20240901",
		},
		{
			name:     "same date prefers unprefixed vYYYYMMDD",
			versions: []string{crdVersion("v1api20230101", served), crdVersion("v20230101", served)},
			want:     "v20230101",
		},
		{
			name:     "falls back to served storage version when no other is served",
			versions: []string{crdVersion("v1api20200101", retired), crdVersion("v1api20210401storage", served)},
			want:     "v1api20210401storage",
		},
		{
			name:     "newest storage version wins when only storage versions are served",
			versions: []string{crdVersion("v1api20200101storage", served), crdVersion("v1api20240901storage", served)},
			want:     "v1api20240901storage",
		},
		{
			name:     "storage version skipped over empty-name entry",
			versions: []string{crdVersion("v1api20210401storage", served), crdVersion("", served)},
			want:     "v1api20210401storage",
		},
		{
			name:     "empty-name entry before storage version still selects storage",
			versions: []string{crdVersion("", served), crdVersion("v1api20210401storage", served)},
			want:     "v1api20210401storage",
		},
		{
			name:     "invalid calendar date is not ranked as a date version",
			versions: []string{crdVersion("v1api20231345", served), crdVersion("v1api20210401", served)},
			want:     "v1api20210401",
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

func TestGenerateReportsMissingNameAfterUnservedVersion(t *testing.T) {
	head, _, _ := strings.Cut(retiredFirstVersionCRD, "  - name: ")
	crd := head + crdVersion("v1", "    served: false\n") + crdVersion("", "    served: true\n")
	if _, err := Generate(crd); err == nil {
		t.Error("Generate returned no error for an unserved version followed by a served version with no name")
	}
}

func TestCompareCRDVersionsIsTransitive(t *testing.T) {
	versions := []string{
		"v1",
		"v20220101",
		"v1api20240901",
		"v2api20230101",
		"v1api20250101preview",
		"v1api20240901storage",
		"v20250601storage",
		"v1beta1",
		"v1alpha1",
		"custom",
	}
	for _, s := range []string{"v1api20240901storage", "v20250601storage"} {
		for _, other := range []string{"v1api20200801preview", "v1alpha1", "custom"} {
			if got := compareCRDVersions(s, other); got >= 0 {
				t.Errorf("expected storage version %q to rank below %q, got %d", s, other, got)
			}
		}
	}
	for _, a := range versions {
		if got := compareCRDVersions(a, a); got != 0 {
			t.Errorf("compareCRDVersions(%q, %q) = %d, want 0", a, a, got)
		}
		for _, b := range versions {
			ab := compareCRDVersions(a, b)
			ba := compareCRDVersions(b, a)
			if (ab > 0 && ba >= 0) || (ab < 0 && ba <= 0) || (ab == 0 && ba != 0) {
				t.Errorf("antisymmetry violated: cmp(%q,%q)=%d, cmp(%q,%q)=%d", a, b, ab, b, a, ba)
			}
			for _, c := range versions {
				bc := compareCRDVersions(b, c)
				ac := compareCRDVersions(a, c)
				if ab > 0 && bc > 0 && ac <= 0 {
					t.Errorf("transitivity violated: %q > %q > %q but cmp(%q,%q)=%d", a, b, c, a, c, ac)
				}
			}
		}
	}
}
