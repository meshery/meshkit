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

// openDestRoot creates dest if needed and opens it as an os.Root, so every
// archive entry written through the root stays inside dest. Root methods
// reject entry names that escape through ".." or a symlink already inside
// the destination, and they validate at open time rather than in a
// separate check before opening, so there is no check-then-open window.
func openDestRoot(dest string) (*os.Root, error) {
	if err := os.MkdirAll(dest, 0755); err != nil {
		return nil, err
	}
	return os.OpenRoot(dest)
}

func ExtractZip(path, artifactPath string) error {
	zipReader, err := zip.OpenReader(artifactPath)
	if err != nil {
		return ErrExtractZip(err, path)
	}
	defer func() {
		_ = zipReader.Close()
	}()
	root, err := openDestRoot(path)
	if err != nil {
		return ErrExtractZip(err, path)
	}
	defer func() {
		_ = root.Close()
	}()
	buffer := make([]byte, 1<<4)
	for _, file := range zipReader.File {
		if err := extractZipEntry(root, file, buffer); err != nil {
			return ErrExtractZip(err, path)
		}
	}
	return nil
}

// extractZipEntry writes one zip entry under root. It closes the entry and the
// output file before returning, so ExtractZip holds at most one of each open
// no matter how many entries the archive has.
func extractZipEntry(root *os.Root, file *zip.File, buffer []byte) error {
	fd, err := openZipEntry(file)
	if err != nil {
		return err
	}
	defer func() {
		_ = fd.Close()
	}()

	if file.FileInfo().IsDir() {
		return root.MkdirAll(file.Name, file.Mode().Perm())
	}
	if err := root.MkdirAll(filepath.Dir(file.Name), 0755); err != nil {
		return err
	}
	openedFile, err := root.OpenFile(file.Name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, file.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() {
		_ = openedFile.Close()
	}()
	_, err = copyZipBuffer(openedFile, fd, buffer)
	return err
}

func ExtractTarGz(path, downloadfilePath string) error {
	gzipStream, err := os.Open(downloadfilePath)
	if err != nil {
		return ErrReadFile(err, downloadfilePath)
	}
	uncompressedStream, err := gzip.NewReader(gzipStream)
	if err != nil {
		return ErrExtractTarXZ(err, path)
	}
	defer func() {
		_ = uncompressedStream.Close()
		_ = gzipStream.Close()
	}()

	root, err := openDestRoot(path)
	if err != nil {
		return ErrExtractTarXZ(err, path)
	}
	defer func() {
		_ = root.Close()
	}()

	tarReader := tar.NewReader(uncompressedStream)

	for {
		header, err := nextTarHeader(tarReader)

		if err == io.EOF {
			break
		}

		if err != nil {
			return ErrExtractTarXZ(err, path)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err = root.MkdirAll(header.Name, 0755); err != nil {
				return ErrExtractTarXZ(err, path)
			}
		case tar.TypeReg:
			if err = root.MkdirAll(filepath.Dir(header.Name), 0755); err != nil {
				return ErrExtractTarXZ(err, path)
			}
			var outFile *os.File
			outFile, err = root.Create(header.Name)
			if err != nil {
				return ErrExtractTarXZ(err, path)
			}
			if _, err = copyTarContent(outFile, tarReader); err != nil {
				_ = outFile.Close()
				return ErrExtractTarXZ(err, path)
			}
			_ = outFile.Close()

		default:
			return ErrExtractTarXZ(fmt.Errorf("unsupported tar entry type %d", header.Typeflag), path)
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
