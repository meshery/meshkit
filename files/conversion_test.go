package files

import (
	"strings"
	"testing"

	"github.com/meshery/schemas/models/core"
	"helm.sh/helm/v3/pkg/chart"
)

// ConvertHelmChartToKubernetesManifest must return an error, not panic, when
// the identified file does not hold a *chart.Chart. The type check compared
// the asserted pointer with nil, which is always nil when the assertion
// fails, so the check never fired and a nil chart reached helm.
func TestConvertHelmChartToKubernetesManifest_RejectsNonChart(t *testing.T) {
	cases := []struct {
		name    string
		parsed  interface{}
		wantErr string
	}{
		{"nil parsed file", nil, "failed to get"},
		{"wrong type", "not a chart", "failed to get"},
		{"typed nil chart", (*chart.Chart)(nil), "failed to get"},
		{"chart without metadata", &chart.Chart{}, "no metadata"},
		// A chart with empty metadata passes the metadata guard. Helm then
		// rejects it because the release name, taken from the chart name, is empty.
		{"chart with empty metadata", &chart.Chart{Metadata: &chart.Metadata{}}, "no name provided"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ConvertHelmChartToKubernetesManifest panicked: %v", r)
				}
			}()
			out, err := ConvertHelmChartToKubernetesManifest(IdentifiedFile{Type: core.HelmChart, ParsedFile: tc.parsed})
			if err == nil {
				t.Fatalf("expected an error, got manifest %q", out)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestConvertHelmChartToKubernetesManifest_RendersChart(t *testing.T) {
	ch := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "demo", Version: "0.1.0"},
		Templates: []*chart.File{{
			Name: "templates/configmap.yaml",
			Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\n"),
		}},
	}
	out, err := ConvertHelmChartToKubernetesManifest(IdentifiedFile{Type: core.HelmChart, ParsedFile: ch})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "kind: ConfigMap") {
		t.Fatalf("expected rendered ConfigMap, got %q", out)
	}
}

func TestConvertDockerComposeToKubernetesManifest_RejectsNonCompose(t *testing.T) {
	_, err := ConvertDockerComposeToKubernetesManifest(IdentifiedFile{ParsedFile: "not a compose file"})
	if err == nil {
		t.Fatal("expected an error for a parsed file that is not a ParsedCompose")
	}
	if !strings.Contains(err.Error(), "ParsedCompose") {
		t.Fatalf("expected error to name ParsedCompose, got %v", err)
	}
}
