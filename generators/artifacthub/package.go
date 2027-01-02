package artifacthub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/component"
	"github.com/meshery/meshkit/utils/manifests"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta2/model"
	_component "github.com/meshery/schemas/models/v1beta3/component"
	"gopkg.in/yaml.v2"
)

const ArtifactHubAPIEndpoint = "https://artifacthub.io/api/v1"
const ArtifactHubChartUrlFieldName = "content_url"
const AhHelmExporterEndpoint = ArtifactHubAPIEndpoint + "/helm-exporter"

// internal representation of artifacthub package
// it contains information we need to identify a package using ArtifactHub API
type AhPackage struct {
	Name              string `yaml:"name"`
	Repository        string `yaml:"repository"`
	Organization      string `yaml:"organization"`
	RepoUrl           string `yaml:"repo_url"`
	ChartUrl          string `yaml:"chart_url"`
	Official          bool   `yaml:"official"`
	VerifiedPublisher bool   `yaml:"verified_publisher"`
	CNCF              bool   `yaml:"cncf"`
	Version           string `yaml:"version"`
}

// GetVersion normalizes the package version the same way the GitHub generator
// does, so the version directory and model.version carry the version the name
// embeds (for example release-v1.7.6-rc1 -> v1.7.6-rc1, helm-k6-operator-3.13.1
// -> 3.13.1) rather than a release tag or chart file name.
func (pkg AhPackage) GetVersion() string {
	return utils.NormalizeVersion(pkg.Version)
}

func (pkg AhPackage) GetSourceURL() string {
	return pkg.ChartUrl
}

func (pkg AhPackage) GetName() string {
	return pkg.Name
}

func (pkg AhPackage) GenerateComponents(group string) ([]_component.ComponentDefinition, error) {
	components := make([]_component.ComponentDefinition, 0)
	// TODO: Move this to the configuration

	if pkg.ChartUrl == "" {
		fmt.Printf("WARN: Skipping package %q due to empty chart URL\n", pkg.Name)
		return components, nil
	}
	if strings.HasPrefix(pkg.ChartUrl, "oci://") {
		// Skip OCI charts for now - return empty components
		// TODO: Implement OCI chart support
		return components, nil
	}
	crds, err := manifests.GetCrdsFromHelm(pkg.ChartUrl)
	if err != nil {
		return components, ErrComponentGenerate(err)
	}
	for _, crd := range crds {
		comp, err := component.Generate(crd)
		if err != nil {
			continue
		}
		pkg.applyModelMetadata(&comp)
		components = append(components, comp)
	}
	return components, nil
}

// applyModelMetadata sets the package-derived fields on a generated component's
// model. It keeps comp.Model.Version in step with GetVersion() (and so with the
// version directory name), so the model version and its directory cannot drift
// apart if the raw package version is ever written back here by mistake.
func (pkg AhPackage) applyModelMetadata(comp *_component.ComponentDefinition) {
	if comp.Model == nil {
		comp.Model = &model.ModelDefinition{}
	}
	if comp.Model.Metadata == nil {
		comp.Model.Metadata = &model.ModelDefinition_Metadata{}
	}
	if comp.Model.Metadata.AdditionalProperties == nil {
		comp.Model.Metadata.AdditionalProperties = make(map[string]interface{})
	}
	comp.Model.Metadata.AdditionalProperties["source_uri"] = pkg.ChartUrl
	comp.Model.Version = pkg.GetVersion()
	comp.Model.Name = pkg.Name
	comp.Model.Category = category.CategoryDefinition{
		Name: "",
	}
	comp.Model.DisplayName = manifests.FormatToReadableString(comp.Model.Name)
}

// function that will take the AhPackage as input and give the helm chart url for that package
func (pkg *AhPackage) UpdatePackageData() error {
	if pkg.ChartUrl != "" {
		return nil
	}
	urlSuffix := "/index.yaml"
	if strings.HasSuffix(pkg.RepoUrl, "/") {
		urlSuffix = "index.yaml"
	}
	charts, err := utils.ReadRemoteFile(pkg.RepoUrl + urlSuffix)
	if err != nil {
		return ErrGetChartUrl(err)
	}
	var out map[string]interface{}
	err = yaml.Unmarshal([]byte(charts), &out)
	if err != nil {
		return ErrGetChartUrl(err)
	}
	entries, ok := out["entries"].(map[interface{}]interface{})
	if entries == nil || !ok {
		return ErrGetChartUrl(fmt.Errorf("Cannot extract chartUrl from repository helm index"))
	}
	pkgEntry, ok := entries[pkg.Name]
	if pkgEntry == nil || !ok {
		return ErrGetChartUrl(fmt.Errorf("Cannot extract chartUrl from repository helm index"))
	}
	chartVersions, ok := pkgEntry.([]interface{})
	if !ok {
		return ErrGetChartUrl(fmt.Errorf("Cannot extract chartUrl from repository helm index"))
	}
	chartUrl, err := selectChartUrl(chartVersions, pkg.Version)
	if err != nil {
		return ErrGetChartUrl(err)
	}

	if strings.HasPrefix(chartUrl, "http") || strings.HasPrefix(chartUrl, "oci://") {
		// URL is already complete (HTTP/HTTPS or OCI)
		pkg.ChartUrl = chartUrl
	} else {
		// Relative URL, prepend the repository URL
		if !strings.HasSuffix(pkg.RepoUrl, "/") {
			pkg.RepoUrl = pkg.RepoUrl + "/"
		}
		chartUrl = fmt.Sprintf("%s%s", pkg.RepoUrl, chartUrl)
	}
	pkg.ChartUrl = chartUrl
	return nil
}

func selectChartUrl(chartVersions []interface{}, version string) (string, error) {
	if len(chartVersions) == 0 {
		return "", fmt.Errorf("Cannot extract chartUrl from repository helm index: no chart versions listed")
	}
	var entry map[interface{}]interface{}
	if version == "" {
		first, ok := chartVersions[0].(map[interface{}]interface{})
		if !ok {
			return "", fmt.Errorf("Cannot extract chartUrl from repository helm index")
		}
		entry = first
	} else {
		want := strings.TrimPrefix(utils.NormalizeVersion(version), "v")
		entry = findChartVersion(chartVersions, func(got string) bool {
			return got == want
		})
		if entry == nil {
			entry = findChartVersion(chartVersions, func(got string) bool {
				return versionSegmentsEqual(got, want)
			})
		}
		if entry == nil {
			return "", fmt.Errorf("Cannot find chart version %s in repository helm index", version)
		}
	}
	urls, ok := entry["urls"].([]interface{})
	if !ok || len(urls) == 0 {
		return "", fmt.Errorf("Cannot extract chartUrl from repository helm index")
	}
	chartUrl, ok := urls[0].(string)
	if !ok || chartUrl == "" {
		return "", fmt.Errorf("Cannot extract chartUrl from repository helm index")
	}
	return chartUrl, nil
}

func findChartVersion(chartVersions []interface{}, matches func(string) bool) map[interface{}]interface{} {
	for _, cv := range chartVersions {
		candidate, ok := cv.(map[interface{}]interface{})
		if !ok {
			continue
		}
		got, _ := candidate["version"].(string)
		if got != "" && matches(strings.TrimPrefix(got, "v")) {
			return candidate
		}
	}
	return nil
}

func versionSegmentsEqual(a, b string) bool {
	aRelease, aSuffix := splitVersionSuffix(a)
	bRelease, bSuffix := splitVersionSuffix(b)
	if aSuffix != bSuffix {
		return false
	}
	aParts := strings.Split(aRelease, ".")
	bParts := strings.Split(bRelease, ".")
	if len(aParts) != len(bParts) {
		return false
	}
	for i := range aParts {
		if isDigits(aParts[i]) && isDigits(bParts[i]) {
			if trimLeadingZeros(aParts[i]) != trimLeadingZeros(bParts[i]) {
				return false
			}
			continue
		}
		if aParts[i] != bParts[i] {
			return false
		}
	}
	return true
}

func splitVersionSuffix(version string) (string, string) {
	if i := strings.IndexAny(version, "-+"); i >= 0 {
		return version[:i], version[i:]
	}
	return version, ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func trimLeadingZeros(s string) string {
	trimmed := strings.TrimLeft(s, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

func (pkg *AhPackage) Validator() {

}

// GetAllAhHelmPackages returns a list of all AhPackages and is super slow to avoid rate limits.
func GetAllAhHelmPackages() ([]AhPackage, error) {
	pkgs := make([]AhPackage, 0)
	resp, err := http.Get(AhHelmExporterEndpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		err = fmt.Errorf("status code %d for %s", resp.StatusCode, AhHelmExporterEndpoint)
		return nil, ErrGetAllHelmPackages(err)
	}
	var res []map[string]interface{}
	err = json.NewDecoder(resp.Body).Decode(&res)
	if err != nil {
		return nil, err
	}
	for _, p := range res {
		name := p["name"].(string)
		repo := p["repository"].(map[string]interface{})["name"].(string)
		url := fmt.Sprintf("https://artifacthub.io/api/v1/packages/helm/%s/%s", repo, name)
		resp, err := http.Get(url)
		if err != nil {
			fmt.Println(err)
			continue
		}
		if resp.StatusCode != 200 {
			err = fmt.Errorf("status code %d for %s", resp.StatusCode, url)
			fmt.Println(err)
			_ = resp.Body.Close()
			continue
		}
		var res map[string]interface{}
		err = json.NewDecoder(resp.Body).Decode(&res)
		_ = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			continue
		}

		pkgs = append(pkgs, *parseArtifacthubResponse(res))
		time.Sleep(500 * time.Millisecond)
	}
	return pkgs, nil
}

func parseArtifacthubResponse(response map[string]interface{}) *AhPackage {
	verified := false
	cncf := false
	official := false
	name, _ := response["name"].(string)
	version, _ := response["version"].(string)
	repository, ok := response["repository"].(map[string]interface{})
	var repoName, repoURL string

	if ok {
		if repository["name"] != nil {
			repoName = repository["name"].(string)
		}
		if repository["verified_publisher"] != nil {
			verified = repository["verified_publisher"].(bool)
		}
		if repository["official"] != nil {
			official = repository["official"].(bool)
		}
		if repository["cncf"] != nil {
			cncf = response["repository"].(map[string]interface{})["cncf"].(bool)
		}

		if repository["url"] != nil {
			repoURL = repository["url"].(string)
		}
	}

	return &AhPackage{
		Name:              name,
		Version:           version,
		Repository:        repoName,
		RepoUrl:           repoURL,
		VerifiedPublisher: verified,
		CNCF:              cncf,
		Official:          official,
	}
}
