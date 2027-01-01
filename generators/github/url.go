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
	root, err := unpackArchive(downloadDirPath, downloadfilePath)
	if err != nil {
		return err
	}
	if root != "" {
		return convertArchive(w, root, false)
	}
	return utils.ProcessContent(downloadfilePath, func(path string) error {
		return helm.ConvertToK8sManifest(path, "", w)
	})
}

func unpackArchive(downloadDirPath, downloadfilePath string) (string, error) {
	extract := utils.ExtractTarGz
	if utils.IsZip(downloadfilePath) || isEmptyZip(downloadfilePath) {
		extract = utils.ExtractZip
	} else if !utils.IsTarGz(downloadfilePath) {
		return "", nil
	}

	// The download can be in downloadDirPath itself. Next to the unpacked files
	// it would be loaded as a file of a chart at the root of the archive, and
	// Helm rejects a chart with a file over 5 MiB.
	unpackDirPath, err := os.MkdirTemp(downloadDirPath, "unpacked-")
	if err != nil {
		return "", utils.ErrCreateDir(err, downloadDirPath)
	}
	if err := extract(unpackDirPath, downloadfilePath); err != nil {
		_ = os.RemoveAll(unpackDirPath)
		return "", err
	}
	return unpackDirPath, nil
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

// convertArchive filters every level during root discovery. Walking chart
// files individually keeps standalone OpenAPI documents and JSON CRDs visible.
// For direct downloads and explicit paths, Helm converts each chart as a
// directory. Only nested entries are filtered to CRDs and OpenAPI documents.
//
// Read errors during filtering are reported and skipped so usable documents
// survive. The first skipped error is returned only if the archive gave no output.
func convertArchive(w io.Writer, root string, discover bool) error {
	root = filepath.Clean(root)
	var skippedErr error
	skip := func(path string, err error) {
		fmt.Printf("skipped archive entry %q: %s\n", strings.TrimPrefix(path, root+string(filepath.Separator)), err)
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
		filter := discover || (path != root && filepath.Dir(path) != root)
		isChart := d.IsDir()
		var next error
		if isChart {
			if discover || !helm.IsHelmChart(path) {
				return nil
			}
			next = filepath.SkipDir
		} else if filter {
			ext := filepath.Ext(path)
			if discover {
				ext = strings.ToLower(ext)
			}
			if ext != ".yaml" && ext != ".yml" && ext != ".json" {
				return nil
			}
		}

		if filter {
			var content []byte
			if isChart {
				var output bytes.Buffer
				err = helm.ConvertToK8sManifest(path, "", &output)
				content = output.Bytes()
			} else if content, err = os.ReadFile(path); err != nil {
				err = utils.ErrReadFile(err, path)
			}
			if err == nil {
				content, err = readCRDsAndOpenAPI(content, discover)
				manifest.Write(content)
			}
			if err != nil {
				skip(path, err)
			}
			return next
		}

		start := manifest.Len()
		if err := helm.ConvertToK8sManifest(path, "", &manifest); err != nil {
			return err
		}
		// A file written to w after a chart, from this archive or later in a
		// repository walk, must start a new document.
		if isChart && manifest.Len() > start {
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
// GenerateComponents treats every non-CRD as OpenAPI, so unrelated documents
// would produce conversion errors. Discovery also checks for usable output
// here because an empty result can otherwise look like a successful import.
//
// An error is about what could not be read. The documents returned with it are
// still good.
func readCRDsAndOpenAPI(manifest []byte, discover bool) ([]byte, error) {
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
				content, err := readCRDsAndOpenAPI(manifest[start:next], discover)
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
			components, genErr := GitHubPackage{autoDiscover: discover}.generateOpenAPI(string(resource))
			if discover && genErr == nil && len(components) == 0 {
				continue
			}
			err = genErr
		} else if err == nil && discover {
			comp, genErr := component.Generate(string(resource))
			err = genErr
			if err == nil && !validIdentity(comp.Component, true) {
				continue
			}
			if err == nil && strings.TrimSpace(comp.Component.Schema) == "" {
				err = fmt.Errorf("generated component schema is empty")
			}
		}
		if err != nil {
			unreadable = append(unreadable, err)
			continue
		}
		documents.Write(resource)
		documents.WriteString("\n---\n")
	}
}
