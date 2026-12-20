package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"

	"fmt"
	"io"

	"os"
	"path/filepath"
	"strings"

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

// isRootDirEntry reports whether an archive entry is the "." or "./" directory
// entry that names the extraction root itself. Other names that resolve to the
// root, such as "sub/..", are not matched, so the containment check rejects them.
func isRootDirEntry(name string, isDir bool) bool {
	return isDir && strings.TrimSuffix(name, "/") == "."
}

// ExtractTar extracts reader into outputDir, treating the tar stream as gzip-compressed
// when archiveFile ends in .gz or .tgz.
func ExtractTar(reader io.Reader, archiveFile string, outputDir string) error {
	gzipped := strings.HasSuffix(archiveFile, ".gz") || strings.HasSuffix(archiveFile, ".tgz")
	return extractTar(reader, gzipped, outputDir)
}

// extractTar is ExtractTar with the gzip decision made by the caller.
func extractTar(reader io.Reader, gzipped bool, outputDir string) error {
	if gzipped {
		gzipReader, err := gzip.NewReader(reader)
		if err != nil {
			return err
		}
		defer func() { _ = gzipReader.Close() }()
		reader = gzipReader
	}

	// Create a tar reader
	tarReader := tar.NewReader(reader)

	// Get the absolute path of allowed directory
	absOutputDir, err := filepath.Abs(outputDir)
	if err != nil {
		return err
	}

	// Iterate through the tar archive
	for {
		header, err := tarReader.Next()

		if err == io.EOF {
			break // End of archive
		}
		if err != nil {
			return err
		}

		// Construct the full path for the file/directory
		targetPath := filepath.Join(outputDir, header.Name)

		// Security check: Zip Slip / Path Traversal
		absTargetPath, err := filepath.Abs(targetPath)
		if err != nil {
			return fmt.Errorf("failed to resolve absolute path: %v", err)
		}
		// A "./" directory entry (written by tar -C dir .) names the output
		// directory itself, which already exists, so there is nothing to extract
		// for it. Any other entry that resolves to the root is still rejected below.
		// The type flag decides, not FileInfo().IsDir(): that also reports a directory
		// for a regular file whose mode carries the directory bit.
		if isRootDirEntry(header.Name, header.Typeflag == tar.TypeDir) {
			continue
		}
		// Ensure the absolute target path is within the absolute output directory
		if !strings.HasPrefix(absTargetPath, absOutputDir+string(filepath.Separator)) {
			return fmt.Errorf("zip slip attempt: path %q is outside output directory", header.Name)
		}
		// Use the resolved absolute path safely
		targetPath = absTargetPath

		// Use an anonymous function to ensure file descriptors are closed immediately
		if err := func() error {
			// Ensure the parent directory exists
			parentDir := filepath.Dir(targetPath)
			if err := os.MkdirAll(parentDir, os.ModePerm); err != nil {
				return fmt.Errorf("failed to create parent directory: %v", err)
			}

			// Handle directories
			if header.FileInfo().IsDir() {
				if err := os.MkdirAll(targetPath, os.ModePerm); err != nil {
					return fmt.Errorf("failed to create directory: %v", err)
				}
				return nil
			}

			// Handle regular files
			file, err := os.OpenFile(targetPath, os.O_CREATE|os.O_RDWR, os.FileMode(header.Mode))
			if err != nil {
				return fmt.Errorf("failed to create file: %v", err)
			}
			defer func() { _ = file.Close() }()

			// Copy file contents
			if _, err := io.Copy(file, tarReader); err != nil {
				return fmt.Errorf("failed to copy file contents: %v", err)
			}
			return nil
		}(); err != nil {
			return err
		}
	}

	return nil
}

// ExtractZipFromBytes takes a []byte representing a ZIP file and extracts it to the specified output directory.
func ExtractZipFromBytes(data []byte, outputDir string) error {
	// Create a bytes.Reader from the input byte slice
	reader := bytes.NewReader(data)

	// Open the ZIP archive from the reader
	zipReader, err := zip.NewReader(reader, int64(len(data)))
	if err != nil {
		return fmt.Errorf("failed to open zip reader: %w", err)
	}

	// Get the absolute path of allowed directory
	absOutputDir, err := filepath.Abs(outputDir)
	if err != nil {
		return fmt.Errorf("failed to resolve absolute output path: %w", err)
	}

	// Iterate through the files in the ZIP archive
	for _, file := range zipReader.File {
		// Construct the output file path
		filePath := filepath.Join(outputDir, file.Name)

		// Security check: Zip Slip / Path Traversal
		absFilePath, err := filepath.Abs(filePath)
		if err != nil {
			return fmt.Errorf("failed to resolve absolute path: %w", err)
		}
		// A "./" directory entry names the output directory itself, which already
		// exists. Any other entry that resolves to the root is still rejected below.
		if isRootDirEntry(file.Name, file.FileInfo().IsDir()) {
			continue
		}
		// Ensure the absolute file path is within the absolute output directory
		if !strings.HasPrefix(absFilePath, absOutputDir+string(filepath.Separator)) {
			return fmt.Errorf("zip slip attempt: path %q is outside output directory", file.Name)
		}
		// Use the resolved absolute path safely
		filePath = absFilePath

		// Use an anonymous function to ensure file descriptors are closed immediately
		if err := func() error {
			// Check if the file is a directory
			if file.FileInfo().IsDir() {
				// Create the directory
				if err := os.MkdirAll(filePath, os.ModePerm); err != nil {
					return fmt.Errorf("failed to create directory: %w", err)
				}
				return nil
			}

			// Create the parent directories if they don't exist
			if err := os.MkdirAll(filepath.Dir(filePath), os.ModePerm); err != nil {
				return fmt.Errorf("failed to create parent directories: %w", err)
			}

			// Open the file in the ZIP archive
			zipFile, err := file.Open()
			if err != nil {
				return fmt.Errorf("failed to open file in zip: %w", err)
			}
			defer func() { _ = zipFile.Close() }()

			// Create the output file
			outFile, err := os.Create(filePath)
			if err != nil {
				return fmt.Errorf("failed to create output file: %w", err)
			}
			defer func() { _ = outFile.Close() }()

			// Copy the contents of the file from the ZIP archive to the output file
			if _, err := io.Copy(outFile, zipFile); err != nil {
				return fmt.Errorf("failed to copy file contents: %w", err)
			}
			return nil
		}(); err != nil {
			return err
		}
	}

	return nil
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

// SanitizeBundle extracts an archive and reports ext in FileExt, normalizing
// .tar.gz to .gz and .tar.tgz to .tgz. Both .gz and .tgz indicate a gzip-compressed
// tar stream even when fileName lacks the suffix. For .tar, the filename rules
// of ExtractTar apply.
func SanitizeBundle(data []byte, fileName string, ext string, tempDir string) (SanitizedFile, error) {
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
