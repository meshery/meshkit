package kubernetes

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cli-runtime/pkg/resource"
)

// replaceObject carries forward live binding state before replacing an existing resource.
func replaceObject(helper *resource.Helper, namespace, name string, obj runtime.Object) (runtime.Object, error) {
	if err := keepResourceBinding(helper, namespace, name, obj); err != nil {
		return nil, err
	}
	return helper.Replace(namespace, name, true, obj)
}

// keepResourceBinding carries a Kubernetes-assigned binding into a replacement
// when the manifest leaves it out. Explicit bindings still go to Kubernetes as supplied.
func keepResourceBinding(helper *resource.Helper, namespace, name string, obj runtime.Object) error {
	desired, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	var field string
	switch desired.GroupVersionKind().GroupKind() {
	case schema.GroupKind{Kind: "Pod"}:
		field = "nodeName"
	case schema.GroupKind{Kind: "PersistentVolumeClaim"}:
		field = "volumeName"
	default:
		return nil
	}
	requested, specified, err := unstructured.NestedFieldNoCopy(desired.Object, "spec", field)
	if err != nil || (specified && field != "volumeName") {
		return err
	}

	current, err := helper.Get(namespace, name)
	if err != nil {
		// Leave a failed lookup to the usual replace path, including when the object was deleted.
		return nil
	}
	live, ok := current.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	binding, _, err := unstructured.NestedString(live.Object, "spec", field)
	if err != nil {
		return err
	}
	if specified && (binding == "" || requested != binding) {
		return nil
	}
	if binding != "" {
		if err := unstructured.SetNestedField(desired.Object, binding, "spec", field); err != nil {
			return err
		}
		if field == "volumeName" {
			keepVolumeBindingAnnotations(desired, live)
		}
	}
	// A later read could see a new version with a different binding.
	if desired.GetResourceVersion() == "" {
		desired.SetResourceVersion(live.GetResourceVersion())
	}
	return nil
}

// keepVolumeBindingAnnotations retains the volume controller's binding markers
// that the manifest omits when the replacement keeps the live volume name.
func keepVolumeBindingAnnotations(desired, live *unstructured.Unstructured) {
	liveAnnotations := live.GetAnnotations()
	annotations := desired.GetAnnotations()
	for _, key := range []string{"pv.kubernetes.io/bind-completed", "pv.kubernetes.io/bound-by-controller"} {
		value, present := liveAnnotations[key]
		if _, specified := annotations[key]; !present || specified {
			continue
		}
		if annotations == nil {
			annotations = make(map[string]string)
		}
		annotations[key] = value
	}
	if len(annotations) != 0 {
		desired.SetAnnotations(annotations)
	}
}
