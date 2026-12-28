package github

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	// "github.com/meshery/meshkit/files"
	"github.com/meshery/meshkit/generators/models"
	"github.com/meshery/meshkit/internal/yamlwrite"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/component"
	"github.com/meshery/meshkit/utils/helm"
	// "k8s.io/apimachinery/pkg/util/validation/field"
	"go.yaml.in/yaml/v3"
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
	extract := utils.ExtractTarGz
	if utils.IsZip(downloadfilePath) {
		extract = utils.ExtractZip
	} else if !utils.IsTarGz(downloadfilePath) {
		// If it is not an archive/zip, then the file itself is to be processed.
		return utils.ProcessContent(downloadfilePath, func(path string) error {
			return helm.ConvertToK8sManifest(path, "", w)
		})
	}

	// The download can be in downloadDirPath itself. Next to the unpacked files
	// it would be loaded as a file of a chart at the root of the archive, and
	// Helm rejects a chart with a file over 5 MiB.
	unpackDirPath, err := os.MkdirTemp(downloadDirPath, "unpacked-")
	if err != nil {
		return utils.ErrCreateDir(err, downloadDirPath)
	}
	if err := extract(unpackDirPath, downloadfilePath); err != nil {
		return err
	}
	return convertArchive(w, unpackDirPath)
}

// convertArchive converts the files at the top level of an unpacked archive,
// every Helm chart, once and as a directory, and the YAML and JSON files in
// folders that hold a CRD or an OpenAPI document.
//
// A file in a folder, a chart in a folder below the top level, or a folder that
// cannot be read is reported and skipped. Its error is returned only when the
// archive gave no output at all.
func convertArchive(w io.Writer, root string) error {
	root = filepath.Clean(root)
	var skippedErr error
	skip := func(path string, err error) {
		fmt.Printf("skipped archive entry %q: %s\n", strings.TrimPrefix(path, root+string(filepath.Separator)), err)
		if skippedErr == nil {
			skippedErr = err
		}
	}
	written, afterChart := false, false
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			skip(path, utils.ErrReadDir(err, path))
			return nil
		}
		nested := path != root && filepath.Dir(path) != root
		isChart := d.IsDir()
		var next error
		if isChart {
			if !helm.IsHelmChart(path) {
				return nil
			}
			next = filepath.SkipDir
		} else if ext := filepath.Ext(path); nested && ext != ".yaml" && ext != ".yml" && ext != ".json" {
			return nil
		}

		// The buffer keeps the output of an entry that fails halfway out of w.
		var entry bytes.Buffer
		if err := helm.ConvertToK8sManifest(path, "", &entry); err != nil {
			if !nested {
				return err
			}
			skip(path, err)
			return next
		}
		if entry.Len() == 0 {
			return next
		}
		if nested && !isChart {
			holds, err := holdsCRDOrOpenAPI(entry.Bytes())
			if err != nil {
				skip(path, err)
			}
			if !holds {
				return nil
			}
		}
		// The output of a chart starts with a separator but does not end with
		// one, so a file after it would continue its last document.
		if afterChart && !isChart {
			if _, err := io.WriteString(w, "---\n"); err != nil {
				return utils.ErrWriteFile(err, path)
			}
		}
		if _, err := w.Write(entry.Bytes()); err != nil {
			return utils.ErrWriteFile(err, path)
		}
		written, afterChart = true, isChart
		return next
	})
	if err != nil || written {
		return err
	}
	if skippedErr != nil {
		return skippedErr
	}
	return errors.New("the archive holds no CRD or OpenAPI document")
}

// holdsCRDOrOpenAPI reports whether any document of a converted file is a CRD
// or an OpenAPI document. It returns an error if such a file also holds a
// document that would fail the whole package, as GenerateComponents reads
// whatever is not a CRD as OpenAPI. Other Kubernetes objects are passed over.
func holdsCRDOrOpenAPI(manifest []byte) (bool, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	holds := false
	var unreadable error
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			return false, utils.ErrDecodeYaml(err)
		}
		if doc["kind"] == "CustomResourceDefinition" {
			holds = true
			continue
		}
		if _, isOpenAPI := doc["openapi"].(string); isOpenAPI {
			holds = true
		} else if doc["apiVersion"] != nil && doc["kind"] != nil {
			continue
		}
		resource, err := yamlwrite.Marshal(doc, 2)
		if err == nil {
			_, err = component.GenerateFromOpenAPI(string(resource), GitHubPackage{})
		}
		if unreadable == nil {
			unreadable = err
		}
	}
	if !holds {
		return false, nil
	}
	return unreadable == nil, unreadable
}
