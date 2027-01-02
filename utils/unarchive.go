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

// ExtractZip extracts the zip archive at artifactPath into path using the
// default extraction limits. See ExtractZipWithLimits.
func ExtractZip(path, artifactPath string) error {
	return ExtractZipWithLimits(path, artifactPath, DefaultExtractLimits())
}

// ExtractZipWithLimits extracts the zip archive at artifactPath into path.
//
// Every entry is confined to path: entries with absolute names, drive-letter
// or UNC names, or ".." components are rejected, as are symbolic links,
// hard links and special files. Entries are never written through a symbolic
// link that already exists in path. If path itself is a symbolic link,
// extraction is refused. File modes lose their setuid, setgid and
// sticky bits. Extraction stops with an error when an entry, the total output
// or the count of entries and created directories exceeds limits, or when an
// entry path has more than 128 components.
//
// If an entry is rejected or exceeds a limit, the returned error adds the
// destination context and keeps the specific code (ErrUnsafeArchivePathCode,
// ErrUnsafeArchiveEntryCode or ErrArchiveLimitExceededCode).
func ExtractZipWithLimits(path, artifactPath string, limits ExtractLimits) error {
	return extractZipFile(path, artifactPath, limits, false)
}

func extractZipFile(path, artifactPath string, limits ExtractLimits, skipLinks bool) error {
	zipReader, err := zip.OpenReader(artifactPath)
	if err != nil {
		return ErrExtractZip(err, path)
	}
	defer func() {
		_ = zipReader.Close()
	}()
	if err := extractZipReader(path, &zipReader.Reader, limits, skipLinks); err != nil {
		return ErrExtractZip(err, path)
	}
	return nil
}

// ExtractZipReader extracts an already opened zip archive into path with the
// same protections as ExtractZipWithLimits.
func ExtractZipReader(path string, zipReader *zip.Reader, limits ExtractLimits) error {
	return extractZipReader(path, zipReader, limits, false)
}

func extractZipReader(path string, zipReader *zip.Reader, limits ExtractLimits, skipLinks bool) error {
	ex, err := newArchiveExtractor(path, limits, skipLinks)
	if err != nil {
		return err
	}
	defer ex.close()

	buffer := make([]byte, 1<<4)
	for _, file := range zipReader.File {
		if err := ex.countEntries(file.Name, 1); err != nil {
			return err
		}
		if err := extractZipEntry(ex, file, buffer); err != nil {
			return err
		}
	}
	return nil
}

// extractZipEntry writes one zip entry under the extractor's destination. It
// closes the entry and the output file before returning, so extraction holds
// at most one of each open no matter how many entries the archive has.
func extractZipEntry(ex *archiveExtractor, file *zip.File, buffer []byte) error {
	mode := file.Mode()
	switch {
	case mode.IsDir():
		return ex.writeDir(file.Name, mode)
	case mode&os.ModeSymlink != 0:
		if ex.skipLinks {
			return ex.skipLink(file.Name, zipLinkTarget(file))
		}
		return ErrUnsafeArchiveEntry(file.Name, "symbolic link entries are not extracted")
	case !mode.IsRegular():
		return ErrUnsafeArchiveEntry(file.Name, fmt.Sprintf("unsupported zip entry type %s", mode.Type()))
	}
	if file.UncompressedSize64 > uint64(ex.limits.MaxFileSize) {
		return ErrArchiveLimitExceeded(file.Name, fmt.Sprintf("file exceeds the per-file extraction limit of %d bytes", ex.limits.MaxFileSize))
	}

	fd, err := openZipEntry(file)
	if err != nil {
		return err
	}
	defer func() {
		_ = fd.Close()
	}()

	return ex.writeFile(file.Name, mode, fd, func(dst io.Writer, src io.Reader, _ []byte) (int64, error) {
		return copyZipBuffer(dst, src, buffer)
	})
}

// zipLinkTarget returns the target of a symbolic link entry, which a zip stores
// as the content of the entry. It is only logged, so a target that cannot be
// read is left empty and a long one is cut.
func zipLinkTarget(file *zip.File) string {
	fd, err := openZipEntry(file)
	if err != nil {
		return ""
	}
	defer func() {
		_ = fd.Close()
	}()
	target, _ := io.ReadAll(io.LimitReader(fd, 1024))
	return string(target)
}

// ExtractTarGz extracts the gzip-compressed tar archive at downloadfilePath
// into path using the default extraction limits. See ExtractTarGzWithLimits.
func ExtractTarGz(path, downloadfilePath string) error {
	return ExtractTarGzWithLimits(path, downloadfilePath, DefaultExtractLimits())
}

// ExtractTarGzWithLimits extracts the gzip-compressed tar archive at
// downloadfilePath into path with the same protections and error codes as
// ExtractZipWithLimits.
func ExtractTarGzWithLimits(path, downloadfilePath string, limits ExtractLimits) error {
	return extractTarGzFile(path, downloadfilePath, limits, false)
}

func extractTarGzFile(path, downloadfilePath string, limits ExtractLimits, skipLinks bool) error {
	gzipStream, err := os.Open(downloadfilePath)
	if err != nil {
		return ErrReadFile(err, downloadfilePath)
	}
	defer func() {
		_ = gzipStream.Close()
	}()
	if err := extractTarStream(path, gzipStream, true, limits, skipLinks); err != nil {
		return ErrExtractTarXZ(err, path)
	}
	return nil
}

// ExtractTarStream extracts a tar stream from reader into path. When gzipped
// is true the stream is decompressed first. It applies the same protections as
// ExtractZipWithLimits.
func ExtractTarStream(path string, reader io.Reader, gzipped bool, limits ExtractLimits) error {
	return extractTarStream(path, reader, gzipped, limits, false)
}

// ExtractTarStreamSkipLinks is ExtractTarStream, except that symbolic link
// entries are skipped instead of rejected. Each skipped link is logged, and
// one with an unsafe name is refused like any other entry. Hard links are
// still rejected. It exists for callers that previously skipped symbolic links.
func ExtractTarStreamSkipLinks(path string, reader io.Reader, gzipped bool, limits ExtractLimits) error {
	return extractTarStream(path, reader, gzipped, limits, true)
}

func extractTarStream(path string, reader io.Reader, gzipped bool, limits ExtractLimits, skipLinks bool) error {
	if gzipped {
		uncompressedStream, err := gzip.NewReader(reader)
		if err != nil {
			return err
		}
		defer func() {
			_ = uncompressedStream.Close()
		}()
		reader = uncompressedStream
	}

	ex, err := newArchiveExtractor(path, limits, skipLinks)
	if err != nil {
		return err
	}
	defer ex.close()

	tarReader := tar.NewReader(reader)
	for {
		header, err := nextTarHeader(tarReader)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err := ex.countEntries(header.Name, 1); err != nil {
			return err
		}
		if err := extractTarEntry(ex, header, tarReader); err != nil {
			return err
		}
	}
	return nil
}

func extractTarEntry(ex *archiveExtractor, header *tar.Header, tarReader *tar.Reader) error {
	mode := header.FileInfo().Mode()
	switch header.Typeflag {
	case tar.TypeDir:
		return ex.writeDir(header.Name, mode)
	case tar.TypeXGlobalHeader, tar.TypeXHeader:
		return nil
	case tar.TypeReg, tar.TypeGNUSparse:
		if header.Size > ex.limits.MaxFileSize {
			return ErrArchiveLimitExceeded(header.Name, fmt.Sprintf("file exceeds the per-file extraction limit of %d bytes", ex.limits.MaxFileSize))
		}
		return ex.writeFile(header.Name, mode, tarReader, func(dst io.Writer, src io.Reader, _ []byte) (int64, error) {
			return copyTarContent(dst, src)
		})
	case tar.TypeSymlink:
		if ex.skipLinks {
			return ex.skipLink(header.Name, header.Linkname)
		}
		return ErrUnsafeArchiveEntry(header.Name, "symbolic link entries are not extracted")
	case tar.TypeLink:
		return ErrUnsafeArchiveEntry(header.Name, "hard link entries are not extracted")
	default:
		return ErrUnsafeArchiveEntry(header.Name, fmt.Sprintf("unsupported tar entry type %q", header.Typeflag))
	}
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
