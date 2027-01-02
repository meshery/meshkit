package registration

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAndReplaceSVGWithFileSystemPath_Containment(t *testing.T) {
	const sampleSVG = `<svg xmlns="http://www.w3.org/2000/svg"></svg>`

	t.Run("valid model and component names write inside baseDir", func(t *testing.T) {
		baseDir := t.TempDir()
		colorPath, whitePath, completePath := WriteAndReplaceSVGWithFileSystemPath(
			sampleSVG, sampleSVG, sampleSVG,
			baseDir, "kubernetes", "Pod", false,
		)
		if colorPath == "" || whitePath == "" || completePath == "" {
			t.Fatalf("expected all SVG paths, got color=%q white=%q complete=%q", colorPath, whitePath, completePath)
		}
		for _, p := range []string{
			filepath.Join(baseDir, "kubernetes", "color", "pod-color.svg"),
			filepath.Join(baseDir, "kubernetes", "white", "pod-white.svg"),
			filepath.Join(baseDir, "kubernetes", "complete", "pod-complete.svg"),
		} {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("expected SVG file at %q: %v", p, err)
			}
		}
	})

	t.Run("rejects traversal dirname and filename without writing outside baseDir", func(t *testing.T) {
		parent := t.TempDir()
		baseDir := filepath.Join(parent, "svg-root")
		if err := os.MkdirAll(baseDir, 0o755); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			dirname  string
			filename string
		}{
			{dirname: "../escaped", filename: "pod"},
			{dirname: "kubernetes", filename: "../escaped"},
			{dirname: "a/b", filename: "pod"},
			{dirname: "kubernetes", filename: `..\escaped`},
			{dirname: "..", filename: "pod"},
			{dirname: "kubernetes", filename: "."},
		}
		for _, tc := range cases {
			c, w, cmp := WriteAndReplaceSVGWithFileSystemPath(
				sampleSVG, sampleSVG, sampleSVG,
				baseDir, tc.dirname, tc.filename, false,
			)
			if c != "" || w != "" || cmp != "" {
				t.Errorf("expected empty paths for dirname=%q filename=%q, got (%q, %q, %q)", tc.dirname, tc.filename, c, w, cmp)
			}
		}

		if _, err := os.Stat(filepath.Join(parent, "escaped")); !os.IsNotExist(err) {
			t.Fatalf("traversal created unexpected file/dir outside baseDir: err=%v", err)
		}
	})
}
