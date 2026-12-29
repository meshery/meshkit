package kubernetes

import (
	"os"
	"path/filepath"

	"github.com/meshery/meshkit/utils"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
)

func GetManifestsFromHelm(url string) (string, error) {
	return manifestsFromHelm(url, fetchHelmChart)
}

// GetManifestsFromHelmPublicOnly is GetManifestsFromHelm with the guarded
// downloader: the chart URL, and every redirect from it, must point to a
// public address unless MESHKIT_ALLOWED_INTERNAL_HOSTS allows it.
func GetManifestsFromHelmPublicOnly(url string) (string, error) {
	// A private directory ensures every call checks the destination and never
	// reuses another chart with the same file name.
	dir, err := os.MkdirTemp("", "meshkit-helm-")
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	chartLocation := filepath.Join(dir, "chart.tgz")
	if err := utils.DownloadFilePublicOnly(chartLocation, url); err != nil {
		return "", ErrApplyHelmChart(err)
	}
	loaded, err := loader.Load(chartLocation)
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}
	return chartManifests(loaded), nil
}

func manifestsFromHelm(url string, fetchChart func(chartURL, downloadPath string) (string, error)) (string, error) {
	chartLocation, err := fetchChart(url, "")
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}

	chart, err := loader.Load(chartLocation)
	if err != nil {
		return "", ErrApplyHelmChart(err)
	}
	return chartManifests(chart), nil
}

func chartManifests(chart *chart.Chart) string {
	manifests := ""
	for _, crdobject := range chart.CRDObjects() {
		manifests += "\n---\n"
		manifests += string(crdobject.File.Data)
	}
	return manifests
}
