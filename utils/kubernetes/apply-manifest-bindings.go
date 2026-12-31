package kubernetes

import (
	"context"
	"errors"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/cli-runtime/pkg/resource"
)

// replaceObject carries forward what the cluster filled in before replacing an existing resource.
func replaceObject(ctx context.Context, helper *resource.Helper, namespace, name string, obj runtime.Object) (runtime.Object, error) {
	if err := keepResourceBinding(ctx, helper, namespace, name, obj); err != nil {
		return nil, err
	}
	return replaceResourceContext(ctx, helper, namespace, name, true, obj)
}

// keepResourceBinding carries a Kubernetes-assigned binding, and the fields
// the API server filled in on create, into a replacement when the manifest leaves them
// out. Explicit values still go to Kubernetes as supplied.
func keepResourceBinding(ctx context.Context, helper *resource.Helper, namespace, name string, obj runtime.Object) error {
	desired, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	kind := desired.GroupVersionKind()
	if kind.Group != "" {
		return nil
	}
	var field string
	switch kind.Kind {
	case "Pod":
		field = "nodeName"
	case "PersistentVolumeClaim":
		field = "volumeName"
	default:
		return nil
	}
	requested, _, err := unstructured.NestedFieldNoCopy(desired.Object, "spec", field)
	if err != nil {
		return err
	}

	current, err := getObjectContext(ctx, helper, namespace, name)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return errors.Join(ctxErr, err)
		}
		// Leave a failed lookup to the usual replace path, including when the object was deleted.
		return nil
	}
	live, ok := current.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	keptDefaults := keepAdmissionFields(desired, live)
	binding, _, err := unstructured.NestedString(live.Object, "spec", field)
	if err != nil {
		return err
	}
	// A different binding, or one the cluster has not made, goes through as written.
	if requested != nil && (binding == "" || requested != binding) {
		binding = ""
		if !keptDefaults {
			// Nothing is copied, so only tie the replace to the version read here.
			if desired.GetResourceVersion() == "" {
				desired.SetResourceVersion(live.GetResourceVersion())
			}
			return nil
		}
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
