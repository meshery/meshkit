package registration

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func svgFilesUnder(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".svg") {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return found
}

func TestWriteAndReplaceSVGKeepsWritesInsideBaseDir(t *testing.T) {
	root := t.TempDir()
	baseDir := filepath.Join(root, "ui", "svg")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bad := []struct{ dirname, filename string }{
		{"../../escaped-model", "../../escaped-model"},
		{"..", "model"},
		{".", "model"},
		{"", "model"},
		{"model", "../escaped-kind"},
		{"model", ".."},
		{"model", ""},
		{"nested/model", "model"},
		{`nested\\model`, "model"},
		{filepath.Join(root, "absolute"), "model"},
	}
	for _, tc := range bad {
		color, white, complete := WriteAndReplaceSVGWithFileSystemPath("<svg/>", "<svg/>", "<svg/>", baseDir, tc.dirname, tc.filename, true)
		if color != "" || white != "" || complete != "" {
			t.Errorf("dirname %q filename %q: expected no SVG paths, got %q %q %q", tc.dirname, tc.filename, color, white, complete)
		}
	}
	for _, path := range svgFilesUnder(t, root) {
		rel, err := filepath.Rel(baseDir, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Errorf("SVG written outside base dir: %s", path)
		}
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Errorf("unexpected entries beside the ui directory: %v", entries)
	}
}

func TestWriteAndReplaceSVGWritesOrdinaryNames(t *testing.T) {
	baseDir := filepath.Join(t.TempDir(), "svg")
	color, white, complete := WriteAndReplaceSVGWithFileSystemPath("<svg/>", "<svg/>", "<svg/>", baseDir, "Kubernetes", "Pod", false)
	if color == "" || white == "" || complete == "" {
		t.Fatalf("expected three SVG paths, got %q %q %q", color, white, complete)
	}
	for _, want := range []string{
		filepath.Join(baseDir, "Kubernetes", "color", "pod-color.svg"),
		filepath.Join(baseDir, "Kubernetes", "white", "pod-white.svg"),
		filepath.Join(baseDir, "Kubernetes", "complete", "pod-complete.svg"),
	} {
		if _, err := os.Stat(want); err != nil {
			t.Errorf("expected %s to be written: %v", want, err)
		}
	}
}

func TestWriteAndReplaceSVGDoesNotFollowLinksOutOfBaseDir(t *testing.T) {
	root := t.TempDir()
	baseDir := filepath.Join(root, "svg")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{baseDir, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(baseDir, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	color, _, _ := WriteAndReplaceSVGWithFileSystemPath("<svg/>", "", "", baseDir, "linked", "linked", true)
	if color != "" {
		t.Errorf("expected no SVG path through a link out of the base dir, got %q", color)
	}
	if files := svgFilesUnder(t, outside); len(files) != 0 {
		t.Errorf("SVG written through a link outside the base dir: %v", files)
	}
}

func TestWriteAndReplaceSVGDoesNotFollowDanglingLinksOutOfBaseDir(t *testing.T) {
	for _, variant := range []string{"color", "white", "complete"} {
		t.Run(variant, func(t *testing.T) {
			root := t.TempDir()
			baseDir := filepath.Join(root, "svg")
			dir := filepath.Join(baseDir, "model", variant)
			outside := filepath.Join(root, "outside")
			for _, d := range []string{dir, outside} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(dir, "pod-"+variant+".svg")
			if err := os.Symlink(filepath.Join(outside, "new.svg"), link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			color, white, complete := WriteAndReplaceSVGWithFileSystemPath("<svg/>", "<svg/>", "<svg/>", baseDir, "model", "pod", false)
			got := map[string]string{"color": color, "white": white, "complete": complete}[variant]
			if got != "" {
				t.Errorf("expected no SVG path through a dangling link, got %q", got)
			}
			if files := svgFilesUnder(t, outside); len(files) != 0 {
				t.Errorf("SVG written through a link outside the base dir: %v", files)
			}
		})
	}
}

func TestWriteAndReplaceSVGReportsSkippedWrites(t *testing.T) {
	blockers := map[string]func(root, modelDir string) error{
		"file in place of a directory": func(_, modelDir string) error {
			return os.WriteFile(modelDir, nil, 0o644)
		},
		"link out of the base dir": func(root, modelDir string) error {
			return os.Symlink(root, modelDir)
		},
		"dangling link": func(root, modelDir string) error {
			return os.Symlink(filepath.Join(root, "missing"), modelDir)
		},
	}
	for name, block := range blockers {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			baseDir := filepath.Join(root, "svg")
			if err := os.MkdirAll(baseDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := block(root, filepath.Join(baseDir, "model")); err != nil {
				t.Skipf("cannot set up: %v", err)
			}
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout := os.Stdout
			os.Stdout = w
			t.Cleanup(func() { os.Stdout = stdout })
			color, _, _ := WriteAndReplaceSVGWithFileSystemPath("<svg/>", "", "", baseDir, "model", "pod", false)
			os.Stdout = stdout
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			if color != "" {
				t.Errorf("expected no SVG path, got %q", color)
			}
			if !strings.Contains(string(output), "skipping SVG write") || !strings.Contains(string(output), filepath.Join("svg", "model")) {
				t.Errorf("expected the skip and its path to be reported, got %q", output)
			}
		})
	}
}
