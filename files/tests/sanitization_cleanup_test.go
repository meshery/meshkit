package files_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/meshkit/files"
	"github.com/stretchr/testify/assert"
)

// tarWithRegularFileThenSymlink returns a tar whose first entry is a regular
// file and whose second is a symlink, so the extractor fails after writing.
func tarWithRegularFileThenSymlink(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	content := []byte("kind: Model")
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
	_, err := tw.Write(content)
	assert.NoError(t, err)
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "link.yaml", Typeflag: tar.TypeSymlink, Linkname: "model.yaml", Mode: 0o777}))
	assert.NoError(t, tw.Close())
	return buf.Bytes()
}

// zipWithRegularFileThenSymlink is the zip counterpart of tarWithRegularFileThenSymlink.
func zipWithRegularFileThenSymlink(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("model.yaml")
	assert.NoError(t, err)
	_, err = w.Write([]byte("kind: Model"))
	assert.NoError(t, err)
	header := &zip.FileHeader{Name: "link.yaml"}
	header.SetMode(fs.ModeSymlink | 0o777)
	w, err = zw.CreateHeader(header)
	assert.NoError(t, err)
	_, err = w.Write([]byte("model.yaml"))
	assert.NoError(t, err)
	assert.NoError(t, zw.Close())
	return buf.Bytes()
}

// SanitizeBundle returns an empty SanitizedFile on error, so the caller never
// learns the path of the directory it created. It must remove that directory.
func TestSanitizeBundleRemovesItsDirectoryWhenExtractionFails(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		ext  string
	}{
		{"tar", tarWithRegularFileThenSymlink(t), ".tar"},
		{"zip", zipWithRegularFileThenSymlink(t), ".zip"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()

			sanitized, err := files.SanitizeBundle(tc.data, "model"+tc.ext, tc.ext, tempDir)

			assert.ErrorContains(t, err, `"link.yaml" is a link`)
			assert.Empty(t, sanitized.ExtractedContentPath)
			entries, readErr := os.ReadDir(tempDir)
			assert.NoError(t, readErr)
			assert.Empty(t, entries, "the extraction directory should be removed")
		})
	}
}

func TestSanitizeBundleRemovesItsDirectoryForUnsupportedExtension(t *testing.T) {
	tempDir := t.TempDir()

	_, err := files.SanitizeBundle([]byte("data"), "model.rar", ".rar", tempDir)

	assert.Error(t, err)
	entries, readErr := os.ReadDir(tempDir)
	assert.NoError(t, readErr)
	assert.Empty(t, entries, "the extraction directory should be removed")
}

func TestSanitizeBundleKeepsItsDirectoryOnSuccess(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	content := []byte("kind: Model")
	assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
	_, err := tw.Write(content)
	assert.NoError(t, err)
	assert.NoError(t, tw.Close())
	tempDir := t.TempDir()

	sanitized, err := files.SanitizeBundle(buf.Bytes(), "model.tar", ".tar", tempDir)

	assert.NoError(t, err)
	got, readErr := os.ReadFile(filepath.Join(sanitized.ExtractedContentPath, "model.yaml"))
	assert.NoError(t, readErr)
	assert.Equal(t, content, got)
}
