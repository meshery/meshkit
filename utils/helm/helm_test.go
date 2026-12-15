package helm

import (
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
)

// chartWithKubeVersion returns a chart whose only template prints the
// Kubernetes version it is rendered for.
func chartWithKubeVersion(constraint string) *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "0.1.0", KubeVersion: constraint},
		Templates: []*chart.File{{
			Name: "templates/pdb.yaml",
			Data: []byte(`apiVersion: {{ if semverCompare ">=1.21-0" .Capabilities.KubeVersion.Version }}policy/v1{{ else }}policy/v1beta1{{ end }}
kind: PodDisruptionBudget
metadata:
  name: demo
  annotations:
    version: {{ .Capabilities.KubeVersion.Version | quote }}
    major: {{ .Capabilities.KubeVersion.Major | quote }}
    minor: {{ .Capabilities.KubeVersion.Minor | quote }}
`),
		}},
	}
}

func TestDryRunHelmChartKubeVersion(t *testing.T) {
	tests := []struct {
		name       string
		constraint string
		requested  string
		want       []string
	}{
		{name: "no constraint renders current APIs", want: []string{"apiVersion: policy/v1\n"}},
		{name: "lower bound is not the target version", constraint: ">=1.16.0-0", want: []string{"apiVersion: policy/v1\n"}},
		{name: "caret lower bound is not the target version", constraint: "^1.8.0-0", want: []string{"apiVersion: policy/v1\n"}},
		{name: "exclusive upper bound still renders", constraint: "< 1.22.0-0", want: []string{`version: "v1.21.0"`, `minor: "21"`}},
		{name: "range uses a version inside it", constraint: ">=1.19.0-0 <1.21.0-0", want: []string{`version: "v1.20.0"`, "policy/v1beta1"}},
		{name: "exact patch version", constraint: "1.24.3", want: []string{`version: "v1.24.3"`, `minor: "24"`}},
		{name: "exact prerelease", constraint: "1.31.0-rc.1", want: []string{`version: "v1.31.0-rc.1"`, `major: "1"`, `minor: "31"`}},
		{name: "exact prerelease with prefix", constraint: "v1.31.0-rc.1", want: []string{`version: "v1.31.0-rc.1"`, `major: "1"`, `minor: "31"`}},
		{name: "chart newer than the default", constraint: ">=1.99.0-0", want: []string{`version: "v1.99.0"`}},
		{name: "requested version is used", constraint: ">=1.16.0-0", requested: "v1.27.4", want: []string{`version: "v1.27.4"`, `minor: "27"`}},
		{name: "requested version with a vendor suffix", constraint: ">=1.16.0", requested: "v1.27.4-eks-123", want: []string{`version: "v1.27.4"`}},
		{name: "requested version the chart rejects", constraint: "<1.25.0-0", requested: "v1.27.4", want: []string{`version: "v1.24.0"`}},
		{name: "large allowed request wins", constraint: ">=1.25.0", requested: "v1.300.4", want: []string{`version: "v1.300.4"`}},
		{name: "large rejected request reaches older releases", constraint: "<1.25.0", requested: "v1.300.0", want: []string{`version: "v1.24.0"`, `minor: "24"`}},
		{name: "fallback search skips oversized minors", constraint: "<1.290.0", requested: "v1.300.0", want: []string{`version: "v1.255.0"`}},
		{name: "named patch is newer than an allowed older minor", constraint: "<1.21.0 || 1.30.5", want: []string{`version: "v1.30.5"`, `minor: "30"`, "apiVersion: policy/v1\n"}},
		{name: "named patch is found anywhere in the constraint", constraint: "1.30.5 || <1.21.0", want: []string{`version: "v1.30.5"`}},
		{name: "range inside one minor", constraint: ">=1.24.3 <1.25.0", want: []string{`version: "v1.24.3"`}},
		{name: "range inside one minor rejects its upper bound", constraint: ">=1.30.5 <1.31.0", want: []string{`version: "v1.30.5"`, `minor: "30"`}},
		{name: "range inside one minor excludes its lower bound", constraint: ">1.24.3 <1.25.0", want: []string{`version: "v1.24.4"`, `minor: "24"`}},
		{name: "range skips an excluded patch", constraint: ">1.24.3 !=1.24.4 <1.25.0", want: []string{`version: "v1.24.5"`}},
		{name: "excluded lower bound newer than the default", constraint: ">1.99.3", want: []string{`version: "v1.99.4"`}},
		{name: "unnamed release is preferred over a named prerelease", constraint: ">1.24.3 <=1.25.0-0", want: []string{`version: "v1.24.4"`}},
		{name: "unnamed patch is not preferred over a named version", constraint: "~1.24.3", want: []string{`version: "v1.24.3"`}},
		{name: "bounded range newer than the default", constraint: ">=1.99.0 <1.101.0", want: []string{`version: "v1.99.0"`}},
		{name: "release is preferred over a newer prerelease", constraint: "<=1.33.0-0", want: []string{`version: "v1.32.0"`}},
		{name: "named version newer than the request is not preferred", constraint: "<1.25.0 || 1.30.5", requested: "v1.28.0", want: []string{`version: "v1.24.0"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DryRunHelmChart(chartWithKubeVersion(tt.constraint), tt.requested)
			if err != nil {
				t.Fatalf("DryRunHelmChart() error = %v", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(string(got), want) {
					t.Errorf("manifest does not contain %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestDryRunHelmChartNoUsableKubeVersion(t *testing.T) {
	for _, constraint := range []string{">=1.30.0 <1.30.0", ">1.24.3 <1.24.4"} {
		if _, err := DryRunHelmChart(chartWithKubeVersion(constraint), ""); err == nil {
			t.Errorf("expected an error for %q, which no version satisfies", constraint)
		}
	}
	if _, err := DryRunHelmChart(chartWithKubeVersion(""), "not-a-version"); err == nil {
		t.Error("expected an error for an invalid requested version")
	}
}

func TestKubeVersionOfClientGo(t *testing.T) {
	for version, want := range map[string]string{
		"v0.31.2":                            "v1.31.0",
		"v0.31.2-fork.1":                     "v1.31.0",
		"v0.0.0-20240101000000-abcdefabcdef": fallbackKubeVersion,
		"v11.0.0+incompatible":               fallbackKubeVersion,
		"":                                   fallbackKubeVersion,
	} {
		if got := kubeVersionOfClientGo(version); got != want {
			t.Errorf("kubeVersionOfClientGo(%q) = %q, want %q", version, got, want)
		}
	}
}
