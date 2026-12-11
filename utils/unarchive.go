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

// containedPath joins an archive entry name onto dest and verifies the
// result stays inside dest, matching the containment check in
// files/sanitization.go. The destination itself is allowed so archives
// carrying a "./" entry still extract. Existing path components are also
// resolved, so an entry cannot escape through a symlink already inside
// the destination.
func containedPath(dest, name string) (string, error) {
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absDest, name)
	rel, err := filepath.Rel(absDest, target)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid archive entry path %q", name)
	}
	if rel == "." {
		return target, nil
	}
	realDest, err := filepath.EvalSymlinks(absDest)
	if err != nil {
		if os.IsNotExist(err) {
			return target, nil
		}
		return "", err
	}
	current := absDest
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		resolved, err := filepath.EvalSymlinks(current)
		if err != nil {
			return "", err
		}
		resolvedRel, err := filepath.Rel(realDest, resolved)
		if err != nil {
			return "", err
		}
		if resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("invalid archive entry path %q", name)
		}
	}
	return target, nil
}

func ExtractZip(path, artifactPath string) error {
	zipReader, err := zip.OpenReader(artifactPath)
	if err != nil {
		return ErrExtractZip(err, path)
	}
	defer func() {
		_ = zipReader.Close()
	}()
	buffer := make([]byte, 1<<4)
	for _, file := range zipReader.File {
		if err := extractZipEntry(path, file, buffer); err != nil {
			return ErrExtractZip(err, path)
		}
	}
	return nil
}

// extractZipEntry writes one zip entry under path. It closes the entry and the
// output file before returning, so ExtractZip holds at most one of each open
// no matter how many entries the archive has.
func extractZipEntry(path string, file *zip.File, buffer []byte) error {
	filePath, err := containedPath(path, file.Name)
	if err != nil {
		return err
	}
	fd, err := openZipEntry(file)
	if err != nil {
		return err
	}
	defer func() {
		_ = fd.Close()
	}()

	if file.FileInfo().IsDir() {
		return os.MkdirAll(filePath, file.Mode())
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		return err
	}
	if _, err := containedPath(path, file.Name); err != nil {
		return err
	}
	openedFile, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, file.Mode())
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

	tarReader := tar.NewReader(uncompressedStream)

	for {
		header, err := nextTarHeader(tarReader)

		if err == io.EOF {
			break
		}

		if err != nil {
			return ErrExtractTarXZ(err, path)
		}
		targetPath, err := containedPath(path, header.Name)
		if err != nil {
			return ErrExtractTarXZ(err, path)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err = os.MkdirAll(targetPath, 0755); err != nil {
				return ErrExtractTarXZ(err, path)
			}
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
				return ErrExtractTarXZ(err, path)
			}
			if _, err = containedPath(path, header.Name); err != nil {
				return ErrExtractTarXZ(err, path)
			}
			var outFile *os.File
			outFile, err = os.Create(targetPath)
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
