package utils

import (
	"archive/tar"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mesherrors "github.com/meshery/meshkit/errors"
)

func assertArchiveErrorCode(t *testing.T, err error, dest, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %s", want)
	}
	if got := mesherrors.GetCode(err); got != want {
		t.Errorf("error code = %q, want %q; err = %v", got, want, err)
	}
	if !strings.Contains(err.Error(), "Error while extracting file at "+dest) {
		t.Errorf("error %q lacks destination context %q", err, dest)
	}
}

func TestExtractWrappersPreserveArchiveErrorCodes(t *testing.T) {
	tests := []struct {
		name   string
		tar    tarSpec
		zip    zipSpec
		limits ExtractLimits
		want   string
	}{
		{
			name: "unsafe path",
			tar:  tarSpec{name: "../outside.txt", body: "x"},
			zip:  zipSpec{name: "../outside.txt", body: "x"},
			want: ErrUnsafeArchivePathCode,
		},
		{
			name: "link",
			tar:  tarSpec{name: "link", typeflag: tar.TypeSymlink, linkname: "target"},
			zip:  zipSpec{name: "link", body: "target", mode: os.ModeSymlink | 0o777},
			want: ErrUnsafeArchiveEntryCode,
		},
		{
			name: "depth limit",
			tar:  tarSpec{name: strings.Repeat("a/", 128) + "f", body: "x"},
			zip:  zipSpec{name: strings.Repeat("a/", 128) + "f", body: "x"},
			want: ErrArchiveLimitExceededCode,
		},
		{
			name:   "size limit",
			tar:    tarSpec{name: "big", body: "12345"},
			zip:    zipSpec{name: "big", body: "12345"},
			limits: ExtractLimits{MaxFileSize: 2},
			want:   ErrArchiveLimitExceededCode,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tarPath := buildTarGz(t, []tarSpec{tt.tar})
			zipPath := buildZip(t, []zipSpec{tt.zip})
			type call struct {
				name string
				run  func(string) error
			}
			var calls []call
			if tt.limits == (ExtractLimits{}) {
				calls = append(calls,
					call{"ExtractTarGz", func(d string) error { return ExtractTarGz(d, tarPath) }},
					call{"ExtractZip", func(d string) error { return ExtractZip(d, zipPath) }},
				)
			}
			calls = append(calls,
				call{"ExtractTarGzWithLimits", func(d string) error { return ExtractTarGzWithLimits(d, tarPath, tt.limits) }},
				call{"ExtractZipWithLimits", func(d string) error { return ExtractZipWithLimits(d, zipPath, tt.limits) }},
			)
			for _, c := range calls {
				t.Run(c.name, func(t *testing.T) {
					dest, outside := outsideFixture(t)
					err := c.run(dest)
					assertArchiveErrorCode(t, err, dest, tt.want)
					inner := errors.Unwrap(err)
					if inner == nil {
						t.Fatal("wrapped error does not unwrap to the archive error")
					}
					if got := mesherrors.GetCode(inner); got != tt.want {
						t.Errorf("inner error code = %q, want %q", got, tt.want)
					}
					if cause := mesherrors.GetCause(err); cause != mesherrors.GetCause(inner) {
						t.Errorf("probable cause = %q, want %q", cause, mesherrors.GetCause(inner))
					}
					assertOutsideEmpty(t, outside)
				})
			}
		})
	}
}

func TestExtractWrappersKeepGenericErrors(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad")
	if err := os.WriteFile(bad, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest, _ := outsideFixture(t)
	assertArchiveErrorCode(t, ExtractZip(dest, bad), dest, ErrExtractZipCode)
	assertArchiveErrorCode(t, ExtractTarGz(dest, bad), dest, ErrExtractTarXZCode)
}
