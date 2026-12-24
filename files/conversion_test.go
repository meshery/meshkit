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
	cases := map[string]interface{}{
		"nil parsed file":        nil,
		"wrong type":             "not a chart",
		"typed nil chart":        (*chart.Chart)(nil),
		"chart without metadata": &chart.Chart{},
	}
	for name, parsed := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ConvertHelmChartToKubernetesManifest panicked: %v", r)
				}
			}()
			out, err := ConvertHelmChartToKubernetesManifest(IdentifiedFile{Type: core.HelmChart, ParsedFile: parsed})
			if err == nil {
				t.Fatalf("expected an error, got manifest %q", out)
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
