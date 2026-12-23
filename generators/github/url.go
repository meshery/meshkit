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

// ProcessContent converts the downloaded file into Kubernetes manifests and
// writes them to w. An archive is unpacked into downloadDirPath first, and its
// top-level entries are converted one by one.
//
// An entry of an archive that cannot be read (a README, a LICENSE, a file that
// is not valid YAML) is reported and skipped, as a repository walk does for a
// file, and nothing of it is written. Its error is returned only when the
// archive gave nothing else, so that an import that delivered nothing does not
// look like a success. A file that is not an archive is the only entry, so its
// error is always returned.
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

	var skipped []error
	written := false
	err = utils.ProcessContent(downloadDirPath, func(path string) error {
		// Each entry is converted into a buffer of its own, so that nothing
		// of an entry that fails reaches w.
		var entry bytes.Buffer
		if err := helm.ConvertToK8sManifest(path, "", &entry); err != nil {
			skipped = append(skipped, err)
			return nil
		}
		if entry.Len() == 0 {
			return nil
		}
		if _, err := w.Write(entry.Bytes()); err != nil {
			return utils.ErrWriteFile(err, path)
		}
		written = true
		return nil
	})
	if err != nil {
		return err
	}

	if !written && len(skipped) > 0 {
		return skipped[0]
	}
	for _, skippedErr := range skipped {
		fmt.Println(skippedErr.Error())
	}
	return nil
}
