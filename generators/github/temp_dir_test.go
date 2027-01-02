package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/meshery/meshkit/utils/walker"
)

const widgetChart = `apiVersion: v2
name: widgets
version: 1.0.0
`

// chartArchive returns a gzipped tarball of a Helm chart whose crds/
// directory holds widgetCRD.
func chartArchive(t *testing.T) []byte {
	t.Helper()
	return tarGz(t, []tarFile{
		{"widgets/Chart.yaml", widgetChart},
		{"widgets/crds/widget.yaml", widgetCRD},
	})
}

type tarFile struct{ name, body string }

// tarGz returns a gzipped tarball of files.
func tarGz(t *testing.T, files []tarFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// isolatedTempRoot points os.TempDir at a fresh directory that already holds
// what a shared system temp directory typically does: a stray Chart.yaml
// left by something else and a symlink to a file outside it (on macOS, CUPS
// leaves links to printer files there, the paths meshery/meshery#10504
// reported). It returns the directory and the names it was seeded with.
func isolatedTempRoot(t *testing.T) (string, []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("os.TempDir does not read TMPDIR on Windows")
	}
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "printer.ppd")
	if err := os.WriteFile(outside, []byte("not a manifest"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Chart.yaml"), []byte(widgetChart), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "65c90935a5c4d")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", root)
	return root, entries(t, root)
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(des))
	for _, de := range des {
		names = append(names, de.Name())
	}
	slices.Sort(names)
	return names
}

// Generating a model from a URL source must not leave anything behind in the
// shared temp directory, and must not be affected by what is already there.
func TestURLSourceLeavesSharedTempDirUntouched(t *testing.T) {
	tests := []struct {
		name string
		path string
		body []byte
	}{
		{"manifest", "/widget.yaml", []byte(widgetCRD)},
		{"helm chart archive", "/widgets.tgz", chartArchive(t)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			root, before := isolatedTempRoot(t)

			pkg, err := GitHubPackageManager{PackageName: "widgets", SourceURL: srv.URL + tc.path}.GetPackage()
			if err != nil {
				t.Fatalf("GetPackage: %v", err)
			}
			comps, err := pkg.GenerateComponents("")
			if err != nil {
				t.Fatalf("GenerateComponents: %v", err)
			}
			if len(comps) != 1 || comps[0].Component.Kind != "Widget" {
				t.Fatalf("generated %d components, want exactly the Widget CRD", len(comps))
			}

			if after := entries(t, root); !slices.Equal(after, before) {
				t.Errorf("temp dir entries after generation = %v, want only the pre-existing %v", after, before)
			}
		})
	}
}

// A URL source that fails part way must still clean up after itself: the
// error is returned and the shared temp directory is left as it was.
func TestFailedURLSourceLeavesSharedTempDirUntouched(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"download fails", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}},
		// Starts with the gzip magic bytes, so it is downloaded and then
		// fails while being unpacked.
		{"archive is corrupt", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 'n', 'o', 't', ' ', 'g', 'z', 'i', 'p'})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			root, before := isolatedTempRoot(t)

			if _, err := (GitHubPackageManager{PackageName: "widgets", SourceURL: srv.URL + "/widgets.tgz"}).GetPackage(); err == nil {
				t.Fatal("GetPackage succeeded, want an error")
			}

			if after := entries(t, root); !slices.Equal(after, before) {
				t.Errorf("temp dir entries after a failed fetch = %v, want only the pre-existing %v", after, before)
			}
		})
	}
}

// A file found while walking a git repository is unpacked under the
// package's own work directory, never directly under the shared temp root.
func TestGitFileInterceptorUnpacksUnderWorkDir(t *testing.T) {
	root, before := isolatedTempRoot(t)
	workDir := t.TempDir()

	archive := filepath.Join(t.TempDir(), "chart.tgz")
	if err := os.WriteFile(archive, chartArchive(t), 0o644); err != nil {
		t.Fatal(err)
	}

	var manifest bytes.Buffer
	if err := fileInterceptor(newManifestSink(&manifest), workDir)(walkerFile(archive)); err != nil {
		t.Fatalf("fileInterceptor: %v", err)
	}
	if !bytes.Contains(manifest.Bytes(), []byte("kind: CustomResourceDefinition")) {
		t.Errorf("manifest does not contain the chart's CRD:\n%s", manifest.String())
	}
	if after := entries(t, root); !slices.Equal(after, before) {
		t.Errorf("temp dir entries after intercepting = %v, want only the pre-existing %v", after, before)
	}
	if len(entries(t, workDir)) == 0 {
		t.Error("archive was not unpacked under the work directory")
	}
}

func walkerFile(path string) walker.File {
	return walker.File{Name: filepath.Base(path), Path: path}
}
