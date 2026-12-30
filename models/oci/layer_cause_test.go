package oci

import (
	"bytes"
	stderrors "errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gcrv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
)

func TestUncompressFirstLayerPreservesExtractorCause(t *testing.T) {
	tests := []struct {
		name      string
		entry     string
		symlink   bool
		wantCause string
	}{
		{name: "unsafe path", entry: "../outside.txt", wantCause: utils.ErrUnsafeArchivePathCode},
		{name: "symlink destination", entry: "ok.txt", wantCause: utils.ErrUnsafeArchiveEntryCode, symlink: true},
		{name: "depth limit", entry: strings.Repeat("a/", 128) + "f", wantCause: utils.ErrArchiveLimitExceededCode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			dest := filepath.Join(base, "dest")
			target := dest
			if tt.symlink {
				target = filepath.Join(base, "target")
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, dest); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			blob := io.NopCloser(bytes.NewReader(buildGzipTar(t, tt.entry, "data")))
			err := uncompressFirstLayer([]gcrv1.Layer{stubLayer{rc: blob}}, dest)
			if err == nil {
				t.Fatal("expected extraction error")
			}
			if got := errors.GetCode(err); got != ErrUnTaringLayerCode {
				t.Errorf("outer code = %q, want %q", got, ErrUnTaringLayerCode)
			}
			cause := stderrors.Unwrap(err)
			if cause == nil {
				t.Fatalf("error %v does not wrap the extractor error", err)
			}
			if got := errors.GetCode(cause); got != tt.wantCause {
				t.Errorf("cause code = %q, want %q", got, tt.wantCause)
			}
			entries, readErr := os.ReadDir(target)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Errorf("extraction wrote %d entries", len(entries))
			}
		})
	}
}
