package github

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	// "github.com/meshery/meshkit/files"
	"github.com/meshery/meshkit/generators/models"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/helm"
	// "k8s.io/apimachinery/pkg/util/validation/field"
)

type URL struct {
	URL         *url.URL
	PackageName string
}

// < http/https://url/version>
//close the descriptors

func (u URL) GetContent() (models.Package, error) {
	// Download and unpack into a directory of this package's own, never
	// straight into the shared system temp directory: anything already there
	// must not be read as part of the package, and nothing is left behind.
	workDir, err := os.MkdirTemp("", "meshkit-github-url-")
	if err != nil {
		return nil, utils.ErrCreateDir(err, os.TempDir())
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	url := u.URL.String()

	version := url[strings.LastIndex(url, "/")+1:]
	// url, _ = strings.CutSuffix(url, "/"+version)

	downloadfilePath := filepath.Join(workDir, utils.GetRandomAlphabetsOfDigit(6))
	err = utils.DownloadFile(downloadfilePath, url)
	if err != nil {
		return nil, err
	}

	var manifest bytes.Buffer

	// process manifest files
	if strings.HasSuffix(url, ".yml") || strings.HasSuffix(url, ".yaml") {
		data, err := os.ReadFile(downloadfilePath)
		if err != nil {
			return nil, fmt.Errorf("failed to read file %s: %w", downloadfilePath, err)
		}
		manifest.Write(data)
	} else if err = ProcessContent(&manifest, workDir, downloadfilePath); err != nil {
		// process helm
		return nil, err
	}

	return GitHubPackage{
		Name:      u.PackageName,
		manifest:  manifest.Bytes(),
		version:   version,
		SourceURL: u.URL.String(),
	}, nil
}

func ProcessContent(w io.Writer, downloadDirPath, downloadfilePath string) error {
	var err error
	if utils.IsTarGz(downloadfilePath) {
		err = utils.ExtractTarGz(downloadDirPath, downloadfilePath)
	} else if utils.IsZip(downloadfilePath) {
		err = utils.ExtractZip(downloadDirPath, downloadfilePath)
	} else {
		// If it is not an archive/zip, then the file itself is to be processed.
		downloadDirPath = downloadfilePath
	}

	if err != nil {
		return err
	}

	err = utils.ProcessContent(downloadDirPath, func(path string) error {

		err = helm.ConvertToK8sManifest(path, "", w)
		if err != nil {
			return err
		}
		return nil
	})

	if err != nil {
		return err
	}
	return nil
}
