package kubernetes

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/resource"
)

const (
	tokenVolumePrefix    = "kube-api-access-"
	limitRangeAnnotation = "kubernetes.io/limit-ranger"
	limitRangePrefix     = "LimitRanger plugin set: "
)

// lookup reads another object in the cluster by its API path. When a service
// account or priority class cannot be read, nothing is copied from it.
type lookup func(path string) (map[string]any, error)

func restLookup(helper *resource.Helper) lookup {
	return func(path string) (map[string]any, error) {
		raw, err := helper.RESTClient.Get().AbsPath(path).Do(context.TODO()).Raw()
		if err != nil {
			return nil, err
		}
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON(raw); err != nil {
			return nil, err
		}
		return object.Object, nil
	}
}

// keepAdmissionFields copies onto a Pod or PersistentVolumeClaim replacement the
// fields the API server filled in on create and does not fill in again on
// update. Those fields cannot be changed later, so a replacement without them is
// rejected. A value is copied only when it is what the cluster would have picked
// itself, so that removing something the design used to set is still rejected.
// It reports whether anything was copied.
//
// Not covered, so those redeploys still fail with the API server's error: fields
// added by third-party mutating webhooks, the node selector and tolerations a
// RuntimeClass adds, and affinity merged from matchLabelKeys.
func keepAdmissionFields(desired, live *unstructured.Unstructured, get lookup) bool {
	spec, ok := desired.Object["spec"].(map[string]any)
	liveSpec, liveOK := live.Object["spec"].(map[string]any)
	if !ok || !liveOK {
		return false
	}
	if desired.GetKind() == "PersistentVolumeClaim" {
		return keepStorageClass(spec, liveSpec, live)
	}

	for _, field := range []string{"serviceAccountName", "priorityClassName"} {
		if spec[field] == "" {
			delete(spec, field)
		}
	}
	if secrets, ok := spec["imagePullSecrets"].([]any); ok && len(secrets) == 0 {
		delete(spec, "imagePullSecrets")
	}
	kept := false
	if spec["serviceAccount"] == nil && liveSpec["serviceAccountName"] == "default" {
		kept = keepMissing(spec, liveSpec, "serviceAccountName")
	}
	kept = keepPullSecrets(spec, liveSpec, live.GetNamespace(), get) || kept
	kept = keepDefaultPriorityClass(spec, liveSpec, get) || kept
	kept = keepMissing(spec, liveSpec, "overhead") || kept
	if spec["automountServiceAccountToken"] == liveSpec["automountServiceAccountToken"] {
		kept = keepTokenVolume(spec, liveSpec) || kept
	}
	if added := live.GetAnnotations()[limitRangeAnnotation]; keepLimitRangeResources(spec, liveSpec, added) {
		annotations := desired.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[limitRangeAnnotation] = added
		desired.SetAnnotations(annotations)
		kept = true
	}
	return kept
}

// keepMissing copies a field the manifest leaves out or sets to null.
func keepMissing(desired, live map[string]any, field string) bool {
	value, inLive := live[field]
	if desired[field] != nil || !inLive {
		return false
	}
	desired[field] = value
	return true
}

// keepStorageClass uses the claim's field ownership because the cluster's default
// can change after creation. Kubernetes records field ownership before the
// DefaultStorageClass admission plugin sets the class.
func keepStorageClass(spec, liveSpec map[string]any, live *unstructured.Unstructured) bool {
	name, _ := liveSpec["storageClassName"].(string)
	if spec["storageClassName"] != nil || name == "" {
		return false
	}
	hasSpecHistory := false
	for _, entry := range live.GetManagedFields() {
		if entry.Subresource != "" {
			continue
		}
		if entry.APIVersion != "v1" || entry.FieldsType != "FieldsV1" || entry.FieldsV1 == nil {
			return false
		}
		var fields struct {
			Spec map[string]json.RawMessage `json:"f:spec"`
		}
		if err := json.Unmarshal(entry.FieldsV1.Raw, &fields); err != nil {
			return false
		}
		if _, owned := fields.Spec["f:storageClassName"]; owned {
			return false
		}
		// accessModes is required on create. Ownership of only metadata or
		// controller fields cannot tell us what was originally requested.
		if _, owned := fields.Spec["f:accessModes"]; owned {
			hasSpecHistory = true
		}
	}
	return hasSpecHistory && keepMissing(spec, liveSpec, "storageClassName")
}

// keepPullSecrets keeps the pull secrets the Pod took from its service account.
func keepPullSecrets(spec, live map[string]any, namespace string, get lookup) bool {
	account, _ := live["serviceAccountName"].(string)
	secrets, _ := live["imagePullSecrets"].([]any)
	if spec["imagePullSecrets"] != nil || len(secrets) == 0 || account == "" {
		return false
	}
	serviceAccount, err := get("/api/v1/namespaces/" + namespace + "/serviceaccounts/" + account)
	if err != nil || !reflect.DeepEqual(serviceAccount["imagePullSecrets"], live["imagePullSecrets"]) {
		return false
	}
	return keepMissing(spec, live, "imagePullSecrets")
}

// keepDefaultPriorityClass keeps the class a global default PriorityClass gave
// the Pod. The API server restores the priority itself.
func keepDefaultPriorityClass(spec, live map[string]any, get lookup) bool {
	name, _ := live["priorityClassName"].(string)
	if spec["priorityClassName"] != nil || name == "" {
		return false
	}
	class, err := get("/apis/scheduling.k8s.io/v1/priorityclasses/" + name)
	if err != nil || class["globalDefault"] != true {
		return false
	}
	return keepMissing(spec, live, "priorityClassName")
}

// objects returns the entries of a list field that are objects.
func objects(parent map[string]any, field string) []map[string]any {
	list, _ := parent[field].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if object, ok := item.(map[string]any); ok {
			out = append(out, object)
		}
	}
	return out
}

func find(list []map[string]any, key string, value any) map[string]any {
	for _, item := range list {
		if item[key] == value {
			return item
		}
	}
	return nil
}

func appendTo(parent map[string]any, field string, item map[string]any) {
	list, _ := parent[field].([]any)
	parent[field] = append(list, item)
}

// keepTokenVolume copies the service account token volume and its mounts.
func keepTokenVolume(spec, live map[string]any) bool {
	kept := false
	for _, volume := range objects(live, "volumes") {
		name, _ := volume["name"].(string)
		if !strings.HasPrefix(name, tokenVolumePrefix) || find(objects(spec, "volumes"), "name", name) != nil {
			continue
		}
		appendTo(spec, "volumes", volume)
		kept = true
		for _, field := range []string{"containers", "initContainers"} {
			for _, container := range objects(spec, field) {
				liveContainer := find(objects(live, field), "name", container["name"])
				mount := find(objects(liveContainer, "volumeMounts"), "name", name)
				if mount == nil || find(objects(container, "volumeMounts"), "mountPath", mount["mountPath"]) != nil {
					continue
				}
				appendTo(container, "volumeMounts", mount)
			}
		}
	}
	return kept
}

// keepLimitRangeResources copies the requests and limits LimitRanger added,
// which it lists per container in an annotation, for example
// "LimitRanger plugin set: cpu, memory request for container c; cpu limit for init container i".
func keepLimitRangeResources(spec, live map[string]any, added string) bool {
	entries, ok := strings.CutPrefix(added, limitRangePrefix)
	if !ok {
		return false
	}
	kept := false
	for _, entry := range strings.Split(entries, "; ") {
		words := strings.Fields(strings.ReplaceAll(entry, ",", ""))
		// <resources...> request|limit for [init] container <name>
		at := slices.Index(words, "for")
		if at < 2 || at+2 >= len(words) {
			continue
		}
		field := "containers"
		if words[at+1] == "init" {
			field = "initContainers"
		}
		list, name := words[at-1]+"s", words[len(words)-1]
		container := find(objects(spec, field), "name", name)
		if container == nil {
			continue
		}
		for _, resourceName := range words[:at-1] {
			value, found, _ := unstructured.NestedString(find(objects(live, field), "name", name), "resources", list, resourceName)
			if set, _, _ := unstructured.NestedFieldNoCopy(container, "resources", list, resourceName); set != nil || !found {
				continue
			}
			if resources, ok := container["resources"].(map[string]any); ok && resources[list] == nil {
				delete(resources, list)
			}
			if container["resources"] == nil {
				delete(container, "resources")
			}
			if err := unstructured.SetNestedField(container, value, "resources", list, resourceName); err == nil {
				kept = true
			}
		}
	}
	return kept
}
