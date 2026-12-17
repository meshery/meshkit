package generators

import (
	"fmt"

	"github.com/meshery/meshkit/generators/artifacthub"
	"github.com/meshery/meshkit/generators/github"
	"github.com/meshery/meshkit/generators/models"
	"github.com/meshery/meshkit/utils"
)

const (
	artifactHub = "artifacthub"
	gitHub      = "github"
)

type GeneratorOptions struct {
	Recursive  bool
	MaxDepth   int
	Extensions []string
}

// manifestExtensions are what a github source is walked for when the caller
// names no extensions of its own: files a K8s or Helm conversion can read,
// including the archives the file interceptor unpacks.
var manifestExtensions = []string{".yaml", ".yml", ".json", ".tgz", ".tar.gz", ".zip"}

func NewGenerator(registrant, url, packageName string) (models.PackageManager, error) {
	return NewGeneratorWithOptions(registrant, url, packageName, GeneratorOptions{Recursive: true})
}

func NewGeneratorWithOptions(registrant, url, packageName string, opts GeneratorOptions) (models.PackageManager, error) {
	registrant = utils.ReplaceSpacesAndConvertToLowercase(registrant)
	switch registrant {
	case artifactHub:
		return artifacthub.ArtifactHubPackageManager{
			PackageName: packageName,
			SourceURL:   url,
		}, nil
	case gitHub:
		extensions := opts.Extensions
		if extensions == nil {
			extensions = manifestExtensions
		}
		return github.GitHubPackageManager{
			PackageName: packageName,
			SourceURL:   url,
			Recursive:   opts.Recursive,
			MaxDepth:    opts.MaxDepth,
			Extensions:  extensions,
		}, nil
	}
	return nil, ErrUnsupportedRegistrant(fmt.Errorf("generator not implemented for the registrant %s", registrant))
}
