package github

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io/fs"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

const (
	// Go template syntax is not valid YAML.
	brokenTemplate = "{{- if .Values.enabled }}\nkind: ConfigMap\n{{- end }}\n"
	brokenChart    = "apiVersion: v2\nname: [\n"
	// These parse as YAML, but do not decode into a value.
	duplicateKey       = "kind: ConfigMap\ndata:\n  a: b\ndata:\n  c: d\n"
	templatedNamespace = "kind: ConfigMap\nmetadata:\n  namespace: {{ .Values.ns }}\n"
	// Valid YAML that fails GenerateComponents when it is read as OpenAPI,
	// where "components" is an object.
	componentsList = "components:\n  - name: widgets\n"
	// Only a comment makes these values look like a CRD to the chart reader.
	commentedValues = "# kind: CustomResourceDefinition\n" + componentsList
	namespace       = "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: widgets\n"
	// The OpenAPI loader rejects a list of webhooks.
	webhookConfiguration = "apiVersion: admissionregistration.k8s.io/v1\nkind: ValidatingWebhookConfiguration\nmetadata:\n  name: widgets\nwebhooks:\n  - name: widgets.example.com\n"
	// The "openapi" of a kustomization is an object.
	kustomization = "kind: Kustomization\nopenapi:\n  path: schema.json\n"
	// The OpenAPI loader does not follow a reference to another file.
	externalRefOpenAPI = `openapi: 3.0.0
info: {title: gears, version: v1}
paths: {}
components:
  schemas:
    Gear:
      $ref: ./schemas/gear.yaml
`
	gearOpenAPI = `{
  "openapi": "3.0.0",
  "info": {"title": "gears", "version": "v1"},
  "paths": {},
  "components": {"schemas": {"Gear": {
    "type": "object",
    "properties": {"spec": {"type": "object"}},
    "x-kubernetes-group-version-kind": [{"group": "example.com", "kind": "Gear", "version": "v1"}]
  }}}
}
`
)

func bundle(documents ...string) string {
	return strings.Join(documents, "---\n")
}

func zipArchive(t *testing.T, files []tarFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var archiveFormats = []struct {
	name string
	pack func(*testing.T, []tarFile) []byte
}{{"tar.gz", tarGz}, {"zip", zipArchive}}

// processDownload runs ProcessContent on a download that is in the directory it
// is unpacked into, as URL.GetContent does. It returns the manifest and what was
// printed to the standard output.
func processDownload(t *testing.T, download []byte) (manifest []byte, printed string, err error) {
	t.Helper()
	workDir := t.TempDir()
	path := filepath.Join(workDir, "download")
	if err := os.WriteFile(path, download, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()

	var buf bytes.Buffer
	stdout := os.Stdout
	os.Stdout = out
	err = ProcessContent(&buf, workDir, path)
	os.Stdout = stdout

	text, readErr := os.ReadFile(out.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	return buf.Bytes(), string(text), err
}

// The manifests of an archive are often in a folder: GitHub wraps the source
// of a repository in one, and an operator keeps its CRDs in config/crd.
func TestProcessContentReadsTheFoldersOfAnArchive(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	// The indented "---" is a line of the description, not a separator.
	describedCRD := strings.Replace(widgetCRD, "          type: object\n", "          description: |\n            one\n            ---\n            two\n          type: object\n", 1)
	random := make([]byte, 6<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(random)

	tests := []struct {
		name    string
		files   []tarFile
		want    []string
		skipped string
		// What the message about the skipped entry says.
		message []string
	}{
		{name: "CRD in a folder", files: []tarFile{{"repo-1.0.0/widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{name: "CRDs at two depths", files: []tarFile{{"repo/a.yaml", widgetCRD}, {"repo/config/crd/b.yml", gadgetCRD}}, want: []string{"Widget", "Gadget"}},
		{name: "CRD at the top level and one in a folder", files: []tarFile{{"a.yaml", widgetCRD}, {"crds/b.yaml", gadgetCRD}}, want: []string{"Widget", "Gadget"}},
		{name: "README next to a CRD in a folder", files: []tarFile{{"repo/README.md", "# Widgets\n"}, {"repo/widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{name: "OpenAPI document in a folder", files: []tarFile{{"repo/openapi.json", gearOpenAPI}}, want: []string{"Gear"}},
		{name: "chart in a folder", files: []tarFile{{"widgets/Chart.yaml", widgetChart}, {"widgets/crds/widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{name: "chart two folders deep", files: []tarFile{{"repo/widgets/Chart.yaml", widgetChart}, {"repo/widgets/crds/widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{name: "chart at the root", files: []tarFile{{"Chart.yaml", widgetChart}, {"values.yaml", "enabled: true\n"}, {"crds/widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{
			// Only the archive itself is over Helm's limit for a file.
			name: "chart at the root of a large archive",
			files: []tarFile{
				{"Chart.yaml", widgetChart}, {"crds/widget.yaml", widgetCRD},
				{"files/a.bin", string(random[:3<<20])}, {"files/b.bin", string(random[3<<20:])},
			},
			want: []string{"Widget"},
		},
		{name: "chart in one folder and a CRD in another", files: []tarFile{{"a/Chart.yaml", widgetChart}, {"a/crds/widget.yaml", widgetCRD}, {"b/gadget.yaml", gadgetCRD}}, want: []string{"Widget", "Gadget"}},
		{name: "top-level CRD and a components list in a folder", files: []tarFile{{"config/list.yaml", componentsList}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{name: "top-level CRD and a broken template in a folder", files: []tarFile{{"config/broken.yaml", brokenTemplate}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: "config/broken.yaml"},
		{name: "top-level CRD and a broken chart two folders deep", files: []tarFile{{"repo/broken/Chart.yaml", brokenChart}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: "repo/broken"},
		{name: "top-level CRD and a kustomization in a folder", files: []tarFile{{"config/crd/kustomization.yaml", kustomization}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}},
		{name: "top-level CRD and an OpenAPI document with an external reference in a folder", files: []tarFile{{"api/openapi.yaml", externalRefOpenAPI}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: "api/openapi.yaml"},
		{name: "top-level CRD and a chart two folders deep without a CRD", files: []tarFile{{"gadget.yaml", gadgetCRD}, {"repo/widgets/Chart.yaml", widgetChart}, {"repo/widgets/values.yaml", commentedValues}}, want: []string{"Gadget"}},
		{name: "top-level CRD and a chart two folders deep with a CRD", files: []tarFile{{"gadget.yaml", gadgetCRD}, {"repo/widgets/Chart.yaml", widgetChart}, {"repo/widgets/crds/widget.yaml", widgetCRD}, {"repo/widgets/values.yaml", commentedValues}}, want: []string{"Gadget", "Widget"}},
		{name: "Namespace, then a CRD in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(namespace, widgetCRD)}}, want: []string{"Widget"}},
		{name: "two CRDs in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, gadgetCRD)}}, want: []string{"Widget", "Gadget"}},
		{name: "CRDs around other documents in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, webhookConfiguration, componentsList, "- a\n- b\n", gadgetCRD)}}, want: []string{"Widget", "Gadget"}},
		{name: "CRD, then a broken document in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, brokenTemplate)}}, want: []string{"Widget"}, skipped: "repo/all.yaml"},
		{name: "CRDs around a document with a duplicate key in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, duplicateKey, gadgetCRD)}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "CRDs around a document with an unquoted template value in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, templatedNamespace, gadgetCRD)}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "CRDs around a document with a syntax error in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, brokenTemplate, gadgetCRD)}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "syntax error in the first document of a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(brokenTemplate, widgetCRD, gadgetCRD)}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "syntax error in the last document of a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, gadgetCRD, brokenTemplate)}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "syntax error in a file of a folder with CRLF line endings", files: []tarFile{{"repo/all.yaml", strings.ReplaceAll(bundle(widgetCRD, brokenTemplate, gadgetCRD), "\n", "\r\n")}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "syntax error in a file of a folder with comments on the separators", files: []tarFile{{"repo/all.yaml", strings.Join([]string{widgetCRD, brokenTemplate, gadgetCRD}, "--- # x\n")}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
		{name: "syntax error and a CRD that starts on the separator line in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(brokenTemplate+"--- kind: CustomResourceDefinition\n"+strings.Replace(widgetCRD, "kind: CustomResourceDefinition\n", "", 1), gadgetCRD)}}, want: []string{"Gadget"}, skipped: "repo/all.yaml"},
		{name: "CRD with a separator in its description, next to a syntax error in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(describedCRD, brokenTemplate)}}, want: []string{"Widget"}, skipped: "repo/all.yaml"},
		{
			name:    "syntax error and a duplicate key in a file of a folder",
			files:   []tarFile{{"repo/all.yaml", bundle(widgetCRD, brokenTemplate, gadgetCRD, duplicateKey)}},
			want:    []string{"Widget", "Gadget"},
			skipped: "repo/all.yaml",
			// A CRD has 21 lines and the broken document 3, with a separator between them.
			message: []string{"in the document that starts at line 22: yaml: ", "in the document that starts at line 48: yaml: "},
		},
		{name: "top-level CRD and only a broken document after a separator in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle("", brokenTemplate)}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: "repo/all.yaml"},
		{name: "CRDs around an unreadable OpenAPI document in a file of a folder", files: []tarFile{{"repo/all.yaml", bundle(widgetCRD, externalRefOpenAPI, gadgetCRD)}}, want: []string{"Widget", "Gadget"}, skipped: "repo/all.yaml"},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				manifest, printed, err := processDownload(t, format.pack(t, tt.files))
				if err != nil {
					t.Fatalf("ProcessContent: %v", err)
				}
				comps, err := GitHubPackage{Name: "widgets", manifest: manifest, version: "v1.0.0"}.GenerateComponents("")
				if err != nil {
					t.Fatalf("GenerateComponents: %v", err)
				}

				var kinds []string
				for _, comp := range comps {
					kinds = append(kinds, comp.Component.Kind)
				}
				if !slices.Equal(kinds, tt.want) {
					t.Errorf("generated components = %v, want %v", kinds, tt.want)
				}
				if want := `skipped archive entry "` + filepath.FromSlash(tt.skipped) + `": `; tt.skipped != "" && !strings.Contains(printed, want) {
					t.Errorf("no %q in the output:\n%s", want, printed)
				}
				for _, want := range tt.message {
					if !strings.Contains(printed, want) {
						t.Errorf("no %q in the output:\n%s", want, printed)
					}
				}
				if tt.skipped == "" && strings.Contains(printed, "skipped archive entry") {
					t.Errorf("an entry was reported as skipped:\n%s", printed)
				}
			})
		}
	}
}

func TestProcessContentFailsForAnArchive(t *testing.T) {
	tests := []struct {
		name  string
		files []tarFile
		want  string
	}{
		{name: "without entries", want: "holds no CRD or OpenAPI document"},
		{name: "without manifests", files: []tarFile{{"repo/README.md", "# Widgets\n"}, {"repo/list.yaml", componentsList}}, want: "holds no CRD or OpenAPI document"},
		{name: "with only a broken file in a folder", files: []tarFile{{"repo/broken.yaml", brokenTemplate}}, want: "yaml: "},
		{name: "with only a broken document after a separator in a folder", files: []tarFile{{"repo/broken.yaml", bundle("", brokenTemplate)}}, want: "yaml: "},
		{name: "with a broken file at the top level", files: []tarFile{{"broken.yaml", brokenTemplate}, {"widget.yaml", widgetCRD}}, want: "yaml: "},
		{name: "with a broken chart at the top level", files: []tarFile{{"broken/Chart.yaml", brokenChart}, {"widget.yaml", widgetCRD}}, want: "Chart.yaml"},
		{name: "with a broken file at the top level after a CRD in a folder", files: []tarFile{{"a/widget.yaml", widgetCRD}, {"z.yaml", brokenTemplate}}, want: "yaml: "},
		{name: "with a broken file at the top level after a chart in a folder", files: []tarFile{{"a/Chart.yaml", widgetChart}, {"a/crds/widget.yaml", widgetCRD}, {"z.yaml", brokenTemplate}}, want: "yaml: "},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				manifest, _, err := processDownload(t, format.pack(t, tt.files))
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("ProcessContent error = %v, want one with %q", err, tt.want)
				}
				if len(manifest) != 0 {
					t.Errorf("ProcessContent wrote %q, want nothing", manifest)
				}
			})
		}
	}
}

func TestGetPackageErrorCodeForAnArchive(t *testing.T) {
	tests := []struct {
		name  string
		files []tarFile
		want  string
	}{
		{name: "without entries", want: ErrNoComponentsInArchiveCode},
		{name: "without manifests", files: []tarFile{{"repo/README.md", "# Widgets\n"}, {"repo/list.yaml", componentsList}}, want: ErrNoComponentsInArchiveCode},
		{name: "with a broken file at the top level", files: []tarFile{{"broken.yaml", brokenTemplate}, {"widget.yaml", widgetCRD}}, want: ErrGenerateGitHubPackageCode},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				archive := format.pack(t, tt.files)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write(archive)
				}))
				defer srv.Close()

				_, err := GitHubPackageManager{PackageName: "widgets", SourceURL: srv.URL + "/v1.0.0"}.GetPackage()
				if err == nil {
					t.Fatal("GetPackage gave no error")
				}
				if got := meshkiterrors.GetCode(err); got != tt.want {
					t.Errorf("error code = %q, want %q: %v", got, tt.want, err)
				}
			})
		}
	}
}

// Some tools record no permissions for a folder of a zip.
func TestProcessContentPassesOverAFolderItCannotRead(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	folder := &zip.FileHeader{Name: "empty/"}
	folder.SetMode(fs.ModeDir)
	if _, err := zw.CreateHeader(folder); err != nil {
		t.Fatal(err)
	}
	w, err := zw.Create("widget.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(widgetCRD)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	manifest, _, err := processDownload(t, buf.Bytes())
	if err != nil || !strings.Contains(string(manifest), "kind: CustomResourceDefinition") {
		t.Errorf("ProcessContent wrote %q with error %v, want the CRD", manifest, err)
	}
}

// Only an archive without output is an error.
func TestProcessContentPassesOverASingleFileWithoutOutput(t *testing.T) {
	manifest, _, err := processDownload(t, []byte{0x00, 0x01, 0x02})
	if err != nil || len(manifest) != 0 {
		t.Errorf("ProcessContent wrote %q with error %v, want neither", manifest, err)
	}
}

// A repository walk writes every file to the same output.
func TestFileInterceptorReadsAFileAfterAChartArchive(t *testing.T) {
	for _, chart := range []string{"widgets", "repo/widgets"} {
		t.Run(chart, func(t *testing.T) {
			repo := t.TempDir()
			var manifest bytes.Buffer
			intercept := fileInterceptor(&manifest, t.TempDir())
			for _, file := range []struct {
				name string
				body []byte
			}{
				{"chart.tgz", tarGz(t, []tarFile{{chart + "/Chart.yaml", widgetChart}, {chart + "/crds/widget.yaml", widgetCRD}})},
				{"widget.yaml", []byte(widgetCRD)},
			} {
				path := filepath.Join(repo, file.name)
				if err := os.WriteFile(path, file.body, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := intercept(walkerFile(path)); err != nil {
					t.Fatalf("fileInterceptor(%s): %v", file.name, err)
				}
			}

			comps, err := GitHubPackage{Name: "widgets", manifest: manifest.Bytes(), version: "v1.0.0"}.GenerateComponents("")
			if err != nil || len(comps) != 2 {
				t.Errorf("GenerateComponents gave %d components with error %v, want 2 and none", len(comps), err)
			}
		})
	}
}

func TestConvertArchiveReportsAFileItCannotOpen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "repo", "widget.yaml")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(widgetCRD), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("this user can read a file without read permission")
	}

	var manifest bytes.Buffer
	if err := convertArchive(&manifest, root); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("convertArchive error = %v, want the error of the file", err)
	}
	if manifest.Len() != 0 {
		t.Errorf("convertArchive wrote %q, want nothing", manifest.String())
	}
}

// Repositories commit symlinks, and GitHub keeps them in its archives. One link
// must not fail the archive.
func TestProcessContentSkipsLinksInArchives(t *testing.T) {
	var tarball bytes.Buffer
	gw := gzip.NewWriter(&tarball)
	tw := tar.NewWriter(gw)
	for _, h := range []*tar.Header{
		{Name: "repo/link.yaml", Typeflag: tar.TypeSymlink, Linkname: "widget.yaml"},
		{Name: "repo/widget.yaml", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(widgetCRD))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tw.Write([]byte(widgetCRD)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tw.Close(), gw.Close()); err != nil {
		t.Fatal(err)
	}

	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	link := &zip.FileHeader{Name: "repo/link.yaml"}
	link.SetMode(os.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("widget.yaml")); err != nil {
		t.Fatal(err)
	}
	if w, err = zw.Create("repo/widget.yaml"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(widgetCRD)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	for name, download := range map[string][]byte{"tar.gz": tarball.Bytes(), "zip": zipped.Bytes()} {
		t.Run(name, func(t *testing.T) {
			manifest, _, err := processDownload(t, download)
			if err != nil {
				t.Fatalf("ProcessContent() error = %v", err)
			}
			if got := strings.Count(string(manifest), "kind: CustomResourceDefinition"); got != 1 {
				t.Errorf("manifest has %d CRDs, want 1:\n%s", got, manifest)
			}
		})
	}
}

// The file starts like an empty zip, but the zip after it has a CRD.
func TestProcessContentReadsAZipAfterAnEmptyOne(t *testing.T) {
	var download bytes.Buffer
	if err := zip.NewWriter(&download).Close(); err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(&download)
	w, err := zw.Create("widget.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(widgetCRD)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	manifest, _, err := processDownload(t, download.Bytes())
	if err != nil {
		t.Fatalf("ProcessContent() error = %v", err)
	}
	if !strings.Contains(string(manifest), "kind: CustomResourceDefinition") {
		t.Errorf("manifest has no CRD:\n%s", manifest)
	}
}
