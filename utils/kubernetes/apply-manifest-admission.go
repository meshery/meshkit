package kubernetes

import (
	"encoding/json"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	tokenVolumePrefix    = "kube-api-access-"
	limitRangeAnnotation = "kubernetes.io/limit-ranger"
	limitRangePrefix     = "LimitRanger plugin set: "
)

// keepAdmissionFields copies onto a Pod or PersistentVolumeClaim replacement the
// fields the API server filled in on create and does not fill in again on
// update. Those fields cannot be changed later, so a replacement without them is
// rejected. A value is copied only when the cluster picked it, so that removing
// something the design used to set is still rejected.
// It reports whether anything was copied.
//
// The default not-ready and unreachable tolerations are not copied:
// DefaultTolerationSeconds runs on update too and adds them again.
//
// Not covered, so those redeploys still fail with the API server's error: fields
// added by third-party mutating webhooks, the node selector and tolerations a
// RuntimeClass adds, and affinity merged from matchLabelKeys.
func keepAdmissionFields(desired, live *unstructured.Unstructured) bool {
	spec, ok := desired.Object["spec"].(map[string]any)
	liveSpec, liveOK := live.Object["spec"].(map[string]any)
	if !ok || !liveOK {
		return false
	}
	if desired.GetKind() == "PersistentVolumeClaim" {
		return keepUnowned(spec, liveSpec, live, "accessModes", "storageClassName")
	}

	for _, field := range []string{"serviceAccount", "serviceAccountName", "priorityClassName"} {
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
	for _, field := range []string{"imagePullSecrets", "priorityClassName", "overhead"} {
		kept = keepUnowned(spec, liveSpec, live, "containers", field) || kept
	}
	if spec["automountServiceAccountToken"] == liveSpec["automountServiceAccountToken"] {
		kept = keepTokenVolume(spec, liveSpec, live) || kept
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

// keepUnowned copies a field the manifest leaves out when field ownership shows
// the cluster set it. Kubernetes records ownership before admission sets
// defaults. required is a field every create sends, which shows the history is
// complete. A storage class can also be assigned after create, so it counts as
// requested only when its owner set it at create.
func keepUnowned(spec, liveSpec map[string]any, live *unstructured.Unstructured, required, field string) bool {
	if spec[field] != nil || liveSpec[field] == nil || liveSpec[field] == "" {
		return false
	}
	return clusterSet(live, required, field, "") && keepMissing(spec, liveSpec, field)
}

// clusterSet reports whether field ownership shows the cluster set a spec field,
// or the entry of that name in a list field when name is given.
func clusterSet(live *unstructured.Unstructured, required, field, name string) bool {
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
		value, owned := fields.Spec["f:"+field]
		if owned && name != "" {
			var items map[string]json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return false
			}
			_, owned = items[`k:{"name":"`+name+`"}`]
		}
		_, atCreate := fields.Spec["f:"+required]
		if owned && (atCreate || field != "storageClassName") {
			return false
		}
		// Ownership of only metadata or controller fields cannot tell us what
		// was originally requested.
		hasSpecHistory = hasSpecHistory || atCreate
	}
	return hasSpecHistory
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

// keepTokenVolume copies the service account token volume and its mounts. A
// volume the design declared under the same prefix is owned, so it is not copied.
func keepTokenVolume(spec, liveSpec map[string]any, live *unstructured.Unstructured) bool {
	kept := false
	for _, volume := range objects(liveSpec, "volumes") {
		name, _ := volume["name"].(string)
		if !strings.HasPrefix(name, tokenVolumePrefix) || find(objects(spec, "volumes"), "name", name) != nil ||
			!clusterSet(live, "containers", "volumes", name) {
			continue
		}
		appendTo(spec, "volumes", volume)
		kept = true
		for _, field := range []string{"containers", "initContainers"} {
			for _, container := range objects(spec, field) {
				liveContainer := find(objects(liveSpec, field), "name", container["name"])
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
