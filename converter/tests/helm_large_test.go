package converter_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/meshery/meshkit/converter"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"
)

// largeDesign returns a design with count ConfigMaps whose data is about
// sizeEach bytes, so the manifest is count*sizeEach bytes or a bit more.
func largeDesign(count, sizeEach int) string {
	var b strings.Builder
	b.WriteString("name: big-design\nversion: 0.0.1\nschemaVersion: designs.meshery.io/v1beta1\ncomponents:\n")
	payload := strings.Repeat("x", sizeEach)
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, "  - displayName: cm-%d\n    component:\n      kind: ConfigMap\n      version: v1\n    configuration:\n      data:\n        blob: %s\n", i, payload)
	}
	return b.String()
}

// templateFiles returns every file under templates/ in a packaged chart.
func templateFiles(t *testing.T, chartData []byte) map[string]string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(chartData))
	if err != nil {
		t.Fatalf("chart is not a gzip archive: %v", err)
	}
	tr := tar.NewReader(gr)
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("reading chart archive: %v", err)
		}
		if !strings.Contains(hdr.Name, "/templates/") {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("reading %s: %v", hdr.Name, err)
		}
		files[hdr.Name] = string(body)
	}
	return files
}

// Helm refuses any chart file over loader.MaxDecompressedFileSize, so a design
// whose manifest is bigger than that has to be written as more than one file.
func TestHelmConverter_SplitsLargeManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	const count = 5
	// count files that together are a bit over the limit
	sizeEach := int(loader.MaxDecompressedFileSize)/count + 100_000
	design := largeDesign(count, sizeEach)

	chartData, err := (&converter.HelmConverter{}).Convert(design)
	if err != nil {
		t.Fatalf("export failed: %v", err)
	}

	files := templateFiles(t, []byte(chartData))
	if len(files) < 2 {
		t.Fatalf("expected the manifest to be split into several files, got %d", len(files))
	}

	seen := map[string]int{}
	total := 0
	for name, body := range files {
		if int64(len(body)) > loader.MaxDecompressedFileSize {
			t.Errorf("%s is %d bytes, over the %d limit", name, len(body), loader.MaxDecompressedFileSize)
		}
		total += len(body)
		// Every file must be whole YAML documents, never cut in the middle of one.
		for _, doc := range strings.Split(body, "\n---\n") {
			if strings.TrimSpace(strings.TrimPrefix(doc, "---\n")) == "" {
				continue
			}
			var obj struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			}
			if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
				t.Fatalf("%s holds a broken document: %v", name, err)
			}
			seen[obj.Metadata.Name]++
		}
	}
	for i := 0; i < count; i++ {
		if n := seen[fmt.Sprintf("cm-%d", i)]; n != 1 {
			t.Errorf("cm-%d appears %d times across the template files, want 1", i, n)
		}
	}
	if total < count*sizeEach {
		t.Errorf("templates hold %d bytes, less than the %d bytes of data in the design", total, count*sizeEach)
	}

	// Helm itself has to accept the packaged chart.
	if _, err := loader.LoadArchive(bytes.NewReader([]byte(chartData))); err != nil {
		t.Fatalf("Helm cannot load the exported chart: %v", err)
	}
}

// A design under the limit keeps the single templates/manifest.yaml it had before.
func TestHelmConverter_SmallManifestStaysOneFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	chartData, err := (&converter.HelmConverter{}).Convert(largeDesign(3, 1000))
	if err != nil {
		t.Fatalf("export failed: %v", err)
	}
	files := templateFiles(t, []byte(chartData))
	if len(files) != 1 {
		t.Fatalf("expected one template file, got %d", len(files))
	}
	for name := range files {
		if !strings.HasSuffix(name, "/templates/manifest.yaml") {
			t.Errorf("unexpected file name %s", name)
		}
	}
}
