package converter

import (
	"bytes"

	"github.com/meshery/meshkit/internal/yamlwrite"
	"github.com/meshery/meshkit/models/patterns"
	"github.com/meshery/meshkit/utils"
	component "github.com/meshery/schemas/models/v1beta2/component"
	pattern "github.com/meshery/schemas/models/v1beta3/design"
)

type K8sConverter struct{}

func (k *K8sConverter) Convert(patternFile string) (string, error) {
	pattern, err := patterns.GetPatternFormat(patternFile)
	if err != nil {
		return "", err
	}

	patterns.ProcessAnnotations(pattern)
	patterns.ProcessComponentStatus(pattern)
	return NewK8sManifestsFromPatternfile(pattern)
}

func NewK8sManifestsFromPatternfile(patternFile *pattern.PatternFile) (string, error) {

	buf := bytes.NewBufferString("")

	enc := yamlwrite.NewEncoder(buf, 2)
	for _, comp := range patternFile.Components {
		err := enc.Encode(CreateK8sResourceStructure(comp))
		if err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

// CreateK8sResourceStructure builds the Kubernetes resource for a component. Its
// name is the component's display name, and is left out only when that is empty
// and a generateName is configured. From the configured metadata it keeps the
// labels, annotations, namespace, generateName and finalizers.
func CreateK8sResourceStructure(comp *component.ComponentDefinition) map[string]interface{} {
	annotations := map[string]interface{}{}
	labels := map[string]interface{}{}
	namespace := "default"
	generateName := ""
	var finalizers interface{}

	_confMetadata, ok := comp.Configuration["metadata"]
	if ok {
		confMetadata, err := utils.Cast[map[string]interface{}](_confMetadata)
		if err == nil {

			_annotations, ok := confMetadata["annotations"]
			if ok {
				annotations, _ = utils.Cast[map[string]interface{}](_annotations)
			}

			_label, ok := confMetadata["labels"]
			if ok {
				labels, _ = utils.Cast[map[string]interface{}](_label)
			}

			_ns, ok := confMetadata["namespace"]
			if ok {
				namespace, _ = utils.Cast[string](_ns)
			}

			generateName, _ = utils.Cast[string](confMetadata["generateName"])
			finalizers = confMetadata["finalizers"]
		}
	}

	// Fields that the cluster sets itself, like uid, are left out on purpose.
	metadata := map[string]interface{}{
		"name":        comp.DisplayName,
		"annotations": annotations,
		"labels":      labels,
		"namespace":   namespace,
	}
	if generateName != "" {
		metadata["generateName"] = generateName
		if comp.DisplayName == "" {
			delete(metadata, "name")
		}
	}
	if finalizers != nil {
		metadata["finalizers"] = finalizers
	}

	component := map[string]interface{}{
		"apiVersion": comp.Component.Version,
		"kind":       comp.Component.Kind,
		"metadata":   metadata,
	}

	for k, v := range comp.Configuration {
		if k == "apiVersion" || k == "kind" || k == "metadata" || k == "namespace" {
			continue
		}

		component[k] = v
	}
	return component
}
