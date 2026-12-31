package github

import (
	"bytes"
	"fmt"
	"io"

	"github.com/meshery/meshkit/internal/yamlwrite"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/component"
	"github.com/meshery/meshkit/utils/kubernetes"
	"github.com/meshery/meshkit/utils/manifests"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta2/model"
	_component "github.com/meshery/schemas/models/v1beta3/component"
	// gopkg.in/yaml.v3 drops a line break at the start of a text.
	"go.yaml.in/yaml/v3"
)

type GitHubPackage struct {
	Name string `yaml:"name" json:"name"`
	// manifest holds every Kubernetes manifest found in the source, read
	// while the package was fetched so no temporary file has to outlive it.
	manifest   []byte
	branch     string
	repository string
	version    string
	SourceURL  string `yaml:"source_url" json:"sourceUrl"`
}

// GetVersion returns the version the package's release tag or asset name
// carries ("release-v1.7.6-rc1" -> "v1.7.6-rc1",
// "..._v2.14.0.yaml" -> "v2.14.0"), which becomes the model version and the
// name of its version directory.
func (gp GitHubPackage) GetVersion() string {
	return utils.NormalizeVersion(gp.version)
}

func (gp GitHubPackage) GetSourceURL() string {
	return gp.SourceURL
}

func (gp GitHubPackage) GetName() string {
	return gp.Name
}

func (gp GitHubPackage) GenerateComponents(group string) ([]_component.ComponentDefinition, error) {
	components := make([]_component.ComponentDefinition, 0)

	// parse yaml and break into pages
	decoder := yaml.NewDecoder(bytes.NewReader(gp.manifest))

	errs := []error{}

	for {
		var crd map[string]any
		if err := decoder.Decode(&crd); err != nil {
			if err == io.EOF {
				break
			}
			// log the error and skip this particular resource
			return components, ErrGenerateGitHubPackage(fmt.Errorf("error decoding yaml: %w", err), gp.Name)
		}

		resourceBytes, err := yamlwrite.Marshal(crd, 2)
		if err != nil {
			return components, ErrGenerateGitHubPackage(fmt.Errorf("error marshaling yaml: %w", err), gp.Name)
		}

		resource := string(resourceBytes)

		include, err := component.IncludeComponentBasedOnGroup(resource, group)

		if err != nil {
			errs = append(errs, fmt.Errorf("error filtering component by group: %w", err))
		}

		if !include {
			continue
		}

		isCrd := kubernetes.IsCRD(resource)
		if !isCrd {
			// A Kubernetes object that is not a CRD (a Namespace, a Deployment,
			// the webhook configuration an operator installs next to its CRDs)
			// has no component. Read as an OpenAPI document it gives none at
			// best, and a field the OpenAPI loader reads with another type, such
			// as a webhook configuration's "webhooks" list, fails the package.
			if isKubernetesObject(crd) {
				continue
			}

			comps, err := component.GenerateFromOpenAPI(resource, gp)
			if err != nil {
				errs = append(errs, component.ErrGetSchema(err))
				continue
			}
			components = append(components, comps...)
		} else {

			comp, err := component.Generate(resource)
			if err != nil {
				continue
			}
			if comp.Model == nil {
				comp.Model = &model.ModelDefinition{}
			}
			if comp.Model.Metadata == nil {
				comp.Model.Metadata = &model.ModelDefinition_Metadata{}
			}
			if comp.Model.Metadata.AdditionalProperties == nil {
				comp.Model.Metadata.AdditionalProperties = make(map[string]interface{})
			}

			comp.Model.Metadata.AdditionalProperties["source_uri"] = gp.SourceURL
			comp.Model.Version = gp.GetVersion()
			comp.Model.Name = gp.Name
			comp.Model.Category = category.CategoryDefinition{
				Name: "",
			}
			comp.Model.DisplayName = manifests.FormatToReadableString(comp.Model.Name)
			components = append(components, comp)
		}

	}

	return components, utils.CombineErrors(errs, "\n")
}

// isKubernetesObject reports whether a decoded document is a Kubernetes object,
// which names its apiVersion and kind, rather than an OpenAPI document, which
// names its openapi version. An "openapi" field that is not a version, such as
// the path of a Kustomization's schema, does not make a document OpenAPI.
func isKubernetesObject(doc map[string]any) bool {
	if _, ok := doc["openapi"].(string); ok {
		return false
	}
	apiVersion, _ := doc["apiVersion"].(string)
	kind, _ := doc["kind"].(string)
	return apiVersion != "" && kind != ""
}
