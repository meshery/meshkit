package github

import (
	"net/url"
	"strings"

	"github.com/meshery/meshkit/generators/models"
)

type DownloaderScheme interface {
	GetContent() (models.Package, error)
}

func NewDownloaderForScheme(scheme string, url *url.URL, gp GitHubPackageManager) DownloaderScheme {
	isHTTP := scheme == "http" || scheme == "https"
	if scheme == "git" || (isHTTP && isGitHubRepoURL(url)) {
		return GitRepo{
			URL:         url,
			PackageName: gp.PackageName,
			Recursive:   gp.Recursive,
			MaxDepth:    gp.MaxDepth,
			Extensions:  gp.Extensions,
		}
	}
	if isHTTP {
		return URL{URL: url, PackageName: gp.PackageName}
	}
	return nil
}

func isGitHubRepoURL(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Hostname(), "github.com") {
		return false
	}
	owner, repo, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/"), "/")
	return ok && owner != "" && repo != "" && !strings.Contains(repo, "/")
}
