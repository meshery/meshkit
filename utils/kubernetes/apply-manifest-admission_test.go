package kubernetes

import (
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKeepAdmissionFields(t *testing.T) {
	decode := func(t *testing.T, raw string) *unstructured.Unstructured {
		t.Helper()
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		return obj
	}
	pod := func(rest string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"p"},"spec":` + rest + `}`
	}
	claim := func(rest string) string {
		return `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"p"},"spec":` + rest + `}`
	}
	bare := `{"containers":[{"name":"c","image":"i"}]}`
	token := `{"name":"kube-api-access-x","projected":{}}`
	mount := `{"name":"kube-api-access-x","mountPath":"/var/run/secrets/kubernetes.io/serviceaccount"}`
	managed := func(kind, spec string, ownership ...string) string {
		entries := make([]string, 0, len(ownership)/2)
		for i := 0; i < len(ownership); i += 2 {
			entries = append(entries, `{"apiVersion":"v1","manager":"`+ownership[i]+`","operation":"Update","fieldsType":"FieldsV1","fieldsV1":`+ownership[i+1]+`}`)
		}
		return `{"apiVersion":"v1","kind":"` + kind + `","metadata":{"name":"p","managedFields":[` + strings.Join(entries, ",") + `]},"spec":` + spec + `}`
	}
	managedClaim := func(spec, fields string) string {
		return managed("PersistentVolumeClaim", spec, "meshkit", fields)
	}
	createdPod := func(spec string) string {
		return managed("Pod", spec, "meshkit", `{"f:spec":{"f:containers":{}}}`)
	}
	admissionClaim := managedClaim(`{"storageClassName":"standard"}`, `{"f:spec":{"f:accessModes":{}}}`)
	admitted := `{"imagePullSecrets":[{"name":"registry"}],"priorityClassName":"everyone","containers":[{"name":"c","image":"i"}]}`
	for _, test := range []struct {
		name, desired, live, want string
	}{
		{
			name:    "pod defaults",
			desired: pod(bare),
			live: createdPod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"priorityClassName":"everyone","volumes":[` + token + `],
				"containers":[{"name":"c","image":"i","volumeMounts":[` + mount + `]}]}`),
			want: pod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"priorityClassName":"everyone","volumes":[` + token + `],
				"containers":[{"name":"c","image":"i","volumeMounts":[` + mount + `]}]}`),
		},
		{
			name:    "what the design used to set is not copied back",
			desired: pod(bare),
			live: managed("Pod", `{"serviceAccountName":"builder","nodeSelector":{"a":"b"},"priorityClassName":"asked-for-it","imagePullSecrets":[{"name":"mine"}],
				"volumes":[{"name":"data","emptyDir":{}}],
				"containers":[{"name":"c","image":"i","env":[{"name":"A","value":"1"}],"resources":{"limits":{"cpu":"1"}},"volumeMounts":[{"name":"data","mountPath":"/data"}]}]}`,
				"meshkit", `{"f:spec":{"f:containers":{},"f:imagePullSecrets":{},"f:priorityClassName":{}}}`),
			want: pod(bare),
		},
		{
			name:    "pod without field history goes to Kubernetes for validation",
			desired: pod(bare),
			live:    pod(admitted),
			want:    pod(bare),
		},
		{
			name:    "pod with only metadata history goes to Kubernetes for validation",
			desired: pod(bare),
			live:    managed("Pod", admitted, "meshkit", `{"f:metadata":{"f:labels":{}}}`),
			want:    pod(bare),
		},
		{
			name:    "pod fields owned by the controller manager were requested",
			desired: pod(bare),
			live:    managed("Pod", admitted, "kube-controller-manager", `{"f:spec":{"f:containers":{},"f:imagePullSecrets":{},"f:priorityClassName":{}}}`),
			want:    pod(bare),
		},
		{
			name:    "unmounted volume the design declared under the token prefix is not copied back",
			desired: pod(bare),
			live: managed("Pod", `{"volumes":[{"name":"kube-api-access-x","emptyDir":{}}],"containers":[{"name":"c","image":"i"}]}`,
				"meshkit", `{"f:spec":{"f:containers":{},"f:volumes":{".":{},"k:{\"name\":\"kube-api-access-x\"}":{".":{},"f:name":{},"f:emptyDir":{}}}}}`),
			want: pod(bare),
		},
		{
			name:    "runtime class overhead and init container token mount",
			desired: pod(`{"initContainers":[{"name":"s","image":"i"}],"containers":[{"name":"c","image":"i"}]}`),
			live: createdPod(`{"overhead":{"cpu":"1"},"volumes":[` + token + `],"initContainers":[{"name":"s","image":"i","volumeMounts":[` + mount + `]}],
				"containers":[{"name":"c","image":"i"}]}`),
			want: pod(`{"overhead":{"cpu":"1"},"volumes":[` + token + `],"initContainers":[{"name":"s","image":"i","volumeMounts":[` + mount + `]}],
				"containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "overhead the design set is not copied back",
			desired: pod(bare),
			live: managed("Pod", `{"overhead":{"cpu":"1"},"containers":[{"name":"c","image":"i"}]}`,
				"meshkit", `{"f:spec":{"f:containers":{},"f:overhead":{}}}`),
			want: pod(bare),
		},
		{
			name:    "deprecated service account field is left to the design",
			desired: pod(`{"serviceAccount":"default","containers":[{"name":"c","image":"i"}]}`),
			live:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"serviceAccount":"default","containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "turning the token off still reaches the API server",
			desired: pod(`{"automountServiceAccountToken":false,"containers":[{"name":"c","image":"i"}]}`),
			live:    createdPod(`{"volumes":[` + token + `],"containers":[{"name":"c","image":"i","volumeMounts":[` + mount + `]}]}`),
			want:    pod(`{"automountServiceAccountToken":false,"containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "claim without a class keeps the admission default without a class lookup",
			desired: claim(`{}`),
			live:    admissionClaim,
			want:    claim(`{"storageClassName":"standard"}`),
		},
		{
			name:    "claim with a null class",
			desired: claim(`{"storageClassName":null}`),
			live:    admissionClaim,
			want:    claim(`{"storageClassName":"standard"}`),
		},
		{
			name:    "empty deprecated service account",
			desired: pod(`{"serviceAccount":"","containers":[{"name":"c","image":"i"}]}`),
			live:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "empty service account name",
			desired: pod(`{"serviceAccountName":"","containers":[{"name":"c","image":"i"}]}`),
			live:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "empty priority class name",
			desired: pod(`{"priorityClassName":"","containers":[{"name":"c","image":"i"}]}`),
			live:    createdPod(`{"priorityClassName":"everyone","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"priorityClassName":"everyone","containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "empty pull secrets",
			desired: pod(`{"imagePullSecrets":[],"containers":[{"name":"c","image":"i"}]}`),
			live:    createdPod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "claim without field history goes to Kubernetes for validation",
			desired: claim(`{}`),
			live:    claim(`{"storageClassName":"standard"}`),
			want:    claim(`{}`),
		},
		{
			name:    "claim with only metadata history goes to Kubernetes for validation",
			desired: claim(`{}`),
			live:    managedClaim(`{"storageClassName":"standard"}`, `{"f:metadata":{"f:labels":{}}}`),
			want:    claim(`{}`),
		},
		{
			name:    "claim whose explicitly set default class was removed",
			desired: claim(`{}`),
			live:    managedClaim(`{"storageClassName":"standard"}`, `{"f:spec":{"f:accessModes":{},"f:storageClassName":{}}}`),
			want:    claim(`{}`),
		},
		{
			name:    "claim whose class the volume controller assigned retroactively",
			desired: claim(`{}`),
			live: managed("PersistentVolumeClaim", `{"storageClassName":"standard"}`,
				"meshkit", `{"f:spec":{"f:accessModes":{}}}`,
				"kube-controller-manager", `{"f:spec":{"f:storageClassName":{}}}`),
			want: claim(`{"storageClassName":"standard"}`),
		},
		{
			name:    "claim whose class the k3s controller manager assigned retroactively",
			desired: claim(`{}`),
			live: managed("PersistentVolumeClaim", `{"storageClassName":"standard"}`,
				"meshkit", `{"f:spec":{"f:accessModes":{}}}`,
				"k3s", `{"f:spec":{"f:storageClassName":{}}}`),
			want: claim(`{"storageClassName":"standard"}`),
		},
		{
			name:    "claim whose class was set at create by a controller manager",
			desired: claim(`{}`),
			live:    managed("PersistentVolumeClaim", `{"storageClassName":"standard"}`, "k3s", `{"f:spec":{"f:accessModes":{},"f:storageClassName":{}}}`),
			want:    claim(`{}`),
		},
		{
			name:    "claim with an empty class",
			desired: claim(`{"storageClassName":""}`),
			live:    admissionClaim,
			want:    claim(`{"storageClassName":""}`),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			desired, live := decode(t, test.desired), decode(t, test.live)
			kept := keepAdmissionFields(desired, live)
			if want := decode(t, test.want); !reflect.DeepEqual(desired.Object, want.Object) {
				t.Errorf("got %v, want %v", desired.Object, want.Object)
			}
			if changed := test.want != test.desired; kept != changed {
				t.Errorf("kept = %v, want %v", kept, changed)
			}
		})
	}

	t.Run("limit range on an init container", func(t *testing.T) {
		live := decode(t, pod(`{"initContainers":[{"name":"s","resources":{"limits":{"cpu":"1","memory":"1Gi"}}}],"containers":[{"name":"c"}]}`))
		live.SetAnnotations(map[string]string{limitRangeAnnotation: "LimitRanger plugin set: cpu, memory limit for init container s"})
		desired := decode(t, pod(`{"initContainers":[{"name":"s"}],"containers":[{"name":"c"}]}`))
		if !keepAdmissionFields(desired, live) {
			t.Fatal("nothing kept")
		}
		want := decode(t, pod(`{"initContainers":[{"name":"s","resources":{"limits":{"cpu":"1","memory":"1Gi"}}}],"containers":[{"name":"c"}]}`))
		if !reflect.DeepEqual(desired.Object["spec"], want.Object["spec"]) {
			t.Errorf("got %v, want %v", desired.Object["spec"], want.Object["spec"])
		}
	})

	for name, container := range map[string]string{
		"null resources": `{"name":"c","resources":null}`,
		"null requests":  `{"name":"c","resources":{"requests":null}}`,
		"null value":     `{"name":"c","resources":{"requests":{"cpu":null}}}`,
	} {
		t.Run("limit range with "+name, func(t *testing.T) {
			live := decode(t, pod(`{"containers":[{"name":"c","resources":{"requests":{"cpu":"1"}}}]}`))
			live.SetAnnotations(map[string]string{limitRangeAnnotation: "LimitRanger plugin set: cpu request for container c"})
			desired := decode(t, pod(`{"containers":[`+container+`]}`))
			if !keepAdmissionFields(desired, live) {
				t.Fatal("nothing kept")
			}
			if !reflect.DeepEqual(desired.Object["spec"], live.Object["spec"]) {
				t.Errorf("got %v, want %v", desired.Object["spec"], live.Object["spec"])
			}
		})
	}

	t.Run("limit range", func(t *testing.T) {
		live := decode(t, pod(`{"containers":[{"name":"c","resources":{"requests":{"cpu":"1","memory":"1Gi"}}},{"name":"d","resources":{"limits":{"cpu":"2"}}}]}`))
		added := "LimitRanger plugin set: memory request for container c"
		live.SetAnnotations(map[string]string{limitRangeAnnotation: added})
		// c set its own cpu request, which the design now drops, as does d with its limit.
		desired := decode(t, pod(`{"containers":[{"name":"c"},{"name":"d"}]}`))
		if !keepAdmissionFields(desired, live) {
			t.Fatal("nothing kept")
		}
		want := decode(t, pod(`{"containers":[{"name":"c","resources":{"requests":{"memory":"1Gi"}}},{"name":"d"}]}`))
		want.SetAnnotations(map[string]string{limitRangeAnnotation: added})
		if !reflect.DeepEqual(desired.Object, want.Object) {
			t.Errorf("got %v, want %v", desired.Object, want.Object)
		}
	})
}
