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

var defaultRepoExtensions = []string{".yaml", ".yml", ".json", ".tgz", ".tar.gz", ".zip"}

type GitRepo struct {
	// <git://github.com/owner/repo[/branch[/root]]> or <https://github.com/owner/repo[/tree/branch[/root]]>
	URL         *url.URL
	PackageName string
	Recursive   bool
	MaxDepth    int
	Extensions  []string

	// Optional overrides used in tests to avoid live GitHub network calls.
	baseURL              string
	getLatestReleaseTags func(owner, repo string) ([]string, error)
}

// Assumpations: 1. Always a K8s manifest
// 2. Unzipped/unarchived File type

func (gr GitRepo) GetContent() (models.Package, error) {
	gitWalker := walker.NewGit()

	details, err := gr.parseSourceDetails()
	if err != nil {
		return nil, err
	}

	version, err := gr.resolveVersion(details)
	if err != nil {
		return nil, ErrInvalidGitHubSourceURL(err)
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

	autoDiscover := details.root == ""
	recursive := gr.Recursive || autoDiscover
	extensions := gr.Extensions
	if autoDiscover && extensions == nil {
		extensions = defaultRepoExtensions
	}

	var manifest bytes.Buffer
	fileHook := fileInterceptor(&manifest, workDir)
	dirHook := dirInterceptor(&manifest, recursive)
	if autoDiscover {
		fileHook = crdFileInterceptor(&manifest, workDir)
		dirHook = crdDirInterceptor(&manifest, recursive)
	}

	gw := gitWalker.
		Owner(details.owner).
		Repo(details.repo).
		MaxDepth(gr.MaxDepth).
		AllowedExtensions(extensions).
		RegisterFileInterceptor(fileHook).
		RegisterDirInterceptor(dirHook)

	if gr.baseURL != "" {
		gw = gw.BaseURL(gr.baseURL)
	}
	if details.branch != "" {
		gw = gw.Branch(details.branch)
	}

	effectiveRoot := details.root
	if recursive {
		if !strings.HasSuffix(effectiveRoot, "/**") {
			effectiveRoot += "/**"
		}
	} else {
		effectiveRoot = strings.TrimSuffix(effectiveRoot, "/**")
	}
	gw = gw.Root(effectiveRoot)

	if version != "" {
		gw = gw.ReferenceName(fmt.Sprintf("refs/tags/%s", version))
	}
	err = gw.Walk()

	if err != nil {
		return nil, walker.ErrCloningRepo(err)
	}
	if autoDiscover && manifest.Len() == 0 {
		return nil, ErrNoComponentsInArchive()
	}

	return GitHubPackage{
		Name:       gr.PackageName,
		manifest:   manifest.Bytes(),
		branch:     details.branch,
		repository: details.repo,
		SourceURL:  gr.URL.String(),
		version:    version,
	}, nil
}

type sourceDetails struct {
	owner          string
	repo           string
	branch         string
	tag            string
	root           string
	explicitBranch bool
}

func splitCleanPath(p string) []string {
	raw := strings.Split(strings.Trim(p, "/"), "/")
	parts := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	return parts
}

func (gr GitRepo) parseSourceDetails() (sourceDetails, error) {
	if gr.URL == nil {
		return sourceDetails{}, ErrInvalidGitHubSourceURL(fmt.Errorf("source URL is nil"))
	}
	parts := splitCleanPath(gr.URL.Path)
	if len(parts) < 2 {
		return sourceDetails{}, ErrInvalidGitHubSourceURL(fmt.Errorf("Source URL %s is invalid, specify at least owner and repo in the url", gr.URL.String()))
	}

	owner := parts[0]
	repo := strings.TrimSuffix(parts[1], ".git")
	if owner == "" || repo == "" {
		return sourceDetails{}, ErrInvalidGitHubSourceURL(fmt.Errorf("Source URL %s is invalid, specify owner and repo in the url", gr.URL.String()))
	}

	sd := sourceDetails{owner: owner, repo: repo}
	switch {
	case len(parts) == 2:
		return sd, nil
	case parts[2] == "tree" || parts[2] == "blob":
		if len(parts) < 4 {
			return sourceDetails{}, ErrInvalidGitHubSourceURL(fmt.Errorf("Source URL %s is invalid, missing branch after /%s/", gr.URL.String(), parts[2]))
		}
		sd.branch = parts[3]
		sd.explicitBranch = true
		if len(parts) > 4 {
			sd.root = strings.Join(parts[4:], "/")
		}
		return sd, nil
	case parts[2] == "releases" && len(parts) >= 4 && parts[3] == "tag":
		if len(parts) < 5 {
			return sourceDetails{}, ErrInvalidGitHubSourceURL(fmt.Errorf("Source URL %s is invalid, missing tag after /releases/tag/", gr.URL.String()))
		}
		sd.tag = parts[4]
		return sd, nil
	case len(parts) == 3:
		sd.branch = parts[2]
		return sd, nil
	default:
		sd.branch = parts[2]
		sd.root = strings.Join(parts[3:], "/")
		return sd, nil
	}
}

func (gr GitRepo) resolveVersion(details sourceDetails) (string, error) {
	if details.tag != "" {
		return details.tag, nil
	}
	if details.explicitBranch {
		return "", nil
	}
	fetchTags := gr.getLatestReleaseTags
	if fetchTags == nil {
		fetchTags = utils.GetLatestReleaseTagsSorted
	}
	versions, err := fetchTags(details.owner, details.repo)
	if err != nil || len(versions) == 0 {
		// Repositories without release tags fall back to cloning the branch
		// (or the repository's default branch when branch is empty).
		return "", nil
	}
	return versions[len(versions)-1], nil
}

func (gr GitRepo) extractRepoDetailsFromSourceURL() (owner, repo, branch, root string, err error) {
	details, err := gr.parseSourceDetails()
	if err != nil {
		return "", "", "", "", err
	}
	branchOrTag := details.branch
	if branchOrTag == "" {
		branchOrTag = details.tag
	}
	return details.owner, details.repo, branchOrTag, details.root, nil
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

func crdFileInterceptor(w io.Writer, workDir string) walker.FileInterceptor {
	return func(file walker.File) error {
		unpackDir, err := os.MkdirTemp(workDir, "file-")
		if err != nil {
			return utils.ErrCreateDir(err, workDir)
		}
		var raw bytes.Buffer
		if err := ProcessContent(&raw, unpackDir, file.Path); err != nil {
			return err
		}
		return writeFilteredCRDs(w, raw.Bytes())
	}
}

func crdDirInterceptor(w io.Writer, skipProcessedCharts bool) walker.DirInterceptor {
	return func(d walker.Directory) error {
		var raw bytes.Buffer
		if err := helm.ConvertToK8sManifest(d.Path, "", &raw); err != nil {
			return err
		}
		if err := writeFilteredCRDs(w, raw.Bytes()); err != nil {
			return err
		}
		if skipProcessedCharts && helm.IsHelmChart(d.Path) {
			return filepath.SkipDir
		}
		return nil
	}
}

func writeFilteredCRDs(w io.Writer, raw []byte) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	filtered, err := readCRDsAndOpenAPI(raw)
	if len(filtered) > 0 {
		if _, writeErr := w.Write(filtered); writeErr != nil {
			return writeErr
		}
	}
	return err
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
