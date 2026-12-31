package utils

import (
	"errors"
	"strings"
	"testing"
)

type yamlTestWriter struct{ writeErr, closeErr error }

func (w *yamlTestWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}
func (w *yamlTestWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *yamlTestWriter) Close() error                      { return w.closeErr }

func TestWriteYamlToFileReturnsCloseError(t *testing.T) {
	original := createWritableFile
	t.Cleanup(func() { createWritableFile = original })

	for name, writer := range map[string]*yamlTestWriter{
		"close fails":          {closeErr: errors.New("close failed")},
		"write and close fail": {writeErr: errors.New("disk full"), closeErr: errors.New("close failed")},
	} {
		t.Run(name, func(t *testing.T) {
			createWritableFile = func(string) (fileWriter, error) { return writer, nil }

			err := WriteYamlToFile("unused", map[string]string{"a": "b"})
			if err == nil || !strings.Contains(err.Error(), "close failed") {
				t.Fatalf("expected the close error, got %v", err)
			}
			if writer.writeErr != nil && !strings.Contains(err.Error(), "disk full") {
				t.Fatalf("expected the write error too, got %v", err)
			}
		})
	}
}
