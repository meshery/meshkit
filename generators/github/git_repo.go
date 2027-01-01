package github

import (
	"bytes"
	"errors"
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

func DefaultManifestExtensions() []string {
	return []string{".yaml", ".yml", ".json", ".tgz", ".tar.gz", ".zip"}
}

type GitRepo struct {
	// <git://github.com/owner/repo[/branch[/root]]> or <https://github.com/owner/repo>
	URL         *url.URL
	PackageName string
	Recursive   bool
	MaxDepth    int
	Extensions  []string

	// Optional overrides used in tests to avoid live GitHub network calls.
	baseURL              string
	getLatestReleaseTags func(owner, repo string) ([]string, error)
}

// GetContent imports a repository source using the discovery and explicit
// path rules described in docs/git-walkers.md.
func (gr GitRepo) GetContent() (models.Package, error) {
	gitWalker := walker.NewGit()

	owner, repo, branch, root, err := gr.ExtractRepoDetailsFromSourceURL()
	if err != nil {
		return nil, err
	}

	tag, err := gr.resolveReleaseTag(owner, repo)
	if err != nil {
		return nil, err
	}

	// Archives found in the repository are unpacked into a directory of this
	// package's own, never straight into the shared system temp directory,
	// and it is removed once the walk is done. The manifest is kept in memory,
	// so nothing outlives this call.
	workDir, err := os.MkdirTemp("", "meshkit-github-git-")
	if err != nil {
		return nil, utils.ErrCreateDir(err, os.TempDir())
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	autoDiscover := root == ""
	recursive := gr.Recursive || autoDiscover
	extensions := gr.Extensions
	if autoDiscover && extensions == nil {
		extensions = DefaultManifestExtensions()
	}

	gw := gitWalker.
		Owner(owner).
		Repo(repo).
		MaxDepth(gr.MaxDepth).
		AllowedExtensions(extensions)

	var manifest bytes.Buffer
	if autoDiscover {
		gw.RegisterFileInterceptor(crdFileInterceptor(&manifest, workDir))
	} else {
		gw.RegisterFileInterceptor(fileInterceptor(&manifest, workDir)).
			RegisterDirInterceptor(dirInterceptor(&manifest, recursive))
	}

	if gr.baseURL != "" {
		gw = gw.BaseURL(gr.baseURL)
	}
	if branch != "" {
		gw = gw.Branch(branch)
	}

	effectiveRoot := root
	if recursive {
		if !strings.HasSuffix(effectiveRoot, "/**") {
			effectiveRoot += "/**"
		}
	} else {
		effectiveRoot = strings.TrimSuffix(effectiveRoot, "/**")
	}
	gw = gw.Root(effectiveRoot)

	version := "v0.0.0-dev"
	if tag != "" {
		gw = gw.ReferenceName(fmt.Sprintf("refs/tags/%s", tag))
		version = tag
	}
	err = gw.Walk()

	if err != nil {
		return nil, walker.ErrCloningRepo(err)
	}
	if tag == "" {
		if sha := gitWalker.ResolvedCommitSHA(); sha != "" {
			if len(sha) > 12 {
				sha = sha[:12]
			}
			version = "v0.0.0-g" + sha
		}
	}
	if autoDiscover && manifest.Len() == 0 {
		return nil, ErrNoComponentsInArchive()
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

func (gr GitRepo) ExtractRepoDetailsFromSourceURL() (owner, repo, branch, root string, err error) {
	if gr.URL == nil {
		return "", "", "", "", ErrInvalidGitHubSourceURL(fmt.Errorf("source URL is nil"))
	}
	if gr.URL.User != nil {
		return "", "", "", "", ErrInvalidGitHubSourceURL(errors.New("repository URL must not contain userinfo"))
	}
	parts := strings.SplitN(strings.TrimPrefix(gr.URL.Path, "/"), "/", 4)
	if len(parts) < 2 || parts[0] == "" || strings.TrimSuffix(parts[1], ".git") == "" {
		return "", "", "", "", ErrInvalidGitHubSourceURL(errors.New("invalid source URL, specify owner and repo"))
	}
	if len(parts) >= 3 {
		branch = parts[2]
	}
	if len(parts) == 4 {
		root = parts[3]
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git"), branch, root, nil
}

func (gr GitRepo) resolveReleaseTag(owner, repo string) (string, error) {
	fetchTags := gr.getLatestReleaseTags
	if fetchTags == nil {
		fetchTags = utils.GetLatestReleaseTagsSorted
	}
	versions, err := fetchTags(owner, repo)
	if errors.Is(err, utils.ErrNoReleases) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(versions) == 0 {
		return "", nil
	}
	return versions[len(versions)-1], nil
}

func fileInterceptor(w *bytes.Buffer, workDir string) walker.FileInterceptor {
	return func(file walker.File) error {
		unpackDir, err := os.MkdirTemp(workDir, "file-")
		if err != nil {
			return utils.ErrCreateDir(err, workDir)
		}
		if w.Len() > 0 {
			if !bytes.HasSuffix(w.Bytes(), []byte("\n")) {
				w.WriteByte('\n')
			}
			if !bytes.HasSuffix(w.Bytes(), []byte("\n---\n")) && !bytes.Equal(w.Bytes(), []byte("---\n")) {
				w.WriteString("---\n")
			}
		}
		return ProcessContent(w, unpackDir, file.Path)
	}
}

func crdFileInterceptor(w io.Writer, workDir string) walker.FileInterceptor {
	return func(file walker.File) error {
		root, err := unpackArchive(workDir, file.Path)
		if err != nil {
			return err
		}
		if root != "" {
			return convertArchive(w, root, true)
		}
		filtered, err := readCRDsAndOpenAPI([]byte(file.Content), true)
		if len(filtered) > 0 {
			if _, writeErr := w.Write(filtered); writeErr != nil {
				return writeErr
			}
		}
		return err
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
