package files_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/meshkit/files"
	"github.com/stretchr/testify/assert"
)

// assertSpecialRefused checks that the extractor named the entry in its error and
// left nothing behind under its name.
func assertSpecialRefused(t *testing.T, err error, outputDir string) {
	t.Helper()
	assert.ErrorContains(t, err, `archive entry "special" is not a regular file or directory`)
	_, statErr := os.Lstat(filepath.Join(outputDir, "special"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist)
}

func TestExtractTarRefusesSpecialEntries(t *testing.T) {
	tests := []struct {
		name     string
		typeflag byte
	}{
		{"character device", tar.TypeChar},
		{"block device", tar.TypeBlock},
		{"named pipe", tar.TypeFifo},
		{"entry type that is unknown", 'Z'},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "special", Typeflag: tc.typeflag, Mode: 0o644}))
			assert.NoError(t, tw.Close())

			outputDir := t.TempDir()
			err := files.ExtractTar(bytes.NewReader(buf.Bytes()), "model.tar", outputDir)
			assertSpecialRefused(t, err, outputDir)
		})
	}
}

func TestExtractZipFromBytesRefusesSpecialEntries(t *testing.T) {
	tests := []struct {
		name string
		mode fs.FileMode
	}{
		{"character device", fs.ModeDevice | fs.ModeCharDevice | 0o644},
		{"block device", fs.ModeDevice | 0o644},
		{"named pipe", fs.ModeNamedPipe | 0o644},
		{"socket", fs.ModeSocket | 0o644},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			header := &zip.FileHeader{Name: "special"}
			header.SetMode(tc.mode)
			_, err := zw.CreateHeader(header)
			assert.NoError(t, err)
			assert.NoError(t, zw.Close())

			outputDir := t.TempDir()
			err = files.ExtractZipFromBytes(buf.Bytes(), outputDir)
			assertSpecialRefused(t, err, outputDir)
		})
	}
}

// A trailing slash makes archive/zip report ModeDir next to the mode bits of the entry, so
// a pipe, device or socket named like a directory must still be refused, not created as a directory.
func TestExtractZipFromBytesRefusesSpecialEntriesNamedLikeDirectories(t *testing.T) {
	tests := []struct {
		name string
		mode fs.FileMode
	}{
		{"character device", fs.ModeDevice | fs.ModeCharDevice | 0o644},
		{"block device", fs.ModeDevice | 0o644},
		{"named pipe", fs.ModeNamedPipe | 0o644},
		{"socket", fs.ModeSocket | 0o644},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			header := &zip.FileHeader{Name: "special/"}
			header.SetMode(tc.mode)
			_, err := zw.CreateHeader(header)
			assert.NoError(t, err)
			assert.NoError(t, zw.Close())

			outputDir := t.TempDir()
			err = files.ExtractZipFromBytes(buf.Bytes(), outputDir)
			assert.ErrorContains(t, err, `archive entry "special/" is not a regular file or directory`)
			_, statErr := os.Lstat(filepath.Join(outputDir, "special"))
			assert.ErrorIs(t, statErr, fs.ErrNotExist)
		})
	}
}

// Regular files and directories must keep extracting, in both formats.
func TestExtractZipFromBytesKeepsRegularFilesAndDirectories(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, err := zw.Create("chart/")
	assert.NoError(t, err)
	w, err := zw.Create("chart/Chart.yaml")
	assert.NoError(t, err)
	_, err = w.Write([]byte("name: chart"))
	assert.NoError(t, err)
	assert.NoError(t, zw.Close())

	outputDir := t.TempDir()
	assert.NoError(t, files.ExtractZipFromBytes(buf.Bytes(), outputDir))

	got, readErr := os.ReadFile(filepath.Join(outputDir, "chart", "Chart.yaml"))
	assert.NoError(t, readErr)
	assert.Equal(t, "name: chart", string(got))
}

// gitArchiveTar builds a tar the way `git archive` does: a pax global header
// named pax_global_header that carries the commit id, then the entries of the
// repository under one top-level directory.
func gitArchiveTar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	assert.NoError(t, tw.WriteHeader(&tar.Header{
		Name:       "pax_global_header",
		Typeflag:   tar.TypeXGlobalHeader,
		PAXRecords: map[string]string{"comment": "0123456789abcdef0123456789abcdef01234567"},
	}))
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "repo-0123456/", Typeflag: tar.TypeDir, Mode: 0o755}))
	content := []byte("kind: Model")
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "repo-0123456/model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
	_, err := tw.Write(content)
	assert.NoError(t, err)
	assert.NoError(t, tw.Close())
	return buf.Bytes()
}

// A pax global header describes the archive. It is neither refused nor written as a file.
func TestExtractTarSkipsPaxGlobalHeader(t *testing.T) {
	outputDir := t.TempDir()

	err := files.ExtractTar(bytes.NewReader(gitArchiveTar(t)), "repo.tar", outputDir)

	assert.NoError(t, err)
	_, statErr := os.Lstat(filepath.Join(outputDir, "pax_global_header"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist)
	got, readErr := os.ReadFile(filepath.Join(outputDir, "repo-0123456", "model.yaml"))
	assert.NoError(t, readErr)
	assert.Equal(t, "kind: Model", string(got))
}

// GNU tar writes a volume label as an entry of type 'V' for `tar --label`. It names the
// archive, so it is neither refused nor written as a file.
func TestExtractTarSkipsGNUVolumeLabel(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "backup-label", Typeflag: 'V', Mode: 0o644}))
	content := []byte("kind: Model")
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
	_, err := tw.Write(content)
	assert.NoError(t, err)
	assert.NoError(t, tw.Close())
	outputDir := t.TempDir()

	err = files.ExtractTar(bytes.NewReader(buf.Bytes()), "model.tar", outputDir)

	assert.NoError(t, err)
	_, statErr := os.Lstat(filepath.Join(outputDir, "backup-label"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist)
	got, readErr := os.ReadFile(filepath.Join(outputDir, "model.yaml"))
	assert.NoError(t, readErr)
	assert.Equal(t, "kind: Model", string(got))
}

// A GitHub source tarball is a .tar.gz that starts with a pax global header. The header
// must not count as an entry, or the single top-level directory is no longer found.
func TestSanitizeBundleOpensGitArchiveTarball(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, err := zw.Write(gitArchiveTar(t))
	assert.NoError(t, err)
	assert.NoError(t, zw.Close())
	tempDir := t.TempDir()

	sanitized, err := files.SanitizeBundle(gz.Bytes(), "repo.tar.gz", ".tar.gz", tempDir)

	assert.NoError(t, err)
	assert.Equal(t, "repo-0123456", filepath.Base(sanitized.ExtractedContentPath))
	_, readErr := os.ReadFile(filepath.Join(sanitized.ExtractedContentPath, "model.yaml"))
	assert.NoError(t, readErr)
}

// setTypeflagToNUL rewrites the first tar header so its type flag is the NUL byte that
// old tar programs wrote for a regular file (tar.TypeRegA), and fixes the checksum.
// archive/tar normalises the flag when it writes, so the bytes are changed by hand.
func setTypeflagToNUL(t *testing.T, raw []byte) {
	t.Helper()
	const typeflagOffset, checksumOffset, checksumLen, headerLen = 156, 148, 8, 512
	raw[typeflagOffset] = 0
	for i := checksumOffset; i < checksumOffset+checksumLen; i++ {
		raw[i] = ' '
	}
	sum := 0
	for _, b := range raw[:headerLen] {
		sum += int(b)
	}
	copy(raw[checksumOffset:checksumOffset+checksumLen], fmt.Sprintf("%06o\x00 ", sum))
}

func TestExtractTarKeepsLegacyRegularFileTypeflag(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	content := []byte("kind: Model")
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
	_, err := tw.Write(content)
	assert.NoError(t, err)
	assert.NoError(t, tw.Close())
	raw := buf.Bytes()
	setTypeflagToNUL(t, raw)
	assert.Equal(t, byte(0), raw[156], "the test archive should carry the NUL type flag")

	outputDir := t.TempDir()
	err = files.ExtractTar(bytes.NewReader(raw), "model.tar", outputDir)

	assert.NoError(t, err)
	got, readErr := os.ReadFile(filepath.Join(outputDir, "model.yaml"))
	assert.NoError(t, readErr)
	assert.Equal(t, content, got)
}
