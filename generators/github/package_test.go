package github

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// commentedCRD is a CRD with comments where published CRDs have them: above
// the document, on a line of their own and after a value.
const commentedCRD = `# Copyright The Widget Authors
#
# Licensed under the Apache License, Version 2.0

apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    kind: Widget
    plural: widgets
    singular: widget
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
              # Widgets accept any field.
              x-kubernetes-preserve-unknown-fields: true # until v2
`

const widgetDeployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: widgets
spec:
  selector:
    matchLabels:
      app: widgets
  template:
    metadata:
      labels:
        app: widgets
    spec:
      containers:
        - name: widgets
          image: example.com/widgets:1.0.0
`

const widgetService = `apiVersion: v1
kind: Service
metadata:
  name: widgets
spec:
  selector:
    app: widgets
  ports:
    - port: 80
`

// The sources are served locally: this test runs in CI, where a GitHub outage
// must not fail it.
func TestGenerateCompFromGitHub(t *testing.T) {
	sources := map[string][]byte{
		"/widget.yaml":           []byte(widgetCRD),
		"/commented-widget.yaml": []byte(commentedCRD),
		"/manifests.tar.gz": tarGz(t, []tarFile{
			{"deployment.yaml", widgetDeployment},
			{"service.yaml", widgetService},
		}),
	}
	// http and https sources share the URL downloader in NewDownloaderForScheme, so these cases take the same path as https ones.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := sources[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	var tests = []struct {
		name             string
		ghPackageManager GitHubPackageManager
		want             int
	}{
		// { // Source pointing to a directory
		// 	ghPackageManager: GitHubPackageManager{
		// 		PackageName: "k8s-config-connector",
		// 		SourceURL:   "git://github.com/GoogleCloudPlatform/k8s-config-connector/master/crds/",
		// 	},
		// 	want: 337,
		// },
		// { // Source pointing to a file in a repo
		// ghPackageManager: GitHubPackageManager{
		// 		PackageName: "k8s-config-connector",
		// 		SourceURL:   "git://github.com/GoogleCloudPlatform/k8s-config-connector/master/crds/accesscontextmanager_v1alpha1_accesscontextmanageraccesslevelcondition.yaml",
		// 	},
		// 	want: 1,
		// },

		// { // Source pointing to a directly downloadable file (not a repo per se)
		// 	ghPackageManager: GitHubPackageManager{
		// 		PackageName: "k8s-config-connector",
		// 		SourceURL:   "git://github.com/GoogleCloudPlatform/k8s-config-connector/master/crds/accesscontextmanager_v1alpha1_accesscontextmanageraccesslevelcondition.yaml",
		// 	},
		// 	want: 1,
		// },

		{ // Source pointing to a directly downloadable file (not a repo per se)
			name: "single CRD file",
			ghPackageManager: GitHubPackageManager{
				PackageName: "widgets",
				SourceURL:   srv.URL + "/widget.yaml",
			},
			want: 1,
		},

		// { // Source pointing to a directory containing helm chart
		// 	ghPackageManager: GitHubPackageManager{
		// 		PackageName: "acm-controller",
		// 		SourceURL:   "https://meshery.github.io/meshery.io/charts/meshery-v0.7.12.tgz/v0.7.12",
		// 	},
		// 	want: 2,
		// },
		{ // Source pointing to an archive containing manifests but no CRDs
			name: "archive without CRDs",
			ghPackageManager: GitHubPackageManager{
				PackageName: "widgets",
				SourceURL:   srv.URL + "/manifests.tar.gz",
			},
			want: 0,
		},
		// { // Source pointing to a dir containing CRDs
		// 	ghPackageManager: GitHubPackageManager{
		// 		PackageName: "acm-controller",
		// 		SourceURL:   "git://github.com/meshery/meshery/master/install/kubernetes/helm/meshery-operator",
		// 	},
		// 	want: 2,
		// },
		{ // Source pointing to a directly downloadable file (not a repo per se), this package contains a single CRD with comments
			name: "single CRD file with comments",
			ghPackageManager: GitHubPackageManager{
				PackageName: "widgets",
				SourceURL:   srv.URL + "/commented-widget.yaml",
			},
			want: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			testGenerateComponents(t, test.ghPackageManager, test.want)
		})
	}
}

// TestGenerateCompFromGitHub_GitSource reads the repository's releases page on
// github.com and clones the repository to generate components from an archive in
// it, which has a chart with two CRDs at its root.
func TestGenerateCompFromGitHub_GitSource(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testGenerateComponents(t, GitHubPackageManager{
		PackageName: "acm-controller",
		SourceURL:   "git://github.com/MUzairS15/WASM-filters/main/chart.tar.gz",
	}, 2)
}

func testGenerateComponents(t *testing.T, ghPackageManager GitHubPackageManager, want int) {
	t.Helper()

	pkg, err := ghPackageManager.GetPackage()
	if err != nil {
		t.Fatalf("error while getting package: %v", err)
	}
	// Without this, a source that yields nothing passes when want is 0.
	if ghPackage, ok := pkg.(GitHubPackage); !ok || len(ghPackage.manifest) == 0 {
		t.Fatal("package holds no manifests")
	}
	comps, err := pkg.GenerateComponents("")
	if err != nil {
		t.Fatalf("error while generating components: %v", err)
	}
	// Write each component to a temporary directory: the test checks that
	// generation and serialization succeed, and must never rewrite files
	// in the source tree.
	outDir := t.TempDir()
	for _, comp := range comps {
		if comp.Model == nil {
			t.Errorf("component %s has nil Model", comp.Component.Kind)
			continue
		}
		dirName := filepath.Join(outDir, comp.Model.Name)
		if err := os.MkdirAll(dirName, fs.ModePerm); err != nil {
			t.Fatalf("error creating dir at %s: %v", dirName, err)
		}
		byt, err := json.MarshalIndent(comp, "", "")
		if err != nil {
			t.Errorf("error marshaling %s: %v", comp.Component.Kind, err)
			continue
		}
		if err := os.WriteFile(filepath.Join(dirName, comp.Component.Kind+".json"), byt, 0o600); err != nil {
			t.Errorf("error writing file for %s: %v", comp.Component.Kind, err)
		}
	}
	if len(comps) != want {
		t.Errorf("generated %d components, want %d", len(comps), want)
	}
}

func TestExtractRepoDetailsFromSourceURL(t *testing.T) {
	type details struct{ owner, repo, branch, root string }
	tests := []struct {
		name      string
		sourceURL string
		want      details
		wantErr   bool
	}{
		{
			name:      "file at the root",
			sourceURL: "git://github.com/owner/repo/main/chart.tar.gz",
			want:      details{"owner", "repo", "main", "chart.tar.gz"},
		},
		{
			name:      "nested path is kept whole",
			sourceURL: "git://github.com/owner/repo/main/config/crd/widget.yaml",
			want:      details{"owner", "repo", "main", "config/crd/widget.yaml"},
		},
		{
			name:      "tree branch",
			sourceURL: "git://github.com/owner/repo/tree/config/crds",
			want:      details{"owner", "repo", "tree", "config/crds"},
		},
		{
			name:      "blob branch",
			sourceURL: "git://github.com/owner/repo/blob/config/widget.yaml",
			want:      details{"owner", "repo", "blob", "config/widget.yaml"},
		},
		{
			name:      "releases branch",
			sourceURL: "git://github.com/owner/repo/releases/tag/config",
			want:      details{"owner", "repo", "releases", "tag/config"},
		},
		{
			name:      "branch without path",
			sourceURL: "git://github.com/owner/repo/main",
			want:      details{"owner", "repo", "main", ""},
		},
		{
			name:      "repository root URL",
			sourceURL: "git://github.com/owner/repo",
			want:      details{"owner", "repo", "", ""},
		},
		{
			name:      "non-GitHub root",
			sourceURL: "git://gitlab.com/owner/repo",
			wantErr:   true,
		},
		{
			name:      "non-GitHub branch",
			sourceURL: "git://gitlab.com/owner/repo.git/main/",
			wantErr:   true,
		},
		{
			name:      "explicit path retains existing host handling",
			sourceURL: "git://gitlab.com/owner/repo/main/crds",
			want:      details{"owner", "repo", "main", "crds"},
		},
		{
			name:      "repository missing",
			sourceURL: "git://github.com/owner",
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceURL, err := url.Parse(tt.sourceURL)
			if err != nil {
				t.Fatalf("parse %q: %v", tt.sourceURL, err)
			}
			var got details
			got.owner, got.repo, got.branch, got.root, err = GitRepo{URL: sourceURL}.ExtractRepoDetailsFromSourceURL()
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
