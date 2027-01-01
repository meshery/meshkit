package github

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/walker"
	yamlv3 "go.yaml.in/yaml/v3"
	"sigs.k8s.io/yaml"
)

func initTestCRDRepo(t *testing.T, owner, repo, defaultBranch string, files map[string]string, tags []string, links ...[2]string) string {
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
	for _, link := range links {
		if err := os.Symlink(link[1], filepath.Join(repoDir, link[0])); err != nil {
			t.Fatal(err)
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
			name:    "https github tree URL",
			rawURL:  "https://github.com/crossplane/crossplane/tree/main/cluster/crds",
			wantURL: true,
		},
		{
			name:    "https github blob URL",
			rawURL:  "https://github.com/crossplane/crossplane/blob/main/cluster/crds/crd.yaml",
			wantURL: true,
		},
		{
			name:    "https github release tag URL",
			rawURL:  "https://github.com/crossplane/crossplane/releases/tag/v1.15.0",
			wantURL: true,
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

func TestAutoDiscoverRejectsRepositoryUserinfo(t *testing.T) {
	for _, raw := range []string{
		"https://privateuser:secret@github.com/example/widgets",
		"http://privateuser@github.com/example/widgets",
		"git://privateuser:secret@github.com/example/widgets/main/crds",
		"git://privateuser:secret@github.com/example",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		gr := NewDownloaderForScheme(u.Scheme, u, GitHubPackageManager{}).(GitRepo)
		gr.getLatestReleaseTags = func(string, string) ([]string, error) {
			t.Fatal("repository credentials must be rejected before release lookup")
			return nil, nil
		}
		pkg, err := gr.GetContent()
		if pkg != nil || meshkiterrors.GetCode(err) != ErrInvalidGitHubSourceURLCode ||
			strings.Contains(err.Error(), "privateuser") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("expected a credential-free invalid source error, got %v", err)
		}
	}
	_, err := (GitHubPackageManager{SourceURL: "https://privateuser:secret@github.com/example/%zz"}).GetPackage()
	if err == nil || strings.Contains(err.Error(), "privateuser") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected a credential-free parse error, got %v", err)
	}
}

func TestAutoDiscoverCRDsFromRepositoryRoot(t *testing.T) {
	repoFiles := map[string]string{
		"README.md":                           widgetCRD,
		".github/workflows/ci.yml":            "name: CI\non: [push]\njobs:\n  test:\n    runs-on: ubuntu-latest\n",
		"deploy/deployment.yaml":              widgetDeployment,
		"deploy/service.yaml":                 widgetService,
		"cluster/crds/widget.yaml":            widgetCRD,
		"config/crd/bases/nested/gadget.yaml": strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD),
	}

	base := initTestCRDRepo(t, "example", "widgets", "main", repoFiles, []string{"v1.2.3"})
	repoDir := filepath.Join(strings.TrimPrefix(base, "file://"), "example", "widgets")
	r, err := git.PlainOpen(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	commitKind := func(kind string) plumbing.Hash {
		t.Helper()
		content := strings.NewReplacer("widget", strings.ToLower(kind), "Widget", kind).Replace(widgetCRD)
		if err := os.WriteFile(filepath.Join(repoDir, "cluster/crds/widget.yaml"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		hash, err := w.Commit(kind, &git.CommitOptions{
			All:    true,
			Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()},
		})
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	preview := commitKind("Preview")
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("preview"), preview)); err != nil {
		t.Fatal(err)
	}
	commitKind("Current")
	repoMasterNoTags := initTestCRDRepo(t, "example", "widgets", "master", repoFiles, nil)
	emptyCRDRepo := initTestCRDRepo(t, "example", "empty", "main", map[string]string{
		"README.md":              "# Empty\n",
		"deploy/deployment.yaml": widgetDeployment,
		"deploy/service.yaml":    widgetService,
	}, nil)

	noTagsFn := func(owner, repo string) ([]string, error) {
		return nil, utils.ErrNoReleases
	}
	withTagsFn := func(owner, repo string) ([]string, error) {
		return []string{"v1.2.3"}, nil
	}

	tests := []struct {
		name          string
		rawURL        string
		baseURL       string
		recursive     bool
		releaseTagsFn func(string, string) ([]string, error)
		wantKinds     []string
		wantVersion   string
		wantErr       bool
		wantErrCode   string
	}{
		{
			name:          "https root URL without release tags falls back to main default branch",
			rawURL:        "https://github.com/example/widgets",
			baseURL:       base,
			releaseTagsFn: noTagsFn,
			wantKinds:     []string{"Current", "Gadget"},
		},
		{
			name:          "https root URL without release tags falls back to master default branch",
			rawURL:        "https://github.com/example/widgets",
			baseURL:       repoMasterNoTags,
			releaseTagsFn: noTagsFn,
			wantKinds:     []string{"Gadget", "Widget"},
		},
		{
			name:          "https root URL with trailing slash",
			rawURL:        "https://github.com/example/widgets/",
			baseURL:       base,
			releaseTagsFn: noTagsFn,
			wantKinds:     []string{"Current", "Gadget"},
		},
		{
			name:          "git root URL with release tags uses latest tag",
			rawURL:        "git://github.com/example/widgets",
			baseURL:       base,
			releaseTagsFn: withTagsFn,
			wantKinds:     []string{"Gadget", "Widget"},
			wantVersion:   "v1.2.3",
		},
		{
			name:          "release tag takes precedence over the named branch",
			rawURL:        "git://github.com/example/widgets/preview",
			baseURL:       base,
			releaseTagsFn: withTagsFn,
			wantKinds:     []string{"Gadget", "Widget"},
			wantVersion:   "v1.2.3",
		},
		{
			name:          "git branch without a path",
			rawURL:        "git://github.com/example/widgets/preview",
			baseURL:       base,
			releaseTagsFn: noTagsFn,
			wantKinds:     []string{"Gadget", "Preview"},
		},
		{
			name:          "explicit directory path still works",
			rawURL:        "git://github.com/example/widgets/preview/cluster/crds",
			baseURL:       base,
			recursive:     true,
			releaseTagsFn: noTagsFn,
			wantKinds:     []string{"Preview"},
		},
		{
			name:          "explicit file path still works",
			rawURL:        "git://github.com/example/widgets/preview/cluster/crds/widget.yaml",
			baseURL:       base,
			releaseTagsFn: noTagsFn,
			wantKinds:     []string{"Preview"},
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
			baseURL:       base,
			releaseTagsFn: noTagsFn,
			wantErr:       true,
			wantErrCode:   ErrInvalidGitHubSourceURLCode,
		},
		{
			name:          "invalid URL empty path",
			rawURL:        "https://github.com/",
			baseURL:       base,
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
			if tt.wantVersion != "" {
				if pkg.GetVersion() != tt.wantVersion {
					t.Errorf("GetVersion() = %q, want %q", pkg.GetVersion(), tt.wantVersion)
				}
			} else if !strings.HasPrefix(pkg.GetVersion(), "v0.0.0-") || pkg.GetVersion() == "v0.0.0-dev" {
				t.Errorf("GetVersion() = %q, want commit-derived v0.0.0-<sha> version", pkg.GetVersion())
			}
			comps, err := pkg.GenerateComponents("")
			if err != nil {
				t.Fatalf("GenerateComponents() error = %v", err)
			}
			var kinds []string
			for _, comp := range comps {
				kinds = append(kinds, comp.Component.Kind)
				if comp.Model == nil || comp.Model.Version != pkg.GetVersion() {
					t.Errorf("expected component model version %q, got %v", pkg.GetVersion(), comp.Model)
				}
			}
			slices.Sort(kinds)
			if !slices.Equal(kinds, tt.wantKinds) {
				t.Errorf("GenerateComponents() kinds = %v, want %v", kinds, tt.wantKinds)
			}
		})
	}
}

func TestAutoDiscoverCleansEachArchive(t *testing.T) {
	workDir := t.TempDir()
	source := t.TempDir()
	intercept := crdFileInterceptor(io.Discard, workDir)
	for _, tc := range []struct {
		name    string
		data    []byte
		wantErr bool
	}{
		{"chart.tgz", chartArchive(t), false},
		{"widget.zip", zipArchive(t, []tarFile{{"widget.yaml", widgetCRD}}), false},
		{"empty.tgz", tarGz(t, []tarFile{{"service.yaml", widgetService}}), true},
		{"broken.zip", []byte("PK\x03\x04truncated"), true},
	} {
		path := filepath.Join(source, tc.name)
		if err := os.WriteFile(path, tc.data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := intercept(walkerFile(path)); (err != nil) != tc.wantErr {
			t.Errorf("%s: error = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
		if left := entries(t, workDir); len(left) != 0 {
			t.Fatalf("%s left extraction directories %v", tc.name, left)
		}
	}
}

func TestAutoDiscoverRejectsUnusableDocuments(t *testing.T) {
	const patch = "kind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\n"
	const emptySchemaCRD = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nspec:\n  group: example.com\n  names:\n    kind: Widget\n  versions:\n    - name: v1\n"
	const empty = `{"openapi":"3.0.0","info":{"title":"empty","version":"v1"},"paths":{},"components":{"schemas":{}}}`
	for name, content := range map[string]string{
		"blank-kind.yaml":            strings.Replace(widgetCRD, "kind: Widget", `kind: ""`, 1),
		"blank-version.yml":          strings.Replace(widgetCRD, "name: v1", `name: ""`, 1),
		"blank-group.yaml":           strings.Replace(widgetCRD, "group: example.com", `group: ""`, 1),
		"blank-openapi-kind.json":    strings.Replace(gearOpenAPI, `"kind": "Gear"`, `"kind": ""`, 1),
		"blank-openapi-version.json": strings.Replace(gearOpenAPI, `"kind": "Gear", "version": "v1"`, `"kind": "Gear", "version": ""`, 1),
		"patch.yaml":                 patch,
		"empty-schema.yaml":          emptySchemaCRD,
		"empty.json":                 empty,
		"patch.zip":                  string(zipArchive(t, []tarFile{{"crds/patch.yaml", patch}})),
		"empty.tgz":                  string(tarGz(t, []tarFile{{"openapi.json", empty}})),
	} {
		t.Run(name, func(t *testing.T) {
			gr := GitRepo{
				URL:                  &url.URL{Scheme: "https", Host: "github.com", Path: "/example/widgets"},
				baseURL:              initTestCRDRepo(t, "example", "widgets", "main", map[string]string{name: content}, nil),
				getLatestReleaseTags: func(string, string) ([]string, error) { return nil, utils.ErrNoReleases },
			}
			if pkg, err := gr.GetContent(); pkg != nil || err == nil || meshkiterrors.GetCode(err) != ErrNoComponentsInArchiveCode {
				t.Fatalf("expected no components, got package %v, error %v", pkg, err)
			}
		})
	}
}

func TestAutoDiscoverReleaseFailure(t *testing.T) {
	base := initTestCRDRepo(t, "example", "widgets", "main", map[string]string{"crds/widget.yaml": widgetCRD}, []string{"v1.2.3"})
	failure := errors.New("503 Service Unavailable")
	for _, path := range []string{"", "/main", "/main/crds", "/main/crds/widget.yaml"} {
		gr := GitRepo{
			URL:                  &url.URL{Scheme: "git", Host: "github.com", Path: "/example/widgets" + path},
			baseURL:              base,
			getLatestReleaseTags: func(string, string) ([]string, error) { return nil, failure },
		}
		if pkg, err := gr.GetContent(); pkg != nil || !errors.Is(err, failure) {
			t.Errorf("%s: expected release lookup failure, got %v", gr.URL, err)
		}
	}
}

func TestAutoDiscoverDocuments(t *testing.T) {
	const patch = `kind: CustomResourceDefinition
spec:
  group: example.com
  names:
    kind: Patch
  versions:
    - name: v1
`
	const nullVersion = patch + "      schema:\n        openAPIV3Schema: null\n"
	const nullValidation = patch + "  validation:\n    openAPIV3Schema: null\n"
	gadget := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	jsonCRD, err := yaml.YAMLToJSON([]byte(widgetCRD))
	if err != nil {
		t.Fatal(err)
	}
	const mixedSchemas = `openapi: 3.0.0
info: {title: mixed, version: v1}
paths: {}
components:
  schemas:
    Pod:
      type: object
      x-kubernetes-group-version-kind: [{group: "", kind: Pod, version: v1}]
    NoVersion:
      type: object
      x-kubernetes-group-version-kind: [{group: example.com, kind: Broken, version: ""}]
    NoKind:
      type: object
      x-kubernetes-group-version-kind: [{group: "", kind: "", version: v1}]
`
	chart := map[string]string{
		"chart/Chart.yaml":             widgetChart,
		"chart/crds/widget.json":       string(jsonCRD),
		"chart/openapi.yaml":           gearOpenAPI,
		"chart/templates/service.yaml": brokenTemplate,
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"mixed identities", map[string]string{
			"mixed.yaml":  bundle(strings.Replace(widgetCRD, "group: example.com", `group: ""`, 1), gadget),
			"schemas.zip": string(zipArchive(t, []tarFile{{"api/schemas.YmL", mixedSchemas}})),
		}, []string{"Gadget", "Pod"}},
		{"null version schema", map[string]string{"mixed.yaml": bundle(nullVersion, widgetCRD)}, []string{"Widget"}},
		{"null validation schema", map[string]string{
			"mixed.zip": string(zipArchive(t, []tarFile{{"mixed.yaml", bundle(nullValidation, widgetCRD)}})),
		}, []string{"Widget"}},
		{"mixed", map[string]string{"mixed.yaml": bundle(widgetDeployment, widgetCRD)}, []string{"Widget"}},
		{"multiple", map[string]string{"both.yml": bundle(widgetCRD, gadget)}, []string{"Gadget", "Widget"}},
		{"chart", chart, []string{"Gear", "Widget"}},
		{"archives", map[string]string{
			"mixed.zip": string(zipArchive(t, []tarFile{{"mixed.YAML", bundle(widgetDeployment, gadget)}})),
			"chart.tgz": string(tarGz(t, []tarFile{{"Chart.yaml", widgetChart}, {"crds/widget.JsOn", string(jsonCRD)}, {"openapi.yaml", gearOpenAPI}})),
		}, []string{"Gadget", "Gear", "Widget"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gr := GitRepo{
				URL:                  &url.URL{Scheme: "https", Host: "github.com", Path: "/example/widgets"},
				baseURL:              initTestCRDRepo(t, "example", "widgets", "main", tc.files, nil),
				getLatestReleaseTags: func(string, string) ([]string, error) { return nil, utils.ErrNoReleases },
			}
			assertRepoKinds(t, gr, tc.want)
		})
	}
}

func assertRepoKinds(t *testing.T, gr GitRepo, want []string) {
	t.Helper()
	pkg, err := gr.GetContent()
	if err != nil {
		t.Fatal(err)
	}
	comps, err := pkg.GenerateComponents("")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, comp := range comps {
		got = append(got, comp.Component.Kind)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAutoDiscoverSkipsExternalChartLink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte(widgetCRD), 0600); err != nil {
		t.Fatal(err)
	}
	base := initTestCRDRepo(t, "example", "widgets", "main", map[string]string{"chart/Chart.yaml": widgetChart}, nil, [2]string{"chart/external.yaml", outside})
	gr := GitRepo{
		URL:                  &url.URL{Scheme: "https", Host: "github.com", Path: "/example/widgets"},
		baseURL:              base,
		getLatestReleaseTags: func(string, string) ([]string, error) { return nil, utils.ErrNoReleases },
	}
	if pkg, err := gr.GetContent(); pkg != nil || err == nil || meshkiterrors.GetCode(err) != ErrNoComponentsInArchiveCode {
		t.Fatalf("expected no components for external link, got %v", err)
	}
}

func TestExplicitChartImports(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte(widgetCRD), 0600); err != nil {
		t.Fatal(err)
	}
	gadget := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	gear := strings.NewReplacer("widget", "gear", "Widget", "Gear").Replace(widgetCRD)
	base := initTestCRDRepo(t, "example", "widgets", "main", map[string]string{
		"charts/a/Chart.yaml":       widgetChart,
		"charts/a/values.yaml":      "enabled: true\n",
		"charts/a/crds/gadget.yaml": gadget,
		"charts/b/Chart.yaml":       widgetChart,
		"definitions/gear.yaml":     gear,
		"charts/widget.yaml":        widgetCRD,
		"plain/gadget.yaml":         gadget,
	}, nil, [2]string{"charts/a/crds/external.yaml", outside},
		[2]string{"charts/b/gear.yaml", "../../definitions/gear.yaml"},
		[2]string{"plain/Chart.yaml", outside}, [2]string{"plain/Chart.yml", outside})

	for _, tc := range []struct {
		path      string
		recursive bool
		want      []string
	}{
		{"charts/a", true, []string{"Gadget"}},
		{"charts/a/values.yaml", false, []string{"Gadget"}},
		{"charts", false, []string{"Gadget", "Gear", "Widget"}},
		{"plain", true, []string{"Gadget"}},
		{"plain/gadget.yaml", false, []string{"Gadget"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			gr := GitRepo{
				URL:                  &url.URL{Scheme: "git", Host: "github.com", Path: "/example/widgets/main/" + tc.path},
				Recursive:            tc.recursive,
				baseURL:              base,
				getLatestReleaseTags: func(string, string) ([]string, error) { return nil, utils.ErrNoReleases },
			}
			assertRepoKinds(t, gr, tc.want)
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

func TestAutoDiscoverBranchFallbackVersionTracksCommit(t *testing.T) {
	repoParent := t.TempDir()
	repoDir := filepath.Join(repoParent, "example", "widgets")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := git.PlainInitWithOptions(repoDir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	writeAndCommit := func(relPath, content, msg string) {
		full := filepath.Join(repoDir, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Add("."); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Commit(msg, &git.CommitOptions{
			Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()},
		}); err != nil {
			t.Fatal(err)
		}
	}

	writeAndCommit("crds/widget.yaml", widgetCRD, "commit 1")
	baseURL := "file://" + filepath.ToSlash(repoParent)
	gr := GitRepo{
		URL:                  &url.URL{Scheme: "https", Host: "github.com", Path: "/example/widgets"},
		baseURL:              baseURL,
		getLatestReleaseTags: func(string, string) ([]string, error) { return nil, utils.ErrNoReleases },
	}
	pkg1, err := gr.GetContent()
	if err != nil {
		t.Fatalf("first GetContent(): %v", err)
	}
	pkg1Repeat, err := gr.GetContent()
	if err != nil {
		t.Fatalf("repeat GetContent(): %v", err)
	}
	if pkg1Repeat.GetVersion() != pkg1.GetVersion() {
		t.Fatalf("repeated import of same commit changed version: %q vs %q", pkg1.GetVersion(), pkg1Repeat.GetVersion())
	}

	gadget := strings.NewReplacer("widget", "gadget", "Widget", "Gadget").Replace(widgetCRD)
	writeAndCommit("crds/gadget.yaml", gadget, "commit 2")
	pkg2, err := gr.GetContent()
	if err != nil {
		t.Fatalf("second GetContent(): %v", err)
	}
	if pkg1.GetVersion() == "" || pkg2.GetVersion() == "" {
		t.Fatalf("expected non-empty fallback versions, got %q and %q", pkg1.GetVersion(), pkg2.GetVersion())
	}
	if pkg1.GetVersion() == pkg2.GetVersion() {
		t.Fatalf("expected fallback version to change when branch advances, both were %q", pkg1.GetVersion())
	}
	for _, v := range []string{pkg1.GetVersion(), pkg2.GetVersion(), "v0.0.0-g012345678901"} {
		if norm := utils.NormalizeVersion(v); norm != v {
			t.Fatalf("NormalizeVersion(%q) = %q, want unchanged", v, norm)
		}
		if _, err := semver.NewVersion(v); err != nil {
			t.Fatalf("semver.NewVersion(%q) unexpected error: %v", v, err)
		}
	}
}

func TestFileInterceptorNormalizesYAMLSeparators(t *testing.T) {
	secondFile := filepath.Join(t.TempDir(), "second.yaml")
	if err := os.WriteFile(secondFile, []byte("apiVersion: v1\nkind: Service\nmetadata:\n  name: svc"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		initial string
	}{
		{"missing trailing newline", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm"},
		{"bare separator without trailing newline", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n---"},
		{"already terminated with separator", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n---\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			buf.WriteString(tc.initial)
			if err := fileInterceptor(&buf, t.TempDir())(walker.File{Path: secondFile}); err != nil {
				t.Fatalf("fileInterceptor: %v", err)
			}
			dec := yamlv3.NewDecoder(bytes.NewReader(buf.Bytes()))
			var kinds []string
			for {
				var doc map[string]any
				err := dec.Decode(&doc)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("invalid YAML stream (%v):\n%s", err, buf.String())
				}
				if k, _ := doc["kind"].(string); k != "" {
					kinds = append(kinds, k)
				}
			}
			if !slices.Equal(kinds, []string{"ConfigMap", "Service"}) {
				t.Fatalf("decoded kinds = %v, want [ConfigMap Service]\nstream:\n%s", kinds, buf.String())
			}
		})
	}
}
