package utils

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"

	mesherrors "github.com/meshery/meshkit/errors"
)

func TestExtractLimitWritesOnlyPermittedBytes(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		limits   ExtractLimits
		wantSize int64
		wantErr  bool
	}{
		{name: "total over", content: "ab", limits: ExtractLimits{MaxTotalSize: 1}, wantSize: 1, wantErr: true},
		{name: "file over", content: "ab", limits: ExtractLimits{MaxFileSize: 1}, wantSize: -1, wantErr: true},
		{name: "exact", content: "a", limits: ExtractLimits{MaxFileSize: 1, MaxTotalSize: 1}, wantSize: 1},
	}
	for _, format := range []string{"zip", "tar"} {
		for _, tt := range tests {
			t.Run(format+" "+tt.name, func(t *testing.T) {
				dest, _ := outsideFixture(t)
				var err error
				if format == "tar" {
					f, openErr := os.Open(buildTarGz(t, []tarSpec{{name: "f", body: tt.content}}))
					if openErr != nil {
						t.Fatal(openErr)
					}
					defer f.Close()
					err = ExtractTarStream(dest, f, true, tt.limits)
				} else {
					z, openErr := zip.OpenReader(buildZip(t, []zipSpec{{name: "f", body: tt.content}}))
					if openErr != nil {
						t.Fatal(openErr)
					}
					defer z.Close()
					err = ExtractZipReader(dest, &z.Reader, tt.limits)
				}
				if tt.wantErr {
					if got := mesherrors.GetCode(err); err == nil || got != ErrArchiveLimitExceededCode {
						t.Fatalf("error = %v, code = %q, want limit error", err, got)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				info, statErr := os.Stat(filepath.Join(dest, "f"))
				if tt.wantSize < 0 {
					// Declared per-file size over the limit is rejected before the file is created.
					if !errors.Is(statErr, os.ErrNotExist) {
						t.Errorf("stat error = %v, want no extracted file", statErr)
					}
					return
				}
				if statErr != nil {
					t.Fatal(statErr)
				}
				if info.Size() != tt.wantSize {
					t.Errorf("written size = %d, want %d", info.Size(), tt.wantSize)
				}
			})
		}
	}
}
