package github

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"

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
	// Keep the selected documents in memory so the download and extraction
	// directories can be removed before component generation.
	manifest     []byte
	autoDiscover bool
	branch       string
	repository   string
	version      string
	SourceURL    string `yaml:"source_url" json:"sourceUrl"`
}

// GetVersion returns the normalized model version used for the registry
// directory. See utils.NormalizeVersion for release tags and asset names
// and docs/git-walkers.md for the branch fallback.
func (gp GitHubPackage) GetVersion() string {
	return utils.NormalizeVersion(gp.version)
}

func (gp GitHubPackage) GetSourceURL() string {
	return gp.SourceURL
}

func (gp GitHubPackage) GetName() string {
	return gp.Name
}

func validIdentity(c _component.Component, requireGroup bool) bool {
	if strings.TrimSpace(c.Kind) == "" {
		return false
	}
	group, version, grouped := strings.Cut(c.Version, "/")
	if !grouped {
		return !requireGroup && strings.TrimSpace(c.Version) != ""
	}
	return strings.TrimSpace(group) != "" && strings.TrimSpace(version) != "" && !strings.Contains(version, "/")
}

func (gp GitHubPackage) generateOpenAPI(resource string) ([]_component.ComponentDefinition, error) {
	comps, err := component.GenerateFromOpenAPI(resource, gp)
	if gp.autoDiscover {
		comps = slices.DeleteFunc(comps, func(c _component.ComponentDefinition) bool {
			return !validIdentity(c.Component, false)
		})
	}
	return comps, err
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

			comps, err := gp.generateOpenAPI(resource)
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
