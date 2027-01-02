package github

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	archiveReadme  = "# Widgets\n\nCustom resources for widgets.\n"
	archiveLicense = "                                 Apache License\n                           Version 2.0, January 2004\n                        http://www.apache.org/licenses/\n"
)

// An archive often carries files that are not manifests next to its CRDs: a
// README, a LICENSE, a file a YAML parser rejects. Such an entry is reported
// with its path in the archive and skipped; it must not cost the package the
// components of its other entries.
func TestProcessContentSkipsAnArchiveEntryItCannotRead(t *testing.T) {
	gadgetCRD := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)

	tests := []struct {
		name    string
		files   []tarFile
		want    []string
		skipped []string
	}{
		{name: "a README", files: []tarFile{{"README.md", archiveReadme}, {"crd.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: []string{"README.md"}},
		{name: "a LICENSE", files: []tarFile{{"LICENSE", archiveLicense}, {"crd.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: []string{"LICENSE"}},
		{name: "a JSON list", files: []tarFile{{"a.json", "[1, 2, 3]\n"}, {"crd.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: []string{"a.json"}},
		{name: "a file that is not valid YAML, before a manifest", files: []tarFile{{"a.yaml", brokenTemplate}, {"b.yaml", gadgetCRD}}, want: []string{"Gadget"}, skipped: []string{"a.yaml"}},
		{name: "a file that is not valid YAML, after a manifest", files: []tarFile{{"a.yaml", widgetCRD}, {"b.yaml", brokenTemplate}}, want: []string{"Widget"}, skipped: []string{"b.yaml"}},
		{name: "a file that is not valid YAML, between two manifests", files: []tarFile{{"a.yaml", widgetCRD}, {"b.yaml", brokenTemplate}, {"c.yaml", gadgetCRD}}, want: []string{"Widget", "Gadget"}, skipped: []string{"b.yaml"}},
		{name: "a broken chart", files: []tarFile{{"broken/Chart.yaml", brokenChart}, {"widget.yaml", widgetCRD}}, want: []string{"Widget"}, skipped: []string{"broken"}},
		{name: "a file that is not valid YAML, after a CRD in a folder", files: []tarFile{{"a/widget.yaml", widgetCRD}, {"z.yaml", brokenTemplate}}, want: []string{"Widget"}, skipped: []string{"z.yaml"}},
		{name: "a file that is not valid YAML, after a chart in a folder", files: []tarFile{{"a/Chart.yaml", widgetChart}, {"a/crds/widget.yaml", widgetCRD}, {"z.yaml", brokenTemplate}}, want: []string{"Widget"}, skipped: []string{"z.yaml"}},
		// The output of the chart ends with its last document, and the file
		// after the skipped one starts with its first: they must stay apart.
		{name: "a chart, a file that is not valid YAML, then a manifest", files: []tarFile{{"a/Chart.yaml", widgetChart}, {"a/crds/widget.yaml", widgetCRD}, {"b.yaml", brokenTemplate}, {"c.yaml", gadgetCRD}}, want: []string{"Widget", "Gadget"}, skipped: []string{"b.yaml"}},
		{
			name:    "a README, a broken chart and a file that is not valid YAML",
			files:   []tarFile{{"README.md", archiveReadme}, {"broken/Chart.yaml", brokenChart}, {"crd.yaml", widgetCRD}, {"templates.yaml", brokenTemplate}},
			want:    []string{"Widget"},
			skipped: []string{"README.md", "broken", "templates.yaml"},
		},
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
				for _, name := range tt.skipped {
					if want := `skipped archive entry "` + filepath.FromSlash(name) + `": `; !strings.Contains(printed, want) {
						t.Errorf("no %q in the output:\n%s", want, printed)
					}
				}
				if got := strings.Count(printed, "skipped archive entry "); got != len(tt.skipped) {
					t.Errorf("%d entries reported as skipped, want %d:\n%s", got, len(tt.skipped), printed)
				}
			})
		}
	}
}

// A chart at the root of an archive is all of it, so its error is returned.
// The report names it "." and not the directory the archive was unpacked into.
func TestProcessContentReportsABrokenChartAtTheRootOfAnArchive(t *testing.T) {
	for _, format := range archiveFormats {
		t.Run(format.name, func(t *testing.T) {
			manifest, printed, err := processDownload(t, format.pack(t, []tarFile{{"Chart.yaml", brokenChart}}))
			if err == nil || len(manifest) != 0 {
				t.Errorf("ProcessContent wrote %q with error %v, want nothing and an error", manifest, err)
			}
			if want := `skipped archive entry ".": `; !strings.Contains(printed, want) {
				t.Errorf("no %q in the output:\n%s", want, printed)
			}
		})
	}
}

// A file that is not an archive is the whole package, so its error is
// returned as before.
func TestProcessContentReturnsTheErrorOfASingleFile(t *testing.T) {
	manifest, _, err := processDownload(t, []byte(brokenTemplate))
	if err == nil || len(manifest) != 0 {
		t.Errorf("ProcessContent wrote %q with error %v, want nothing and an error", manifest, err)
	}
}
