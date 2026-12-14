package converter_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/meshkit/converter"
	"helm.sh/helm/v3/pkg/action"
)

// An exported chart must pass the same check as "helm lint".
func TestHelmConverter_ChartPassesLint(t *testing.T) {
	design, err := os.ReadFile("./samples/edge-firewall-relationship.yml")
	if err != nil {
		t.Fatalf("failed to read the design: %v", err)
	}

	chartData, err := (&converter.HelmConverter{}).Convert(string(design))
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	chartPath := filepath.Join(t.TempDir(), "chart.tgz")
	if err := os.WriteFile(chartPath, []byte(chartData), 0o600); err != nil {
		t.Fatalf("failed to write the chart: %v", err)
	}

	result := action.NewLint().Run([]string{chartPath}, nil)
	if result.TotalChartsLinted != 1 {
		t.Fatalf("linted %d charts, want 1: %v", result.TotalChartsLinted, result.Errors)
	}
	for _, err := range result.Errors {
		t.Errorf("lint: %v", err)
	}
}
