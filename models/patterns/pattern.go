package patterns

import (
	"fmt"

	"github.com/Masterminds/semver/v3"

	"github.com/meshery/meshkit/encoding"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	regv1beta1 "github.com/meshery/meshkit/models/meshmodel/registry/v1beta1"
	"github.com/meshery/meshkit/utils"
	modelv1beta1 "github.com/meshery/schemas/models/v1beta1/model"
	component "github.com/meshery/schemas/models/v1beta2/component"
	registrycomponent "github.com/meshery/schemas/models/v1beta3/component"
	pattern "github.com/meshery/schemas/models/v1beta3/design"
)

func GetNextVersion(p *pattern.PatternFile) (string, error) {
	// Existing patterns do not have version hence when trying to assign next version for such patterns, it will fail the validation.
	// Hence, if version is not present, start versioning for those afresh.
	if p.Version == "" {
		AssignVersion(p)
		return p.Version, nil
	}
	version, err := semver.NewVersion(p.Version)
	if err != nil {
		return "", err
		// return ErrInvalidVersion(err) // send meshkit error
	}

	nextVersion := version.IncPatch().String()
	return nextVersion, nil
}

func AssignVersion(p *pattern.PatternFile) {
	p.Version = semver.New(0, 0, 1, "", "").String()
}
func GetPatternFormat(patternFile string) (*pattern.PatternFile, error) {
	pattern := pattern.PatternFile{}
	err := encoding.Unmarshal([]byte(patternFile), &pattern)
	if err != nil {
		err = utils.ErrDecodeYaml(err)
		return nil, err
	}
	return &pattern, nil
}

func ProcessAnnotations(pattern *pattern.PatternFile) {
	components := []*component.ComponentDefinition{}
	for _, component := range pattern.Components {
		if !component.Metadata.IsAnnotation {
			components = append(components, component)
		}
	}
	pattern.Components = components
}

func ProcessComponentStatus(pattern *pattern.PatternFile) {
	components := []*component.ComponentDefinition{}

	hasComponentStatus := func(component *component.ComponentDefinition) bool {
		return component != nil && component.Status != nil
	}

	for _, component := range pattern.Components {
		if hasComponentStatus(component) && string(*component.Status) == "ignored" {
			continue
		}
		components = append(components, component)
	}
	pattern.Components = components
}

// DehydratePattern removes model and component (schema and capabilities) definitions from the pattern file
func DehydratePattern(pattern *pattern.PatternFile) {
	for _, comp := range pattern.Components {
		comp.Component.Schema = ""
		comp.Capabilities = nil
		if comp.Model != nil {
			// Design components embed a v1beta2 model but still carry a
			// v1beta1 ModelReference; the two are field-for-field identical.
			ref := comp.Model.ToReference()
			comp.ModelReference = modelv1beta1.ModelReference{
				ID:          ref.ID,
				Name:        ref.Name,
				DisplayName: ref.DisplayName,
				Version:     ref.Version,
				Model:       modelv1beta1.Model(ref.Model),
				Registrant:  modelv1beta1.RegistrantReference(ref.Registrant),
			}
		}
		comp.Model = nil
	}
}

// HydratePattern adds model and component (schema and capabilities) definitions to the pattern file
// from the model version each component references. If that version is not registered, or the
// component references none, any registered version of the model is used. A failed lookup is
// returned as an error and never falls back to another version.
func HydratePattern(pattern *pattern.PatternFile, registryManager *registry.RegistryManager) []error {
	entityCache := registry.RegistryEntityCache{}

	errors := []error{}

	for _, comp := range pattern.Components {

		componentFilter := regv1beta1.ComponentFilter{
			Name:       comp.Component.Kind,
			APIVersion: comp.Component.Version,
			ModelName:  comp.ModelReference.Name,
			Version:    comp.ModelReference.Model.Version,
		}

		componentList, _, _, err := registryManager.GetEntitiesMemoized(&componentFilter, &entityCache)
		if err == nil && len(componentList) == 0 && componentFilter.Version != "" {
			// The design's model version is not registered; use any registered version.
			componentFilter.Version = ""
			componentList, _, _, err = registryManager.GetEntitiesMemoized(&componentFilter, &entityCache)
		}
		if err != nil {
			errors = append(errors, fmt.Errorf("failed to look up component %s:%s in registry: %w", comp.Component.Kind, comp.Component.Version, err))
			continue
		}
		if len(componentList) == 0 {
			errors = append(errors, fmt.Errorf("component %s:%s not found in registry", comp.Component.Kind, comp.Component.Version))
			continue // component not found in registry
		}
		// Registry stores v1beta3/component.ComponentDefinition (canonical
		// casing, implements entity.Entity). design.PatternFile.Components is
		// typed v1beta2/component.ComponentDefinition per the schemas type
		// graph (see v1beta3/const.go). The inner Model pointer type
		// (*modelv1beta2.ModelDefinition), Component struct, and Capabilities
		// slice are the same underlying types across both component versions,
		// so these field assignments are safe.
		componentDef := componentList[0].(*registrycomponent.ComponentDefinition)

		comp.Model = componentDef.Model
		comp.Component.Schema = componentDef.Component.Schema
		comp.Capabilities = componentDef.Capabilities
	}
	return errors
}
