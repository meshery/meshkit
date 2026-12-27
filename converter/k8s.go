package converter

import (
	"bytes"
	"slices"
	"strings"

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
// labels, annotations, namespace, generateName and finalizers. Without a
// configured namespace it uses "default", except for the cluster-scoped kinds of
// Kubernetes itself, which have none.
func CreateK8sResourceStructure(comp *component.ComponentDefinition) map[string]interface{} {
	annotations := map[string]interface{}{}
	labels := map[string]interface{}{}
	namespace, namespaceConfigured := "default", false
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
				if configured, _ := utils.Cast[string](_ns); configured != "" {
					namespace, namespaceConfigured = configured, true
				}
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
	if !namespaceConfigured && isClusterScoped(comp.Component.Version, comp.Component.Kind) {
		delete(metadata, "namespace")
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

// clusterScopedKinds are the cluster-scoped kinds that Kubernetes ships, by API
// group. The list matches Kubernetes 1.38: the types marked genclient:nonNamespaced
// in k8s.io/api v0.38.0, without the review requests, which are never stored, plus
// CustomResourceDefinition and APIService. A component's IsNamespaced cannot be
// used instead: false also means that the scope was never recorded, and a
// namespaced resource must not lose its namespace. Custom cluster-scoped kinds
// therefore still get "default".
var clusterScopedKinds = map[string][]string{
	"": {"ComponentStatus", "Namespace", "Node", "PersistentVolume"},
	"admissionregistration.k8s.io": {
		"MutatingAdmissionPolicy", "MutatingAdmissionPolicyBinding", "MutatingWebhookConfiguration",
		"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding", "ValidatingWebhookConfiguration",
	},
	"apiextensions.k8s.io":         {"CustomResourceDefinition"},
	"apiregistration.k8s.io":       {"APIService"},
	"certificates.k8s.io":          {"CertificateSigningRequest", "ClusterTrustBundle"},
	"flowcontrol.apiserver.k8s.io": {"FlowSchema", "PriorityLevelConfiguration"},
	"networking.k8s.io":            {"IPAddress", "IngressClass", "ServiceCIDR"},
	"internal.apiserver.k8s.io":    {"StorageVersion"},
	"node.k8s.io":                  {"RuntimeClass"},
	"storagemigration.k8s.io":      {"StorageVersionMigration"},
	"rbac.authorization.k8s.io":    {"ClusterRole", "ClusterRoleBinding"},
	"resource.k8s.io":              {"DeviceClass", "DeviceTaintRule", "ResourcePoolStatusRequest", "ResourceSlice"},
	"scheduling.k8s.io":            {"PriorityClass"},
	"storage.k8s.io":               {"CSIDriver", "CSINode", "StorageClass", "VolumeAttachment", "VolumeAttributesClass"},
}

func isClusterScoped(apiVersion, kind string) bool {
	group, _, found := strings.Cut(apiVersion, "/")
	if !found {
		group = ""
	}
	return slices.Contains(clusterScopedKinds[group], kind)
}
