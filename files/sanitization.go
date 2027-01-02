package files

import (
	"archive/zip"
	"bytes"
	"encoding/json"

	"fmt"
	"io"

	"os"
	"path/filepath"
	"strings"

	"github.com/meshery/meshkit/utils"

	"gopkg.in/yaml.v3"
)

type SanitizedFile struct {
	FileExt  string
	FileName string
	RawData  []byte
	// incase of bundle like tar
	ExtractedContentPath string
}

// ValidIacExtensions uses filepath.Ext keys. For compound archive names,
// look up the final extension only.
var ValidIacExtensions = map[string]bool{
	".yml":  true,
	".yaml": true,
	".json": true,
	".tar":  true,
	".zip":  true,
	".gz":   true,
	".tgz":  true,
}

func SanitizeFile(data []byte, fileName string, tempDir string, validExts map[string]bool) (SanitizedFile, error) {

	ext := filepath.Ext(fileName)

	// 1. Check if file has supported  extension
	if !validExts[ext] && !validExts[filepath.Ext(strings.TrimSuffix(fileName, ".gz"))] {
		return SanitizedFile{}, ErrUnsupportedExtension(fileName, ext, validExts)
	}
	switch ext {

	case ".yml", ".yaml":
		err := IsValidYaml(data)
		if err != nil {
			return SanitizedFile{}, ErrInvalidYaml(fileName, err)
		}

		return SanitizedFile{
			FileExt:  ext,
			FileName: fileName,
			RawData:  data,
		}, nil

	case ".json":

		err := IsValidJson(data)
		if err != nil {
			return SanitizedFile{}, ErrInvalidJson(fileName, err)
		}

		return SanitizedFile{
			FileExt:  ext,
			RawData:  data,
			FileName: fileName,
		}, nil

	case ".tar", ".zip", ".gz", ".tgz":

		return SanitizeBundle(data, fileName, ext, tempDir)

	}

	return SanitizedFile{}, ErrUnsupportedExtension(fileName, ext, validExts)

}

// ExtractTar extracts reader into outputDir, treating the tar stream as gzip-compressed
// when archiveFile ends in .gz or .tgz. Extraction is confined to outputDir; see
// utils.ExtractTarStream.
func ExtractTar(reader io.Reader, archiveFile string, outputDir string) error {
	gzipped := strings.HasSuffix(archiveFile, ".gz") || strings.HasSuffix(archiveFile, ".tgz")
	return extractTar(reader, gzipped, outputDir)
}

// extractTar is ExtractTar with the gzip decision made by the caller.
func extractTar(reader io.Reader, gzipped bool, outputDir string) error {
	return utils.ExtractTarStream(outputDir, reader, gzipped, utils.DefaultExtractLimits())
}

// ExtractZipFromBytes takes a []byte representing a ZIP file and extracts it to the specified output directory.
// Extraction is confined to outputDir; see utils.ExtractZipReader.
func ExtractZipFromBytes(data []byte, outputDir string) error {
	zipReader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("failed to open zip reader: %w", err)
	}
	return utils.ExtractZipReader(outputDir, zipReader, utils.DefaultExtractLimits())
}

// get the root dir from the extractedPath
// if multiple entries are found in the extractedPath then treat extractedPath as root
func GetFirstTopLevelDir(extractedPath string) (string, error) {
	entries, err := os.ReadDir(extractedPath)
	if err != nil {
		return "", fmt.Errorf("failed to read extracted directory: %v", err)
	}

	if len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(extractedPath, entries[0].Name()), nil
	}
	return extractedPath, nil
}

// SanitizeBundle extracts an archive into a new directory under tempDir and reports ext in
// FileExt, normalizing .tar.gz to .gz and .tar.tgz to .tgz. Both .gz and .tgz indicate a
// gzip-compressed tar stream even when fileName lacks the suffix. For .tar, the filename
// rules of ExtractTar apply. On success the caller owns the new directory (ExtractedContentPath
// is inside it). On error SanitizeBundle removes the directory itself, because the caller is
// not given its path.
func SanitizeBundle(data []byte, fileName string, ext string, tempDir string) (_ SanitizedFile, err error) {
	switch ext {
	case ".tar.gz":
		ext = ".gz"
	case ".tar.tgz":
		ext = ".tgz"
	}

	outputDir, err := os.MkdirTemp(tempDir, fileName)

	if err != nil {
		return SanitizedFile{}, ErrFailedToExtractArchive(fileName, fmt.Errorf("Failed to create extraction directory %w", err))
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(outputDir)
		}
	}()

	switch ext {

	case ".tar", ".tgz", ".gz":
		gzipped := ext == ".tgz" || ext == ".gz" || strings.HasSuffix(fileName, ".gz") || strings.HasSuffix(fileName, ".tgz")
		err = extractTar(bytes.NewReader(data), gzipped, outputDir)
	case ".zip":
		err = ExtractZipFromBytes(data, outputDir)
	default:
		return SanitizedFile{}, ErrFailedToExtractArchive(fileName, fmt.Errorf("Unsupported compression extension %s", ext))
	}

	if err != nil {
		return SanitizedFile{}, err
	}

	// jump directly into the extracted dirs toplevel dir (which is the case if a single folder is archived the extracted dir preserves that structure)

	extractedPath, err := GetFirstTopLevelDir(outputDir)

	if err != nil {
		return SanitizedFile{}, ErrFailedToExtractArchive(fileName, err)
	}

	return SanitizedFile{
		FileExt:              ext,
		FileName:             fileName,
		ExtractedContentPath: extractedPath,
		RawData:              data,
	}, nil

}

func IsValidYaml(data []byte) error {
	var unMarshalled interface{}
	return yaml.Unmarshal(data, &unMarshalled)
}

func IsValidJson(data []byte) error {
	var unMarshalled interface{}
	return json.Unmarshal(data, &unMarshalled)
}
