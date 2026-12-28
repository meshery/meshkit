package files_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"

	"github.com/meshery/meshkit/files"
)

// A direct SanitizeBundle call with a compound ext must decide gzip from the
// normalized ext, even when fileName carries no .gz/.tgz suffix.
func TestSanitizeBundle_CompoundExtWithoutNameSuffix(t *testing.T) {
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)

	body := []byte("name: test\n")
	if err := tw.WriteHeader(&tar.Header{Name: "bundle/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "bundle/a.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		ext     string
		wantExt string
	}{
		{".tar.gz", ".gz"},
		{".tar.tgz", ".tgz"},
	}
	for _, tc := range cases {
		t.Run(tc.ext, func(t *testing.T) {
			got, err := files.SanitizeBundle(raw.Bytes(), "archive", tc.ext, t.TempDir())
			if err != nil {
				t.Fatalf("SanitizeBundle(%q) returned error: %v", tc.ext, err)
			}
			if got.FileExt != tc.wantExt {
				t.Errorf("FileExt = %q, want %q", got.FileExt, tc.wantExt)
			}
		})
	}
}
