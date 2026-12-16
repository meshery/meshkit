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

// assertLinkRefused checks that the extractor named the link in its error and
// left nothing behind under the link's name.
func assertLinkRefused(t *testing.T, err error, outputDir string) {
	t.Helper()
	assert.ErrorContains(t, err, `"link.yaml" is a link`)
	_, statErr := os.Lstat(filepath.Join(outputDir, "link.yaml"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist)
}

func TestExtractTarRefusesLinkEntries(t *testing.T) {
	tests := []struct {
		name     string
		typeflag byte
		target   string
	}{
		{"symlink to a file in the archive", tar.TypeSymlink, "model.yaml"},
		{"hard link to a file in the archive", tar.TypeLink, "model.yaml"},
		{"symlink to a path outside the output directory", tar.TypeSymlink, "../../outside.yaml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			content := []byte("kind: Model")
			assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
			_, err := tw.Write(content)
			assert.NoError(t, err)
			assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "link.yaml", Typeflag: tc.typeflag, Linkname: tc.target, Mode: 0o777}))
			assert.NoError(t, tw.Close())

			outputDir := t.TempDir()
			err = files.ExtractTar(bytes.NewReader(buf.Bytes()), "model.tar", outputDir)
			assertLinkRefused(t, err, outputDir)
		})
	}
}

func TestExtractZipFromBytesRefusesSymlinkEntry(t *testing.T) {
	// zip -y stores a symlink as an entry whose content is the link target.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	header := &zip.FileHeader{Name: "link.yaml"}
	header.SetMode(fs.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(header)
	assert.NoError(t, err)
	_, err = w.Write([]byte("model.yaml"))
	assert.NoError(t, err)
	assert.NoError(t, zw.Close())

	outputDir := t.TempDir()
	err = files.ExtractZipFromBytes(buf.Bytes(), outputDir)
	assertLinkRefused(t, err, outputDir)
}
