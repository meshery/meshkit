package kubernetes

import (
	"context"

	"github.com/meshery/meshkit/encoding"
	"github.com/meshery/meshkit/internal/crdversion"
	"github.com/meshery/meshkit/utils"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

type CRD struct {
	Items []CRDItem `json:"items"`
}

type CRDItem struct {
	Spec Spec `json:"spec"`
}

type Spec struct {
	Names    names  `json:"names"`
	Group    string `json:"group"`
	Versions []struct {
		Name string `json:"name"`
		// Served is nil when the CRD does not say, which counts as served.
		Served *bool `json:"served,omitempty"`
	} `json:"versions"`
}

type names struct {
	ResourceName string `json:"plural"`
}

func GetAllCustomResourcesInCluster(ctx context.Context, client rest.Interface) ([]*schema.GroupVersionResource, error) {
	crdresult, err := client.Get().RequestURI("/apis/apiextensions.k8s.io/v1/customresourcedefinitions").Do(ctx).Raw()
	if err != nil {
		return nil, err
	}
	var xcrd CRD
	gvks := []*schema.GroupVersionResource{}
	err = encoding.Unmarshal(crdresult, &xcrd)
	if err != nil {
		return nil, err
	}
	for _, c := range xcrd.Items {
		gvks = append(gvks, GetGVRForCustomResources(&c))
	}
	return gvks, nil
}

// GetGVRForCustomResources returns the GroupVersionResource of a CRD in its
// preferred version, see preferredVersion.
func GetGVRForCustomResources(crd *CRDItem) *schema.GroupVersionResource {
	return &schema.GroupVersionResource{
		Group:    crd.Spec.Group,
		Version:  preferredVersion(crd),
		Resource: crd.Spec.Names.ResourceName,
	}
}

// preferredVersion returns the served version with the highest priority,
// whatever the order of spec.versions: v2, v1, v1beta2, v1beta1, v1alpha1, or
// the newest stable date for versions named by date, such as Azure Service
// Operator's. component.Generate ranks versions with the same
// crdversion.Compare, so a resource found through this version matches the
// component generated from the same CRD.
//
// The first version is used when none is served. As in Kubernetes, neither
// "deprecated" nor "storage: true" changes the choice.
func preferredVersion(crd *CRDItem) string {
	preferred := ""
	for _, v := range crd.Spec.Versions {
		if v.Name == "" || (v.Served != nil && !*v.Served) {
			continue
		}
		if preferred == "" || crdversion.Compare(v.Name, preferred) > 0 {
			preferred = v.Name
		}
	}
	if preferred == "" {
		return crd.Spec.Versions[0].Name
	}
	return preferred
}

func IsCRD(manifest string) bool {
	cueValue, err := utils.YamlToCue(manifest)
	if err != nil {
		return false
	}
	kind, err := utils.Lookup(cueValue, "kind")
	if err != nil {
		return false
	}
	kindStr, err := kind.String()
	if err != nil {
		return false
	}

	return kindStr == "CustomResourceDefinition"
}
