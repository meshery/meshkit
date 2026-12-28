package converter_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshery/meshkit/converter"
	"helm.sh/helm/v3/pkg/action"
)

// An exported chart must pass the same check as "helm lint".
func TestHelmConverter_ChartPassesLint(t *testing.T) {
	sample, err := os.ReadFile("./samples/edge-firewall-relationship.yml")
	if err != nil {
		t.Fatalf("failed to read the design: %v", err)
	}

	tests := []struct{ name, designName string }{
		{"sample design", "Edge-Firewall-relationship"},
		// Helm doesn't allow a slash in a chart name.
		{"name that has to be sanitized", "Team/Web_Shop Demo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			design := strings.Replace(string(sample), "name: Edge-Firewall-relationship", "name: "+tt.designName, 1)
			if !strings.Contains(design, "name: "+tt.designName) {
				t.Fatalf("failed to set the design name to %q", tt.designName)
			}

			chartData, err := (&converter.HelmConverter{}).Convert(design)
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
		})
	}
}
