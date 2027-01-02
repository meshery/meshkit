package github

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/meshery/meshkit/utils/walker"
)

func TestRecursiveWalkFunctional(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test-recursive-walk")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	r, err := git.PlainInit(tempDir, false)
	if err != nil {
		t.Fatalf("Failed to init git repo: %v", err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatalf("Failed to get worktree: %v", err)
	}

	createFile(t, tempDir, "root.yaml", "content")
	createFile(t, tempDir, "root.json", "content")
	createFile(t, tempDir, "level1/level1.yaml", "content")
	createFile(t, tempDir, "level1/level1.txt", "content")
	createFile(t, tempDir, "level1/level2/level2.yaml", "content")
	createFile(t, tempDir, "level1/pack-1.0.0.tar.gz", "content")

	_, err = w.Add(".")
	if err != nil {
		t.Fatalf("Failed to add files: %v", err)
	}
	_, err = w.Commit("Initial commit", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("Failed to commit: %v", err)
	}

	tests := []struct {
		name       string
		recursive  bool
		maxDepth   int
		extensions []string
		wantFiles  []string
	}{
		{
			name:       "Non-recursive (Root only, all types)",
			recursive:  false,
			maxDepth:   0,
			extensions: nil,
			wantFiles:  []string{"root.yaml", "root.json"},
		},
		{
			name:       "Recursive Unlimited (All types)",
			recursive:  true,
			maxDepth:   0,
			extensions: nil,
			wantFiles:  []string{"root.yaml", "root.json", "level1.yaml", "level1.txt", "level2.yaml", "pack-1.0.0.tar.gz"},
		},
		{
			name:       "Recursive MaxDepth 1 (All types)",
			recursive:  true,
			maxDepth:   1,
			extensions: nil,
			wantFiles:  []string{"root.yaml", "root.json", "level1.yaml", "level1.txt", "pack-1.0.0.tar.gz"},
		},
		{
			name:       "Recursive MaxDepth 2 (All types)",
			recursive:  true,
			maxDepth:   2,
			extensions: nil,
			wantFiles:  []string{"root.yaml", "root.json", "level1.yaml", "level1.txt", "level2.yaml", "pack-1.0.0.tar.gz"},
		},
		{
			name:       "Recursive Filtered (.yaml only)",
			recursive:  true,
			maxDepth:   0,
			extensions: []string{".yaml"},
			wantFiles:  []string{"root.yaml", "level1.yaml", "level2.yaml"},
		},
		{
			name:       "Recursive Filtered (.yaml, .json)",
			recursive:  true,
			maxDepth:   0,
			extensions: []string{".yaml", ".json"},
			wantFiles:  []string{"root.yaml", "root.json", "level1.yaml", "level2.yaml"},
		},
		{
			name:       "Recursive MaxDepth 1 Filtered (.yaml)",
			recursive:  true,
			maxDepth:   1,
			extensions: []string{".yaml"},
			wantFiles:  []string{"root.yaml", "level1.yaml"},
		},
		{
			// A compound extension has two segments. filepath.Ext only returns
			// the last one, so this filter matched nothing before the fix.
			name:       "Recursive Filtered (compound .tar.gz)",
			recursive:  true,
			maxDepth:   0,
			extensions: []string{".tar.gz"},
			wantFiles:  []string{"pack-1.0.0.tar.gz"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoPath := filepath.ToSlash(tempDir)
			if !strings.HasPrefix(repoPath, "/") {
				repoPath = "/" + repoPath
			}
			fileURL := "file://" + repoPath

			walkerInst := walker.NewGit().
				Owner("").
				Repo("").
				BaseURL(fileURL).
				Branch("master").
				Root("").
				MaxDepth(tt.maxDepth).
				AllowedExtensions(tt.extensions)

			var collectedFiles []string
			walkerInst.RegisterFileInterceptor(func(f walker.File) error {
				collectedFiles = append(collectedFiles, f.Name)
				return nil
			})

			if tt.recursive {
				walkerInst.Root("/**")
			} else {
				walkerInst.Root("")
			}

			err := walkerInst.Walk()
			if err != nil {
				t.Fatalf("Walk failed: %v", err)
			}

			assertFilesEqual(t, collectedFiles, tt.wantFiles)
		})
	}
}

// A stray non-manifest file, or a manifest that cannot be parsed, must not fail
// the whole recursive import: the interceptor's rejection is logged and the
// valid manifests still come through.
func TestRecursiveImportContinuesPastRejectedFiles(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test-recursive-import")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	r, err := git.PlainInit(tempDir, false)
	if err != nil {
		t.Fatalf("Failed to init git repo: %v", err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatalf("Failed to get worktree: %v", err)
	}

	createFile(t, tempDir, "manifests/service.yaml", "apiVersion: v1\nkind: Service\nmetadata:\n  name: demo\n")
	createFile(t, tempDir, "manifests/broken.yaml", "this is not a mapping\n")
	createFile(t, tempDir, "README.md", "# Demo\n\nnot a manifest\n")
	createFile(t, tempDir, "notes.txt", "notes\n")
	createFile(t, tempDir, "install.sh", "#!/bin/sh\necho hi\n")

	_, err = w.Add(".")
	if err != nil {
		t.Fatalf("Failed to add files: %v", err)
	}
	_, err = w.Commit("Initial commit", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("Failed to commit: %v", err)
	}

	workDir, err := os.MkdirTemp("", "test-recursive-unpack")
	if err != nil {
		t.Fatalf("Failed to create work dir: %v", err)
	}
	defer os.RemoveAll(workDir)

	repoPath := filepath.ToSlash(tempDir)
	if !strings.HasPrefix(repoPath, "/") {
		repoPath = "/" + repoPath
	}

	var manifest bytes.Buffer
	walkerInst := walker.NewGit().
		Owner("").
		Repo("").
		BaseURL("file://" + repoPath).
		Branch("master").
		Root("/**").
		AllowedExtensions([]string{".yaml", ".yml", ".json"}).
		RegisterFileInterceptor(fileInterceptor(newManifestSink(&manifest), workDir)).
		RegisterDirInterceptor(dirInterceptor(newManifestSink(&manifest), true))

	if err := walkerInst.Walk(); err != nil {
		t.Fatalf("Recursive import failed on files the interceptor rejected: %v", err)
	}
	if !strings.Contains(manifest.String(), "kind: Service") {
		t.Errorf("manifest is missing the valid Service:\n%s", manifest.String())
	}
}

// A Helm chart the directory interceptor cannot convert must not end the
// recursive import: the broken chart's subtree is skipped and the valid chart
// and manifest next to it still come through.
func TestRecursiveImportContinuesPastRejectedDirectories(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test-recursive-dirs")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	r, err := git.PlainInit(tempDir, false)
	if err != nil {
		t.Fatalf("Failed to init git repo: %v", err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatalf("Failed to get worktree: %v", err)
	}

	createFile(t, tempDir, "charts/ok/Chart.yaml", "apiVersion: v2\nname: widgets\nversion: 1.0.0\n")
	createFile(t, tempDir, "charts/ok/crds/widget.yaml", widgetCRD)
	createFile(t, tempDir, "charts/broken/Chart.yaml", "")
	createFile(t, tempDir, "manifests/service.yaml", "apiVersion: v1\nkind: Service\nmetadata:\n  name: demo\n")

	_, err = w.Add(".")
	if err != nil {
		t.Fatalf("Failed to add files: %v", err)
	}
	_, err = w.Commit("Initial commit", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("Failed to commit: %v", err)
	}

	workDir, err := os.MkdirTemp("", "test-recursive-unpack")
	if err != nil {
		t.Fatalf("Failed to create work dir: %v", err)
	}
	defer os.RemoveAll(workDir)

	repoPath := filepath.ToSlash(tempDir)
	if !strings.HasPrefix(repoPath, "/") {
		repoPath = "/" + repoPath
	}

	var manifest bytes.Buffer
	walkerInst := walker.NewGit().
		Owner("").
		Repo("").
		BaseURL("file://" + repoPath).
		Branch("master").
		Root("/**").
		AllowedExtensions([]string{".yaml", ".yml", ".json"}).
		RegisterFileInterceptor(fileInterceptor(newManifestSink(&manifest), workDir)).
		RegisterDirInterceptor(dirInterceptor(newManifestSink(&manifest), true))

	if err := walkerInst.Walk(); err != nil {
		t.Fatalf("Recursive import failed on a directory the interceptor rejected: %v", err)
	}
	for _, want := range []string{"kind: Service", "kind: CustomResourceDefinition"} {
		if !strings.Contains(manifest.String(), want) {
			t.Errorf("manifest is missing %q:\n%s", want, manifest.String())
		}
	}
}

// The default allow-list must keep the archives the file interceptor unpacks:
// a root holding only a chart archive still yields the chart's manifest.
func TestRecursiveImportUnpacksDefaultArchiveInput(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test-recursive-archive")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	r, err := git.PlainInit(tempDir, false)
	if err != nil {
		t.Fatalf("Failed to init git repo: %v", err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatalf("Failed to get worktree: %v", err)
	}

	createFile(t, tempDir, "charts/redis-1.0.0.tgz", string(chartArchive(t)))

	_, err = w.Add(".")
	if err != nil {
		t.Fatalf("Failed to add files: %v", err)
	}
	_, err = w.Commit("Initial commit", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("Failed to commit: %v", err)
	}

	workDir, err := os.MkdirTemp("", "test-recursive-unpack")
	if err != nil {
		t.Fatalf("Failed to create work dir: %v", err)
	}
	defer os.RemoveAll(workDir)

	repoPath := filepath.ToSlash(tempDir)
	if !strings.HasPrefix(repoPath, "/") {
		repoPath = "/" + repoPath
	}

	var manifest bytes.Buffer
	walkerInst := walker.NewGit().
		Owner("").
		Repo("").
		BaseURL("file://" + repoPath).
		Branch("master").
		Root("/**").
		AllowedExtensions([]string{".yaml", ".yml", ".json", ".tgz", ".tar.gz", ".zip"}).
		RegisterFileInterceptor(fileInterceptor(newManifestSink(&manifest), workDir)).
		RegisterDirInterceptor(dirInterceptor(newManifestSink(&manifest), true))

	if err := walkerInst.Walk(); err != nil {
		t.Fatalf("Recursive import failed on a chart archive: %v", err)
	}
	if !strings.Contains(manifest.String(), "kind: CustomResourceDefinition") {
		t.Errorf("manifest is missing the archive's CRD:\n%s", manifest.String())
	}
}

// A Helm chart is converted once, as a directory. In a recursive walk the
// interceptor must then stop the walker from descending into that chart, or the
// chart's own files are converted a second time and its template syntax aborts
// the walk.
func TestDirInterceptorSkipsProcessedHelmChartWhenRecursive(t *testing.T) {
	chartDir := filepath.Join(t.TempDir(), "demo-chart")
	createFile(t, chartDir, "Chart.yaml", "apiVersion: v2\nname: demo\nversion: 0.1.0\n")
	createFile(t, chartDir, "values.yaml", "replicaCount: 1\n")
	createFile(t, chartDir, "templates/configmap.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\n")

	plainDir := filepath.Join(t.TempDir(), "manifests")
	createFile(t, plainDir, "service.yaml", "apiVersion: v1\nkind: Service\n")

	tests := []struct {
		name      string
		path      string
		recursive bool
		wantSkip  bool
	}{
		{"recursive walk skips a processed chart", chartDir, true, true},
		{"non-recursive walk keeps the chart directory", chartDir, false, false},
		{"recursive walk keeps a directory that is not a chart", plainDir, true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interceptor := dirInterceptor(newManifestSink(io.Discard), tt.recursive)
			err := interceptor(walker.Directory{Name: filepath.Base(tt.path), Path: tt.path})
			if tt.wantSkip {
				if !errors.Is(err, filepath.SkipDir) {
					t.Fatalf("expected filepath.SkipDir, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no skip, got %v", err)
			}
		})
	}
}

func assertFilesEqual(t *testing.T, got, want []string) {
	gotMap := make(map[string]struct{})
	for _, f := range got {
		gotMap[f] = struct{}{}
	}
	failed := false
	for _, f := range want {
		if _, ok := gotMap[f]; !ok {
			t.Errorf("missing expected file: %s", f)
			failed = true
		} else {
			delete(gotMap, f)
		}
	}
	if len(gotMap) > 0 {
		for f := range gotMap {
			t.Errorf("unexpected file collected: %s", f)
			failed = true
		}
	}
	if failed {
		t.Errorf("Got: %v", got)
		t.Errorf("Want: %v", want)
	}
}

func createFile(t *testing.T, base, path, content string) {
	fullPath := filepath.Join(base, path)
	err := os.MkdirAll(filepath.Dir(fullPath), 0755)
	if err != nil {
		t.Fatalf("Failed to create dirs: %v", err)
	}
	err = os.WriteFile(fullPath, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create file: %v", err)
	}
}
