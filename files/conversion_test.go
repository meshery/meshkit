package files

import (
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
)

func TestConvertHelmChartToKubernetesManifestInvalidInput(t *testing.T) {
	var typedNil *chart.Chart

	tests := []struct {
		name string
		file IdentifiedFile
	}{
		{name: "nil", file: IdentifiedFile{ParsedFile: nil}},
		{name: "wrong type", file: IdentifiedFile{ParsedFile: "not a chart"}},
		{name: "typed nil", file: IdentifiedFile{ParsedFile: typedNil}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest, err := ConvertHelmChartToKubernetesManifest(tt.file)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), "failed to get *chart.Chart") {
				t.Fatalf("unexpected error: %v", err)
			}
			if manifest != "" {
				t.Fatalf("expected an empty manifest, got %q", manifest)
			}
		})
	}
}

func TestConvertDockerComposeToKubernetesManifestInvalidInput(t *testing.T) {
	_, err := ConvertDockerComposeToKubernetesManifest(IdentifiedFile{ParsedFile: nil})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get ParsedCompose") {
		t.Fatalf("unexpected error: %v", err)
	}
}
