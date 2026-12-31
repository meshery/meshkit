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
	switch scheme {
	case "git":
		return GitRepo{
			URL:         url,
			PackageName: gp.PackageName,
			Recursive:   gp.Recursive,
			MaxDepth:    gp.MaxDepth,
			Extensions:  gp.Extensions,
		}
	case "http", "https":
		if isGitHubRepoURL(url) {
			return GitRepo{
				URL:         url,
				PackageName: gp.PackageName,
				Recursive:   gp.Recursive,
				MaxDepth:    gp.MaxDepth,
				Extensions:  gp.Extensions,
			}
		}
		return URL{
			URL:         url,
			PackageName: gp.PackageName,
		}
	}
	return nil
}

// isGitHubRepoURL reports whether u points to a GitHub repository (root, tree,
// blob, or release tag) rather than a direct file, archive, or release asset.
func isGitHubRepoURL(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Hostname(), "github.com") {
		return false
	}
	parts := splitCleanPath(u.Path)
	if len(parts) < 2 {
		return false
	}
	if len(parts) == 2 {
		return true
	}
	switch parts[2] {
	case "tree", "blob":
		return true
	case "releases":
		return len(parts) >= 4 && parts[3] == "tag"
	default:
		return false
	}
}
