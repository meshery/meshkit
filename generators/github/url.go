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
	"regexp"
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
	if utils.IsZip(downloadfilePath) || isEmptyZip(downloadfilePath) {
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

// isEmptyZip reports whether the file is a zip without entries. Such a zip has
// only the end of central directory record, which utils.IsZip does not recognize.
func isEmptyZip(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()

	signature := make([]byte, 4)
	_, err = io.ReadFull(file, signature)
	return err == nil && string(signature) == "PK\x05\x06"
}

// convertArchive converts the files at the top level of an unpacked archive,
// every Helm chart, once and as a directory, and the YAML and JSON files in
// folders. Of a file in a folder and of a chart in a folder below the top level,
// only the CRDs and OpenAPI documents are kept.
//
// An entry that cannot be converted is reported and skipped, at the top level (a
// README, a LICENSE, a file that is not valid YAML) as in a folder, and so is a
// folder that cannot be read. Nothing of a skipped entry is written. The first
// such error is returned only when the archive gave no output at all. Nothing
// is written to w on an error.
func convertArchive(w io.Writer, root string) error {
	root = filepath.Clean(root)
	var skippedErr error
	skip := func(path string, err error) {
		// The path in the archive says which entry it was: the directory the
		// archive was unpacked into does not outlive the import. A chart at the
		// root of the archive is ".".
		name, relErr := filepath.Rel(root, path)
		if relErr != nil {
			name = path
		}
		fmt.Printf("skipped archive entry %q: %s\n", name, err)
		if skippedErr == nil {
			skippedErr = err
		}
	}
	var manifest bytes.Buffer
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

		if nested {
			var content []byte
			if isChart {
				var output bytes.Buffer
				err = helm.ConvertToK8sManifest(path, "", &output)
				content = output.Bytes()
			} else if content, err = os.ReadFile(path); err != nil {
				err = utils.ErrReadFile(err, path)
			}
			if err == nil {
				content, err = readCRDsAndOpenAPI(content)
				manifest.Write(content)
			}
			if err != nil {
				skip(path, err)
			}
			return next
		}

		// Each entry is converted into a buffer of its own, so that nothing of
		// an entry that cannot be read gets into the manifest.
		var entry bytes.Buffer
		if err := helm.ConvertToK8sManifest(path, "", &entry); err != nil {
			skip(path, err)
			return next
		}
		manifest.Write(entry.Bytes())
		// A file written to w after a chart, from this archive or later in a
		// repository walk, must start a new document.
		if isChart && entry.Len() > 0 {
			manifest.WriteString("---\n")
		}
		return next
	})
	if err != nil {
		return err
	}
	if manifest.Len() == 0 {
		if skippedErr != nil {
			return skippedErr
		}
		return ErrNoComponentsInArchive()
	}
	if _, err := w.Write(manifest.Bytes()); err != nil {
		return utils.ErrWriteFile(err, root)
	}
	return nil
}

// documentSeparator matches the "---" that starts a YAML document. Content or a
// comment can follow it on the same line. A "---" at the start of a line is never
// part of a value, because YAML does not allow it there.
var documentSeparator = regexp.MustCompile(`(?m)^---(?:[ \t\r]|$)`)

// readCRDsAndOpenAPI returns the CRDs and the OpenAPI documents of a manifest.
// GenerateComponents reads whatever is not a CRD as OpenAPI and fails the whole
// package if it cannot, so any other document is left out.
//
// An error is about what could not be read. The documents returned with it are
// still good.
func readCRDsAndOpenAPI(manifest []byte) ([]byte, error) {
	var documents bytes.Buffer
	var unreadable []error
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var node yaml.Node
		if err := decoder.Decode(&node); err == io.EOF {
			return documents.Bytes(), errors.Join(unreadable...)
		} else if err != nil {
			separators := documentSeparator.FindAllIndex(manifest, -1)
			if len(separators) == 0 || len(separators) == 1 && separators[0][0] == 0 {
				return documents.Bytes(), errors.Join(append(unreadable, utils.ErrDecodeYaml(err))...)
			}
			// The decoder cannot continue after a syntax error, so start over
			// and read each document on its own. A document keeps its separator:
			// without it, content that is not valid on that line could be read.
			documents.Reset()
			unreadable = nil
			start, line := 0, 1
			for _, separator := range append(separators, []int{len(manifest)}) {
				next := separator[0]
				content, err := readCRDsAndOpenAPI(manifest[start:next])
				documents.Write(content)
				if err != nil {
					unreadable = append(unreadable, fmt.Errorf("in the document that starts at line %d: %w", line, err))
				}
				line += bytes.Count(manifest[start:next], []byte("\n"))
				start = next
			}
			return documents.Bytes(), errors.Join(unreadable...)
		}
		var value any
		if err := node.Decode(&value); err != nil {
			unreadable = append(unreadable, utils.ErrDecodeYaml(err))
			continue
		}
		doc, _ := value.(map[string]any)
		isCRD := doc["kind"] == "CustomResourceDefinition"
		if _, isOpenAPI := doc["openapi"].(string); !isCRD && !isOpenAPI {
			continue
		}
		resource, err := yamlwrite.Marshal(doc, 2)
		if err == nil && !isCRD {
			_, err = component.GenerateFromOpenAPI(string(resource), GitHubPackage{})
		}
		if err != nil {
			unreadable = append(unreadable, err)
			continue
		}
		documents.Write(resource)
		documents.WriteString("\n---\n")
	}
}
