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

// ExtractTar extracts reader into outputDir, treating the tar stream as gzip-compressed
// when archiveFile ends in .gz or .tgz.
// It returns an error naming the entry if the archive holds anything but regular files and
// directories: a symlink, a hard link, a device, a pipe or any other special entry. A pax
// global header (git archive writes one) and a GNU volume label describe the archive and
// are skipped.
//
// Entries are written as they are read, so when ExtractTar returns an error, outputDir may
// hold the entries that came before the failing one. The caller owns outputDir and should
// discard it on error.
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

		// A pax global header and a GNU volume label hold metadata about the
		// archive, not a file. The archive/tar package has no constant for 'V'.
		if header.Typeflag == tar.TypeXGlobalHeader || header.Typeflag == 'V' {
			continue
		}

		// Construct the full path for the file/directory
		targetPath := filepath.Join(outputDir, header.Name)

		// Security check: Zip Slip / Path Traversal
		absTargetPath, err := filepath.Abs(targetPath)
		if err != nil {
			return fmt.Errorf("failed to resolve absolute path: %v", err)
		}
		// Ensure the absolute target path is within the absolute output directory
		if !strings.HasPrefix(absTargetPath, absOutputDir+string(filepath.Separator)) {
			return fmt.Errorf("zip slip attempt: path %q is outside output directory", header.Name)
		}
		// Use the resolved absolute path safely
		targetPath = absTargetPath

		if err := checkTarEntryType(header); err != nil {
			return err
		}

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
			file, err := os.OpenFile(targetPath, os.O_CREATE|os.O_TRUNC|os.O_RDWR, os.FileMode(header.Mode))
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

// errLinkEntry refuses a symlink or hard link in an archive. Written as a regular
// file it would silently lose its content, and created as a link it could lead
// later entries out of the output directory.
func errLinkEntry(name string) error {
	return fmt.Errorf("archive entry %q is a link, which is not supported: add the file itself to the archive instead", name)
}

// checkTarEntryType refuses every entry that is not a regular file or a directory. Written
// as a regular file, a device or pipe would pass for a real file with no content.
// archive/tar already turns the old NUL type flag into a regular file or a directory.
func checkTarEntryType(header *tar.Header) error {
	switch header.Typeflag {
	case tar.TypeReg, tar.TypeDir, tar.TypeCont, tar.TypeGNUSparse:
		// TypeCont and TypeGNUSparse are regular files: archive/tar reads the sparse holes as zeros.
		return nil
	case tar.TypeSymlink, tar.TypeLink:
		return errLinkEntry(header.Name)
	default:
		return errSpecialEntry(header.Name)
	}
}

// errSpecialEntry refuses an entry that is neither a regular file, a directory nor a link,
// such as a device or a pipe.
func errSpecialEntry(name string) error {
	return fmt.Errorf("archive entry %q is not a regular file or directory, which is not supported: leave it out of the archive", name)
}

// ExtractZipFromBytes takes a []byte representing a ZIP file and extracts it to the specified output directory.
// It returns an error naming the entry if the archive holds anything but regular files and
// directories: a symlink, a device, a pipe or a socket.
//
// Entries are written as they are read, so when ExtractZipFromBytes returns an error, outputDir
// may hold the entries that came before the failing one. The caller owns outputDir and should
// discard it on error.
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
		// Ensure the absolute file path is within the absolute output directory
		if !strings.HasPrefix(absFilePath, absOutputDir+string(filepath.Separator)) {
			return fmt.Errorf("zip slip attempt: path %q is outside output directory", file.Name)
		}
		// Use the resolved absolute path safely
		filePath = absFilePath

		if file.Mode()&os.ModeSymlink != 0 {
			return errLinkEntry(file.Name)
		}
		// A name ending in a slash adds ModeDir to the mode, so a pipe or device named like a
		// directory has to be refused by its type, not let through as a directory.
		if entryType := file.Mode().Type(); entryType != 0 && entryType != os.ModeDir {
			return errSpecialEntry(file.Name)
		}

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
