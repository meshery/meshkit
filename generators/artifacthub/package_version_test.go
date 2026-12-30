package artifacthub

import (
	"testing"

	_component "github.com/meshery/schemas/models/v1beta3/component"
)

// A package's version is used both as the model's version and as the name of
// the version directory the model is generated into (registry.createVersioned
// DirectoryForModelAndComp reads pkg.GetVersion()). ArtifactHub hands back
// release tags and chart file names, so GetVersion must normalize them to the
// version they carry, the same contract the GitHub generator already follows.
// Without that, a package version such as release-v1.7.6-rc1 is written
// verbatim and ranks ahead of real numeric versions.
func TestAhPackageGetVersionNormalizesEmbeddedVersion(t *testing.T) {
	cases := []struct {
		name, version, want string
	}{
		{"chart file name with version suffix", "azureserviceoperator_customresourcedefinitions_v2.14.0.yaml", "v2.14.0"},
		{"release tag prefix", "release-v1.7.6-rc1", "v1.7.6-rc1"},
		{"helm chart name", "helm-k6-operator-3.13.1", "3.13.1"},
		{"tgz asset", "ondat-operator-0.7.4.tgz", "0.7.4"},
		{"bare release prefix", "release-0.25.6", "0.25.6"},
		{"already a clean version", "v1.7.7-rc1", "v1.7.7-rc1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := AhPackage{Version: tc.version}
			if got := pkg.GetVersion(); got != tc.want {
				t.Errorf("GetVersion() = %q, want %q (from raw version %q)", got, tc.want, tc.version)
			}
		})
	}
}

// GenerateComponents writes GetVersion() into comp.Model.Version, the same value
// that names the version directory. applyModelMetadata carries that assignment,
// so this pins it: a generated component's model version must be the normalized
// version, not the raw package version, or the two would drift apart again.
func TestApplyModelMetadataNormalizesModelVersion(t *testing.T) {
	pkg := AhPackage{
		Name:     "k6-operator",
		ChartUrl: "https://example.test/charts/helm-k6-operator-3.13.1.tgz",
		Version:  "release-v1.7.6-rc1",
	}

	comp := _component.ComponentDefinition{
		Component: _component.Component{Version: "monitor.azure.com/v1api20210401"},
	}
	pkg.applyModelMetadata(&comp)

	if comp.Model == nil {
		t.Fatal("applyModelMetadata left comp.Model nil")
	}
	if got, want := comp.Model.Version, "v1.7.6-rc1"; got != want {
		t.Errorf("comp.Model.Version = %q, want %q (normalized from %q)", got, want, pkg.Version)
	}
	if got, want := comp.Model.Version, pkg.GetVersion(); got != want {
		t.Errorf("comp.Model.Version = %q, want GetVersion() = %q", got, want)
	}
	if got, want := comp.Model.Name, "monitor.azure.com"; got != want {
		t.Errorf("comp.Model.Name = %q, want %q", got, want)
	}
	if got, want := comp.Model.DisplayName, "Monitor Azure"; got != want {
		t.Errorf("comp.Model.DisplayName = %q, want %q", got, want)
	}
}
