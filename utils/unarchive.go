package utils

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/meshery/meshkit/internal/archive"
)

var (
	openZipEntry   = func(file *zip.File) (io.ReadCloser, error) { return file.Open() }
	copyZipBuffer  = io.CopyBuffer
	nextTarHeader  = func(reader *tar.Reader) (*tar.Header, error) { return reader.Next() }
	copyTarContent = io.Copy
)

func IsTarGz(name string) bool {
	return sniffContentType(name) == "application/x-gzip"
}

func IsZip(name string) bool {
	return sniffContentType(name) == "application/zip"
}

func IsYaml(name string) bool {
	return strings.Contains(sniffContentType(name), "text/plain")
}

func sniffContentType(name string) string {
	buffer, err := readData(name)
	if (err != nil && err != io.EOF) || len(buffer) == 0 {
		return ""
	}
	return http.DetectContentType(buffer)
}

func readData(name string) (buffer []byte, err error) {
	raw, err := os.Open(name)
	if err != nil {
		return
	}

	defer func() {
		_ = raw.Close()
		_, _ = raw.Seek(0, 0)
	}()
	buffer = make([]byte, 512)
	n, err := raw.Read(buffer)
	// Only sniff the bytes actually read: the zero padding of a short file
	// would otherwise make http.DetectContentType report it as binary.
	buffer = buffer[:n]

	if err != nil {
		return
	}
	return
}

func ExtractZip(path, artifactPath string) error {
	zipReader, err := zip.OpenReader(artifactPath)
	if err != nil {
		return ErrExtractZip(err, path)
	}
	defer func() {
		_ = zipReader.Close()
	}()
	if len(zipReader.File) == 0 {
		return nil
	}
	dest, err := archive.Open(path)
	if err != nil {
		return ErrExtractZip(err, path)
	}
	defer dest.Close()
	buffer := make([]byte, 32*1024)
	for _, file := range zipReader.File {
		if err := extractZipEntry(dest, file, buffer); err != nil {
			return ErrExtractZip(err, path)
		}
	}
	return nil
}

// extractZipEntry writes one zip entry under path. It closes the entry and the
// output file before returning, so ExtractZip holds at most one of each open
// no matter how many entries the archive has.
func extractZipEntry(dest *archive.Destination, file *zip.File, buffer []byte) error {
	mode := file.Mode()
	if mode.IsDir() {
		return dest.Directory(file.Name, mode)
	}
	if !mode.IsRegular() {
		return fmt.Errorf("unsupported zip entry mode %v", mode)
	}
	fd, err := openZipEntry(file)
	if err != nil {
		return err
	}
	defer fd.Close()
	return dest.File(file.Name, mode, func(w io.Writer) error { _, err := copyZipBuffer(w, fd, buffer); return err })
}

func ExtractTarGz(path, downloadfilePath string) error {
	gzipStream, err := os.Open(downloadfilePath)
	if err != nil {
		return ErrReadFile(err, downloadfilePath)
	}
	defer gzipStream.Close()
	uncompressedStream, err := gzip.NewReader(gzipStream)
	if err != nil {
		return ErrExtractTarXZ(err, path)
	}
	defer func() {
		_ = uncompressedStream.Close()
	}()

	tarReader := tar.NewReader(uncompressedStream)
	var dest *archive.Destination

	for {
		header, err := nextTarHeader(tarReader)

		if err == io.EOF {
			break
		}

		if err != nil {
			return ErrExtractTarXZ(err, path)
		}
		// tar.Reader folds per-file PAX metadata into the following header.
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if dest == nil {
			dest, err = archive.Open(path)
			if err != nil {
				return ErrExtractTarXZ(err, path)
			}
			defer dest.Close()
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = dest.Directory(header.Name, 0755)
		case tar.TypeReg:
			err = dest.File(header.Name, 0666, func(w io.Writer) error { _, err := copyTarContent(w, tarReader); return err })

		default:
			return ErrExtractTarXZ(fmt.Errorf("unsupported tar entry type %d", header.Typeflag), path)
		}
		if err != nil {
			return ErrExtractTarXZ(err, path)
		}
	}
	return nil
}

func ProcessContent(filePath string, f func(path string) error) error {
	pathInfo, err := os.Stat(filePath)
	if err != nil {
		return ErrReadDir(err, filePath)
	}
	if pathInfo.IsDir() {
		entries, err := os.ReadDir(filePath)
		if err != nil {
			return ErrReadDir(err, filePath)
		}

		for _, entry := range entries {
			err := f(filepath.Join(filePath, entry.Name()))
			if err != nil {
				return err
			}
		}
	} else {
		err := f(filePath)
		if err != nil {
			return err
		}
	}
	return nil
}
