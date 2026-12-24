package artifacthub

import "testing"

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
