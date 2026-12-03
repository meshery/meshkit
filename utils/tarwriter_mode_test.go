package utils

import (
	"archive/tar"
	"bytes"
	"testing"
)

// Entries written by TarWriter.Compress must carry rwxrwxrwx permissions.
// The header used the decimal literal 777 (octal 1411: sticky bit, r----x--x),
// so extracted files are not writable by their owner and not readable by
// group or others.
func TestTarWriterCompressEntryMode(t *testing.T) {
	tw := NewTarWriter()
	if err := tw.Compress("design.yaml", []byte("name: test\n")); err != nil {
		t.Fatalf("Compress() error = %v", err)
	}
	tw.Close()

	hdr, err := tar.NewReader(bytes.NewReader(tw.Buffer.Bytes())).Next()
	if err != nil {
		t.Fatalf("reading tar header: %v", err)
	}
	if got, want := hdr.Mode, int64(0o777); got != want {
		t.Fatalf("tar entry mode = %#o (%s), want %#o (%s)",
			got, hdr.FileInfo().Mode(), want, (&tar.Header{Mode: want}).FileInfo().Mode())
	}
}
