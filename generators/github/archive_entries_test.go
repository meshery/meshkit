package github

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type archiveEntry struct {
	name string
	body string
}

func writeTarGzArchive(t *testing.T, path string, entries []archiveEntry) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("failed to create archive: %v", err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: 0o600, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatalf("failed to write the header of %s: %v", entry.name, err)
		}
		if _, err := tarWriter.Write([]byte(entry.body)); err != nil {
			t.Fatalf("failed to write %s: %v", entry.name, err)
		}
	}
	for _, closer := range []func() error{tarWriter.Close, gzipWriter.Close, file.Close} {
		if err := closer(); err != nil {
			t.Fatalf("failed to finish the archive: %v", err)
		}
	}
}

func writeZipArchive(t *testing.T, path string, entries []archiveEntry) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("failed to create archive: %v", err)
	}
	zipWriter := zip.NewWriter(file)
	for _, entry := range entries {
		entryWriter, err := zipWriter.Create(entry.name)
		if err != nil {
			t.Fatalf("failed to add %s: %v", entry.name, err)
		}
		if _, err := entryWriter.Write([]byte(entry.body)); err != nil {
			t.Fatalf("failed to write %s: %v", entry.name, err)
		}
	}
	for _, closer := range []func() error{zipWriter.Close, file.Close} {
		if err := closer(); err != nil {
			t.Fatalf("failed to finish the archive: %v", err)
		}
	}
}

var archiveFormats = []struct {
	name  string
	write func(*testing.T, string, []archiveEntry)
}{
	{name: "tar.gz", write: writeTarGzArchive},
	{name: "zip", write: writeZipArchive},
}

// processArchive unpacks an archive next to the downloaded file, as
// URL.GetContent does, and returns the manifest that ProcessContent wrote.
func processArchive(t *testing.T, write func(*testing.T, string, []archiveEntry), entries []archiveEntry) ([]byte, error) {
	t.Helper()
	workDir := t.TempDir()
	archivePath := filepath.Join(workDir, "download")
	write(t, archivePath, entries)

	var manifest bytes.Buffer
	err := ProcessContent(&manifest, workDir, archivePath)
	return manifest.Bytes(), err
}

const (
	archiveReadme  = "# Widgets\n\nCustom resources for widgets.\n"
	archiveLicense = "                                 Apache License\n                           Version 2.0, January 2004\n                        http://www.apache.org/licenses/\n"
	// Go template syntax is not valid YAML.
	archiveTemplate = "{{- if .Values.enabled }}\napiVersion: v1\nkind: ConfigMap\n{{- end }}\n"
)

// An archive often carries files that are not manifests next to its CRDs: a
// README, a LICENSE, a file a YAML parser rejects. Such an entry is skipped;
// it must not cost the package the components of its other entries.
func TestProcessContentSkipsAnArchiveEntryItCannotRead(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)

	tests := []struct {
		name    string
		entries []archiveEntry
		want    []string
	}{
		{
			name:    "a README",
			entries: []archiveEntry{{"README.md", archiveReadme}, {"crd.yaml", widgetCRD}},
			want:    []string{"Widget"},
		},
		{
			name:    "a LICENSE",
			entries: []archiveEntry{{"LICENSE", archiveLicense}, {"crd.yaml", widgetCRD}},
			want:    []string{"Widget"},
		},
		{
			name:    "a JSON list",
			entries: []archiveEntry{{"a.json", "[1, 2, 3]\n"}, {"crd.yaml", widgetCRD}},
			want:    []string{"Widget"},
		},
		{
			name:    "a file that is not valid YAML, before a manifest",
			entries: []archiveEntry{{"a.yaml", archiveTemplate}, {"b.yaml", gadgetCRD}},
			want:    []string{"Gadget"},
		},
		{
			name:    "a file that is not valid YAML, after a manifest",
			entries: []archiveEntry{{"a.yaml", widgetCRD}, {"b.yaml", archiveTemplate}},
			want:    []string{"Widget"},
		},
		{
			name:    "a file that is not valid YAML, between two manifests",
			entries: []archiveEntry{{"a.yaml", widgetCRD}, {"b.yaml", archiveTemplate}, {"c.yaml", gadgetCRD}},
			want:    []string{"Widget", "Gadget"},
		},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				manifest, err := processArchive(t, format.write, tt.entries)
				if err != nil {
					t.Fatalf("ProcessContent: %v", err)
				}

				pkg := GitHubPackage{Name: "widgets", manifest: manifest, version: "v1.0.0"}
				comps, err := pkg.GenerateComponents("")
				if err != nil {
					t.Fatalf("GenerateComponents: %v", err)
				}

				kinds := []string{}
				for _, comp := range comps {
					kinds = append(kinds, comp.Component.Kind)
				}
				if !reflect.DeepEqual(kinds, tt.want) {
					t.Errorf("generated components = %v, want %v", kinds, tt.want)
				}
			})
		}
	}
}

// The output of a chart ends with its last document, and the output of a
// plain file starts with its first one. Written one after the other they
// would be one document with every key twice, which the YAML decoder rejects,
// so ProcessContent writes a separator between the two.
func TestProcessContentKeepsTheEntriesOfAnArchiveApart(t *testing.T) {
	replaceKind := func(name, kind string) string {
		return strings.NewReplacer("widget", name, "Widget", kind).Replace(widgetCRD)
	}
	gadgetCRD := replaceKind("gadget", "Gadget")
	sprocketCRD := replaceKind("sprocket", "Sprocket")
	chart := func(name string) archiveEntry {
		return archiveEntry{name + "/Chart.yaml", "apiVersion: v2\nname: " + name + "\nversion: 0.1.0\n"}
	}

	tests := []struct {
		name    string
		entries []archiveEntry
		want    []string
	}{
		{
			name:    "a chart, then a manifest",
			entries: []archiveEntry{chart("a-chart"), {"a-chart/crds/widget.yaml", widgetCRD}, {"b.yaml", gadgetCRD}},
			want:    []string{"Widget", "Gadget"},
		},
		{
			name:    "a chart with two CRDs, then a manifest",
			entries: []archiveEntry{chart("a-chart"), {"a-chart/crds/a.yaml", widgetCRD}, {"a-chart/crds/b.yaml", sprocketCRD}, {"c.yaml", gadgetCRD}},
			want:    []string{"Widget", "Sprocket", "Gadget"},
		},
		{
			name:    "a chart, a file that is not valid YAML, then a manifest",
			entries: []archiveEntry{chart("a-chart"), {"a-chart/crds/widget.yaml", widgetCRD}, {"b.yaml", archiveTemplate}, {"c.yaml", gadgetCRD}},
			want:    []string{"Widget", "Gadget"},
		},
		{
			name:    "a manifest, then a chart",
			entries: []archiveEntry{{"a.yaml", gadgetCRD}, chart("z-chart"), {"z-chart/crds/widget.yaml", widgetCRD}},
			want:    []string{"Gadget", "Widget"},
		},
		{
			name:    "two charts",
			entries: []archiveEntry{chart("a-chart"), {"a-chart/crds/widget.yaml", widgetCRD}, chart("b-chart"), {"b-chart/crds/gadget.yaml", gadgetCRD}},
			want:    []string{"Widget", "Gadget"},
		},
		{
			name:    "two manifests",
			entries: []archiveEntry{{"a.yaml", widgetCRD}, {"b.yaml", gadgetCRD}},
			want:    []string{"Widget", "Gadget"},
		},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				manifest, err := processArchive(t, format.write, tt.entries)
				if err != nil {
					t.Fatalf("ProcessContent: %v", err)
				}

				pkg := GitHubPackage{Name: "widgets", manifest: manifest, version: "v1.0.0"}
				comps, err := pkg.GenerateComponents("")
				if err != nil {
					t.Fatalf("GenerateComponents: %v", err)
				}

				kinds := []string{}
				for _, comp := range comps {
					kinds = append(kinds, comp.Component.Kind)
				}
				if !reflect.DeepEqual(kinds, tt.want) {
					t.Errorf("generated components = %v, want %v", kinds, tt.want)
				}
			})
		}
	}
}

// The separator is written only where two entries would run together. Where
// they are apart already, the output is the output of the one followed by the
// output of the other, as it was before: a separator there would add an empty
// document, and GenerateComponents logs a failure to read the group of every
// empty document when it filters by group.
func TestProcessContentAddsASeparatorOnlyBetweenEntriesThatWouldRunTogether(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	chart := func(name, crd string) []archiveEntry {
		return []archiveEntry{
			{name + "/Chart.yaml", "apiVersion: v2\nname: " + name + "\nversion: 0.1.0\n"},
			{name + "/crds/crd.yaml", crd},
		}
	}

	tests := []struct {
		name      string
		first     []archiveEntry
		second    []archiveEntry
		separator string
	}{
		{name: "a chart, then a manifest", first: chart("a-chart", widgetCRD), second: []archiveEntry{{"b.yaml", gadgetCRD}}, separator: "\n---\n"},
		{name: "a manifest, then a chart", first: []archiveEntry{{"a.yaml", widgetCRD}}, second: chart("z-chart", gadgetCRD)},
		{name: "two charts", first: chart("a-chart", widgetCRD), second: chart("b-chart", gadgetCRD)},
		{name: "two manifests", first: []archiveEntry{{"a.yaml", widgetCRD}}, second: []archiveEntry{{"b.yaml", gadgetCRD}}},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				manifestOf := func(entries []archiveEntry) string {
					manifest, err := processArchive(t, format.write, entries)
					if err != nil {
						t.Fatalf("ProcessContent: %v", err)
					}
					return string(manifest)
				}

				both := append(append([]archiveEntry{}, tt.first...), tt.second...)
				want := manifestOf(tt.first) + tt.separator + manifestOf(tt.second)
				if got := manifestOf(both); got != want {
					t.Errorf("manifest of both entries:\n%s\nwant the manifest of the first, %q, the manifest of the second:\n%s", got, tt.separator, want)
				}
			})
		}
	}
}

// captureStdout returns what f prints to the standard output. It replaces
// os.Stdout while f runs, so it is not for tests that run in parallel.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to open a pipe: %v", err)
	}
	type output struct {
		text []byte
		err  error
	}
	printed := make(chan output, 1)
	go func() {
		text, err := io.ReadAll(reader)
		_ = reader.Close()
		printed <- output{text, err}
	}()

	stdout := os.Stdout
	os.Stdout = writer
	func() {
		defer func() {
			os.Stdout = stdout
			_ = writer.Close()
		}()
		f()
	}()

	got := <-printed
	if got.err != nil {
		t.Fatalf("failed to read the standard output: %v", got.err)
	}
	return string(got.text)
}

// The error of a conversion names its file only as a path in the directory
// the archive was unpacked into, so the report of a skipped entry starts with
// the path of the entry in the archive.
func TestProcessContentReportsASkippedEntryWithItsPath(t *testing.T) {
	entries := []archiveEntry{
		{"README.md", archiveReadme},
		{"broken-chart/Chart.yaml", "apiVersion: v2\nname: [\n"},
		{"crd.yaml", widgetCRD},
		{"templates.yaml", archiveTemplate},
	}
	skipped := []string{"README.md", "broken-chart", "templates.yaml"}

	for _, format := range archiveFormats {
		t.Run(format.name, func(t *testing.T) {
			var err error
			report := captureStdout(t, func() {
				_, err = processArchive(t, format.write, entries)
			})
			if err != nil {
				t.Fatalf("ProcessContent: %v", err)
			}

			for _, name := range skipped {
				if !strings.Contains(report, `skipped archive entry "`+name+`": `) {
					t.Errorf("no report for the skipped entry %s in:\n%s", name, report)
				}
			}
			if got := strings.Count(report, "skipped archive entry "); got != len(skipped) {
				t.Errorf("%d entries reported as skipped, want %d:\n%s", got, len(skipped), report)
			}
		})
	}
}

// When nothing in an archive can be read, the reason is still returned: an
// import that delivered nothing must not look like a success.
func TestProcessContentFailsWhenNoArchiveEntryCanBeRead(t *testing.T) {
	tests := []struct {
		name    string
		entries []archiveEntry
	}{
		{name: "only a README", entries: []archiveEntry{{"README.md", archiveReadme}}},
		{name: "a README and a LICENSE", entries: []archiveEntry{{"LICENSE", archiveLicense}, {"README.md", archiveReadme}}},
		{name: "only a file that is not valid YAML", entries: []archiveEntry{{"a.yaml", archiveTemplate}}},
	}

	for _, format := range archiveFormats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				manifest, err := processArchive(t, format.write, tt.entries)
				if err == nil {
					t.Fatal("ProcessContent returned no error for an archive with nothing to read")
				}
				if len(manifest) != 0 {
					t.Errorf("ProcessContent wrote %q, want nothing", manifest)
				}
			})
		}
	}
}

// A file that is not an archive is the whole package, so its error is
// returned as before.
func TestProcessContentReturnsTheErrorOfASingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "download")
	if err := os.WriteFile(path, []byte(archiveTemplate), 0o600); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	var manifest bytes.Buffer
	if err := ProcessContent(&manifest, t.TempDir(), path); err == nil {
		t.Fatal("ProcessContent returned no error for a file it cannot read")
	}
	if manifest.Len() != 0 {
		t.Errorf("ProcessContent wrote %q, want nothing", manifest.String())
	}
}
