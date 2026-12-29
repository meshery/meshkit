package kubernetes

import (
	"helm.sh/helm/v3/pkg/chart/loader"
)

func GetManifestsFromHelm(url string) (string, error) {
	chartLocation, err := fetchHelmChart(url, "")
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}

	chart, err := loader.Load(chartLocation)
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}
	manifests := ""
	for _, crdobject := range chart.CRDObjects() {
		manifests += "\n---\n"
		manifests += string(crdobject.File.Data)
	}
	return manifests, nil
}

// GetManifestsFromHelmPublicOnly is GetManifestsFromHelm with the guarded
// downloader: the chart URL, and every redirect from it, must point to a
// public address unless MESHKIT_ALLOWED_INTERNAL_HOSTS allows it.
func GetManifestsFromHelmPublicOnly(url string) (string, error) {
	chartLocation, err := fetchHelmChartPublicOnly(url, "")
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}

	chart, err := loader.Load(chartLocation)
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}
	manifests := ""
	for _, crdobject := range chart.CRDObjects() {
		manifests += "\n---\n"
		manifests += string(crdobject.File.Data)
	}
	return manifests, nil
}
