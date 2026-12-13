package github

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/meshery/meshkit/utils/walker"
)

// chartWithCRD returns the files of a Helm chart named name whose crds/
// directory holds one CRD of kind kind.
func chartWithCRD(name, kind string) map[string]string {
	plural := strings.ToLower(kind) + "s"
	return map[string]string{
		name + "/Chart.yaml": fmt.Sprintf("apiVersion: v2\nname: %s\nversion: 1.0.0\n", name),
		name + "/crds/crd.yaml": fmt.Sprintf(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: %[1]s.example.com
spec:
  group: example.com
  names:
    kind: %[2]s
    plural: %[1]s
    singular: %[3]s
  scope: Namespaced
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
`, plural, kind, strings.ToLower(kind)),
	}
}

// commitRepo creates a git repository at path holding files and commits them.
func commitRepo(t *testing.T, path string, files map[string]string) {
	t.Helper()
	repo, err := git.PlainInit(path, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		full := filepath.Join(path, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := wt.Commit("charts", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
}

// A repository whose root holds several chart directories is walked with one
// goroutine per directory. Every chart's manifest must reach the combined
// manifest whole, so a component is generated for each chart's CRD
// (meshery/meshkit#1285). Run with -race to also catch the unsynchronized
// writes this used to make.
func TestGitWalkOfSeveralChartDirectoriesKeepsEachManifestWhole(t *testing.T) {
	kinds := []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot"}
	files := map[string]string{"README.md": "charts"}
	for _, kind := range kinds {
		for name, body := range chartWithCRD(strings.ToLower(kind), kind) {
			files[name] = body
		}
	}
	base := t.TempDir()
	commitRepo(t, filepath.Join(base, "owner", "charts"), files)

	var manifest bytes.Buffer
	sink := newManifestSink(&manifest)
	err := walker.NewGit().
		BaseURL("file://" + base).
		Owner("owner").
		Repo("charts").
		Root("").
		RegisterFileInterceptor(fileInterceptor(sink, t.TempDir())).
		RegisterDirInterceptor(dirInterceptor(sink)).
		Walk()
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}

	comps, err := GitHubPackage{Name: "charts", manifest: manifest.Bytes()}.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents: %v", err)
	}
	got := make([]string, 0, len(comps))
	for _, comp := range comps {
		got = append(got, comp.Component.Kind)
	}
	slices.Sort(got)
	if !slices.Equal(got, kinds) {
		t.Errorf("generated components %v, want one for each chart %v\nmanifest:\n%s", got, kinds, manifest.String())
	}
}

// Many interceptors appending at once must each land in the shared writer as
// one contiguous piece.
func TestManifestSinkAppendsEachConversionWhole(t *testing.T) {
	const workers, writes = 16, 50
	var out bytes.Buffer
	sink := newManifestSink(&out)

	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = sink.collect(func(w io.Writer) error {
				for range writes {
					if _, err := fmt.Fprintf(w, "%c", 'a'+i); err != nil {
						return err
					}
				}
				_, err := io.WriteString(w, "\n")
				return err
			})
		}()
	}
	wg.Wait()

	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != workers {
		t.Fatalf("got %d pieces, want %d:\n%s", len(lines), workers, out.String())
	}
	for _, line := range lines {
		if len(line) != writes || strings.Count(line, line[:1]) != writes {
			t.Errorf("piece %q was interleaved with another conversion", line)
		}
	}
}

// Output a conversion produced before failing is still appended, and its
// error is returned unchanged.
func TestManifestSinkKeepsPartialOutputAndReturnsTheError(t *testing.T) {
	var out bytes.Buffer
	boom := fmt.Errorf("boom")
	err := newManifestSink(&out).collect(func(w io.Writer) error {
		_, _ = io.WriteString(w, "partial")
		return boom
	})
	if err != boom {
		t.Errorf("collect returned %v, want %v", err, boom)
	}
	if out.String() != "partial" {
		t.Errorf("shared writer holds %q, want %q", out.String(), "partial")
	}
}
