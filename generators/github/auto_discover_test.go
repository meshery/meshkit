package github

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	meshkiterrors "github.com/meshery/meshkit/errors"
)

func initTestCRDRepo(t *testing.T, owner, repo, defaultBranch string, files map[string]string, tags []string) string {
	t.Helper()
	baseDir := t.TempDir()
	repoDir := filepath.Join(baseDir, owner, repo)
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	r, err := git.PlainInitWithOptions(repoDir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{
			DefaultBranch: plumbing.NewBranchReferenceName(defaultBranch),
		},
	})
	if err != nil {
		t.Fatalf("PlainInitWithOptions: %v", err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatalf("Worktree: %v", err)
	}
	for relPath, content := range files {
		full := filepath.Join(repoDir, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	if _, err := w.Add("."); err != nil {
		t.Fatalf("git add: %v", err)
	}
	commitHash, err := w.Commit("initial commit", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("git commit: %v", err)
	}
	for _, tag := range tags {
		if _, err := r.CreateTag(tag, commitHash, nil); err != nil {
			t.Fatalf("CreateTag(%q): %v", tag, err)
		}
	}
	baseSlash := filepath.ToSlash(baseDir)
	if !strings.HasPrefix(baseSlash, "/") {
		baseSlash = "/" + baseSlash
	}
	return "file://" + baseSlash
}

func TestAutoDiscoverReproduction(t *testing.T) {
	t.Run("https github repo root uses GitRepo downloader", func(t *testing.T) {
		u, err := url.Parse("https://github.com/crossplane/crossplane")
		if err != nil {
			t.Fatalf("url.Parse: %v", err)
		}
		d := NewDownloaderForScheme(u.Scheme, u, GitHubPackageManager{PackageName: "crossplane"})
		if _, ok := d.(GitRepo); !ok {
			t.Fatalf("NewDownloaderForScheme(%q) returned %T, want github.GitRepo", u.String(), d)
		}
	})

	t.Run("git github repo root extracts owner and repo", func(t *testing.T) {
		u, err := url.Parse("git://github.com/crossplane/crossplane")
		if err != nil {
			t.Fatalf("url.Parse: %v", err)
		}
		owner, repo, branch, root, err := GitRepo{URL: u}.ExtractRepoDetailsFromSourceURL()
		if err != nil {
			t.Fatalf("ExtractRepoDetailsFromSourceURL(%q) unexpected error: %v", u.String(), err)
		}
		if owner != "crossplane" || repo != "crossplane" || branch != "" || root != "" {
			t.Fatalf("got (%q, %q, %q, %q), want (crossplane, crossplane, \"\", \"\")", owner, repo, branch, root)
		}
	})
}

func TestAutoDiscoverSchemeSelection(t *testing.T) {
	tests := []struct {
		name        string
		rawURL      string
		wantGitRepo bool
		wantURL     bool
	}{
		{
			name:        "https github repo root",
			rawURL:      "https://github.com/crossplane/crossplane",
			wantGitRepo: true,
		},
		{
			name:        "https github repo root with trailing slash",
			rawURL:      "https://github.com/crossplane/crossplane/",
			wantGitRepo: true,
		},
		{
			name:        "https github repo root with .git suffix",
			rawURL:      "https://github.com/crossplane/crossplane.git",
			wantGitRepo: true,
		},
		{
			name:        "https github tree URL",
			rawURL:      "https://github.com/crossplane/crossplane/tree/main/cluster/crds",
			wantGitRepo: true,
		},
		{
			name:        "https github blob URL",
			rawURL:      "https://github.com/crossplane/crossplane/blob/main/cluster/crds/crd.yaml",
			wantGitRepo: true,
		},
		{
			name:        "https github release tag URL",
			rawURL:      "https://github.com/crossplane/crossplane/releases/tag/v1.15.0",
			wantGitRepo: true,
		},
		{
			name:        "git scheme repo root",
			rawURL:      "git://github.com/crossplane/crossplane",
			wantGitRepo: true,
		},
		{
			name:    "https github release asset download stays URL",
			rawURL:  "https://github.com/owner/repo/releases/download/v1.0.0/chart.tgz",
			wantURL: true,
		},
		{
			name:    "https github archive download stays URL",
			rawURL:  "https://github.com/owner/repo/archive/refs/tags/v1.0.0.tar.gz",
			wantURL: true,
		},
		{
			name:    "https direct raw yaml file stays URL",
			rawURL:  "https://raw.githubusercontent.com/owner/repo/main/crd.yaml",
			wantURL: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.rawURL)
			if err != nil {
				t.Fatalf("url.Parse: %v", err)
			}
			d := NewDownloaderForScheme(u.Scheme, u, GitHubPackageManager{PackageName: "test"})
			_, isGitRepo := d.(GitRepo)
			_, isURL := d.(URL)
			if isGitRepo != tt.wantGitRepo || isURL != tt.wantURL {
				t.Fatalf("NewDownloaderForScheme(%q) = %T, wantGitRepo=%v wantURL=%v",
					tt.rawURL, d, tt.wantGitRepo, tt.wantURL)
			}
		})
	}
}

func TestAutoDiscoverCRDsFromRepositoryRoot(t *testing.T) {
	secondCRD := strings.ReplaceAll(widgetCRD, "widgets.example.com", "gadgets.example.com")
	secondCRD = strings.ReplaceAll(secondCRD, "Widget", "Gadget")
	secondCRD = strings.ReplaceAll(secondCRD, "widgets", "gadgets")
	secondCRD = strings.ReplaceAll(secondCRD, "widget", "gadget")

	repoFiles := map[string]string{
		"README.md":                           "# Test Repo\n",
		".github/workflows/ci.yml":            "name: CI\non: [push]\njobs:\n  test:\n    runs-on: ubuntu-latest\n",
		"deploy/deployment.yaml":              widgetDeployment,
		"deploy/service.yaml":                 widgetService,
		"cluster/crds/widget.yaml":            widgetCRD,
		"config/crd/bases/nested/gadget.yaml": secondCRD,
	}

	repoNoTags := initTestCRDRepo(t, "example", "widgets", "main", repoFiles, nil)
	repoMasterNoTags := initTestCRDRepo(t, "example", "widgets", "master", repoFiles, nil)
	repoWithTags := initTestCRDRepo(t, "example", "widgets", "main", repoFiles, []string{"v1.2.3"})
	emptyCRDRepo := initTestCRDRepo(t, "example", "empty", "main", map[string]string{
		"README.md":              "# Empty\n",
		"deploy/deployment.yaml": widgetDeployment,
		"deploy/service.yaml":    widgetService,
	}, nil)

	noTagsFn := func(owner, repo string) ([]string, error) {
		return nil, errors.New("no release found in this repository")
	}
	withTagsFn := func(owner, repo string) ([]string, error) {
		return []string{"v1.2.3"}, nil
	}

	tests := []struct {
		name           string
		rawURL         string
		baseURL        string
		recursive      bool
		releaseTagsFn  func(string, string) ([]string, error)
		wantComponents int
		wantVersion    string
		wantErr        bool
		wantErrCode    string
	}{
		{
			name:           "https root URL without release tags falls back to main default branch",
			rawURL:         "https://github.com/example/widgets",
			baseURL:        repoNoTags,
			releaseTagsFn:  noTagsFn,
			wantComponents: 2,
		},
		{
			name:           "https root URL without release tags falls back to master default branch",
			rawURL:         "https://github.com/example/widgets",
			baseURL:        repoMasterNoTags,
			releaseTagsFn:  noTagsFn,
			wantComponents: 2,
		},
		{
			name:           "https root URL with trailing slash",
			rawURL:         "https://github.com/example/widgets/",
			baseURL:        repoNoTags,
			releaseTagsFn:  noTagsFn,
			wantComponents: 2,
		},
		{
			name:           "git root URL with release tags uses latest tag",
			rawURL:         "git://github.com/example/widgets",
			baseURL:        repoWithTags,
			releaseTagsFn:  withTagsFn,
			wantComponents: 2,
			wantVersion:    "v1.2.3",
		},
		{
			name:           "https tree branch URL",
			rawURL:         "https://github.com/example/widgets/tree/main",
			baseURL:        repoNoTags,
			releaseTagsFn:  noTagsFn,
			wantComponents: 2,
		},
		{
			name:           "https release tag URL",
			rawURL:         "https://github.com/example/widgets/releases/tag/v1.2.3",
			baseURL:        repoWithTags,
			releaseTagsFn:  noTagsFn,
			wantComponents: 2,
			wantVersion:    "v1.2.3",
		},
		{
			name:           "explicit directory path still works",
			rawURL:         "git://github.com/example/widgets/main/cluster/crds",
			baseURL:        repoNoTags,
			recursive:      true,
			releaseTagsFn:  noTagsFn,
			wantComponents: 1,
		},
		{
			name:           "explicit file path still works",
			rawURL:         "git://github.com/example/widgets/main/cluster/crds/widget.yaml",
			baseURL:        repoNoTags,
			releaseTagsFn:  noTagsFn,
			wantComponents: 1,
		},
		{
			name:          "repo containing no CRDs returns ErrNoComponentsInArchive",
			rawURL:        "https://github.com/example/empty",
			baseURL:       emptyCRDRepo,
			releaseTagsFn: noTagsFn,
			wantErr:       true,
			wantErrCode:   ErrNoComponentsInArchiveCode,
		},
		{
			name:          "invalid URL missing repo",
			rawURL:        "https://github.com/example",
			baseURL:       repoNoTags,
			releaseTagsFn: noTagsFn,
			wantErr:       true,
			wantErrCode:   ErrInvalidGitHubSourceURLCode,
		},
		{
			name:          "invalid URL empty path",
			rawURL:        "https://github.com/",
			baseURL:       repoNoTags,
			releaseTagsFn: noTagsFn,
			wantErr:       true,
			wantErrCode:   ErrInvalidGitHubSourceURLCode,
		},
		{
			name:          "invalid tree URL missing branch",
			rawURL:        "https://github.com/example/widgets/tree",
			baseURL:       repoNoTags,
			releaseTagsFn: noTagsFn,
			wantErr:       true,
			wantErrCode:   ErrInvalidGitHubSourceURLCode,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.rawURL)
			if err != nil {
				t.Fatalf("url.Parse: %v", err)
			}
			gr := GitRepo{
				URL:                  u,
				PackageName:          "widgets",
				Recursive:            tt.recursive,
				Extensions:           defaultRepoExtensions,
				baseURL:              tt.baseURL,
				getLatestReleaseTags: tt.releaseTagsFn,
			}
			pkg, err := gr.GetContent()
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetContent() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if tt.wantErrCode != "" && meshkiterrors.GetCode(err) != tt.wantErrCode {
					t.Errorf("error code = %q, want %q", meshkiterrors.GetCode(err), tt.wantErrCode)
				}
				return
			}
			if tt.wantVersion != "" && pkg.GetVersion() != tt.wantVersion {
				t.Errorf("GetVersion() = %q, want %q", pkg.GetVersion(), tt.wantVersion)
			}
			comps, err := pkg.GenerateComponents("")
			if err != nil {
				t.Fatalf("GenerateComponents() error = %v", err)
			}
			if len(comps) != tt.wantComponents {
				t.Errorf("GenerateComponents() count = %d, want %d", len(comps), tt.wantComponents)
			}
		})
	}
}

func TestAutoDiscoverDirectHTTPFileUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(widgetCRD))
	}))
	defer srv.Close()

	pkg, err := (GitHubPackageManager{
		PackageName: "widgets",
		SourceURL:   srv.URL + "/widget.yaml",
		Recursive:   true,
	}).GetPackage()
	if err != nil {
		t.Fatalf("GetPackage() error = %v", err)
	}
	comps, err := pkg.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents() error = %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("got %d components, want 1", len(comps))
	}
}

func TestAutoDiscoverLiveGitHubRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live GitHub integration test in short mode")
	}

	pkg, err := (GitHubPackageManager{
		PackageName: "crossplane",
		SourceURL:   "https://github.com/crossplane/crossplane",
		Recursive:   true,
	}).GetPackage()
	if err != nil {
		t.Fatalf("GetPackage() error = %v", err)
	}
	comps, err := pkg.GenerateComponents("")
	if err != nil {
		t.Fatalf("GenerateComponents() error = %v", err)
	}
	if len(comps) == 0 {
		t.Fatal("expected discovered CRD components from https://github.com/crossplane/crossplane, got 0")
	}
	t.Logf("Discovered %d components (version %q) from https://github.com/crossplane/crossplane", len(comps), pkg.GetVersion())
}
