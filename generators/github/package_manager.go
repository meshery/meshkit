package github

import (
	"errors"
	"net/url"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/generators/models"
	"github.com/meshery/meshkit/utils/walker"
)

type GitHubPackageManager struct {
	PackageName string
	SourceURL   string
	Recursive   bool
	MaxDepth    int
	Extensions  []string
}

func (ghpm GitHubPackageManager) GetPackage() (models.Package, error) {
	url, err := url.Parse(ghpm.SourceURL)
	if err != nil {
		return nil, walker.ErrCloningRepo(errors.New("invalid source URL"))
	}
	protocol := url.Scheme

	downloader := NewDownloaderForScheme(protocol, url, ghpm)
	if downloader == nil {
		err = errors.New("unsupported protocol")
		return nil, ErrGenerateGitHubPackage(err, ghpm.PackageName)
	}
	ghPackage, err := downloader.GetContent()
	if err != nil {
		// ErrGenerateGitHubPackage keeps only the text of an error, not its code.
		if meshkiterrors.GetCode(err) == ErrNoComponentsInArchiveCode {
			return nil, err
		}
		return nil, ErrGenerateGitHubPackage(err, ghpm.PackageName)
	}
	return ghPackage, nil
}
