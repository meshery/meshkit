package github

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/meshery/meshkit/generators/models"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/helm"
	"github.com/meshery/meshkit/utils/walker"
)

type GitRepo struct {
	// <git://github.com/owner/repo/branch/versiontag/root(path to the directory/file)>
	URL         *url.URL
	PackageName string
	Recursive   bool
	MaxDepth    int
	Extensions  []string
}

// Assumpations: 1. Always a K8s manifest
// 2. Unzipped/unarchived File type

func (gr GitRepo) GetContent() (models.Package, error) {
	gitWalker := walker.NewGit()

	owner, repo, branch, root, err := gr.extractRepoDetailsFromSourceURL()
	if err != nil {
		return nil, err
	}

	versions, err := utils.GetLatestReleaseTagsSorted(owner, repo)
	if err != nil {
		return nil, ErrInvalidGitHubSourceURL(err)
	}
	version := versions[len(versions)-1]
	// Archives found in the repository are unpacked into a directory of this
	// package's own, never straight into the shared system temp directory,
	// and it is removed once the walk is done. The manifest is kept in memory,
	// so nothing outlives this call.
	workDir, err := os.MkdirTemp("", "meshkit-github-git-")
	if err != nil {
		return nil, utils.ErrCreateDir(err, os.TempDir())
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	var manifest bytes.Buffer
	gw := gitWalker.
		Owner(owner).
		Repo(repo).
		Branch(branch).
		MaxDepth(gr.MaxDepth).
		AllowedExtensions(gr.Extensions).
		RegisterFileInterceptor(fileInterceptor(&manifest, workDir)).
		RegisterDirInterceptor(dirInterceptor(&manifest, gr.Recursive))

	effectiveRoot := root
	if gr.Recursive {
		if !strings.HasSuffix(effectiveRoot, "/**") {
			effectiveRoot += "/**"
		}
	} else {
		if strings.HasSuffix(effectiveRoot, "/**") {
			effectiveRoot = strings.TrimSuffix(effectiveRoot, "/**")
		}
	}
	gw = gw.Root(effectiveRoot)

	if version != "" {
		gw = gw.ReferenceName(fmt.Sprintf("refs/tags/%s", version))
	}
	err = gw.Walk()

	if err != nil {
		return nil, walker.ErrCloningRepo(err)
	}

	return GitHubPackage{
		Name:       gr.PackageName,
		manifest:   manifest.Bytes(),
		branch:     branch,
		repository: repo,
		SourceURL:  gr.URL.String(),
		version:    version,
	}, nil
}

func (gr GitRepo) extractRepoDetailsFromSourceURL() (owner, repo, branch, root string, err error) {
	parts := strings.SplitN(strings.TrimPrefix(gr.URL.Path, "/"), "/", 4)
	size := len(parts)
	if size > 3 {
		owner = parts[0]
		repo = parts[1]
		branch = parts[2]
		root = parts[3]

	} else {
		err = ErrInvalidGitHubSourceURL(fmt.Errorf("Source URL %s is invalid, specify owner, repo, branch and filepath in the url according to the specified source url format", gr.URL.String()))
	}
	return
}

func (gr GitRepo) ExtractRepoDetailsFromSourceURL() (owner, repo, branch, root string, err error) {
	return gr.extractRepoDetailsFromSourceURL()
}

func fileInterceptor(w io.Writer, workDir string) walker.FileInterceptor {
	return func(file walker.File) error {
		unpackDir, err := os.MkdirTemp(workDir, "file-")
		if err != nil {
			return utils.ErrCreateDir(err, workDir)
		}
		return ProcessContent(w, unpackDir, file.Path)
	}
}

// dirInterceptor converts every directory it is handed into Kubernetes manifests.
//
// A Helm chart must be processed once, as a directory. When the walk is
// recursive, the walker would otherwise descend into the chart a second time and
// hand Chart.yaml, values.yaml and every file under templates/ to the file
// interceptor: each of them re-loads the same chart and duplicates its output,
// and Go template syntax is not valid YAML, so it aborts the walk. Reporting the
// processed chart directory with filepath.SkipDir stops that descent. The flag is
// false for a non-recursive walk, where the walker never visits the chart's
// contents anyway and filepath.SkipDir would be a misuse of the error channel.
func dirInterceptor(w io.Writer, skipProcessedCharts bool) walker.DirInterceptor {
	return func(d walker.Directory) error {
		err := helm.ConvertToK8sManifest(d.Path, "", w)
		if err != nil {
			return err
		}
		if skipProcessedCharts && helm.IsHelmChart(d.Path) {
			return filepath.SkipDir
		}
		return nil
	}
}
