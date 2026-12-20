package files_test

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/meshery/meshkit/files"
	"github.com/stretchr/testify/assert"
)

// A tar archive may carry the same name twice, and the output directory may already hold the
// file. The shorter content must replace the longer one, with nothing of the old tail left.
func TestExtractTarReplacesAnExistingFileWithShorterContent(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, content := range [][]byte{[]byte("kind: Model\nname: long-name"), []byte("kind: Model")} {
		assert.NoError(t, tw.WriteHeader(&tar.Header{Name: "model.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
		_, err := tw.Write(content)
		assert.NoError(t, err)
	}
	assert.NoError(t, tw.Close())

	outputDir := t.TempDir()
	err := files.ExtractTar(bytes.NewReader(buf.Bytes()), "model.tar", outputDir)

	assert.NoError(t, err)
	got, readErr := os.ReadFile(filepath.Join(outputDir, "model.yaml"))
	assert.NoError(t, readErr)
	assert.Equal(t, "kind: Model", string(got))
}
