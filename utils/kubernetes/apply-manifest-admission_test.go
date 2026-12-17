package kubernetes

import (
	"encoding/json"
	"errors"
	"reflect"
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
	managedClaim := func(spec, fields string) string {
		return `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"p","managedFields":[{"apiVersion":"v1","manager":"meshkit","operation":"Update","fieldsType":"FieldsV1","fieldsV1":` + fields + `}]}, "spec":` + spec + `}`
	}
	admissionClaim := managedClaim(`{"storageClassName":"standard"}`, `{"f:spec":{"f:accessModes":{}}}`)
	// The Pod lookups see a service account with a pull secret and a default priority class.
	cluster := map[string]string{
		"/api/v1/namespaces/default/serviceaccounts/default":      `{"imagePullSecrets":[{"name":"registry"}]}`,
		"/apis/scheduling.k8s.io/v1/priorityclasses/everyone":     `{"globalDefault":true}`,
		"/apis/scheduling.k8s.io/v1/priorityclasses/asked-for-it": `{}`,
	}
	get := func(path string) (map[string]any, error) {
		raw, ok := cluster[path]
		if !ok {
			return nil, errors.New("forbidden")
		}
		var object map[string]any
		return object, json.Unmarshal([]byte(raw), &object)
	}

	for _, test := range []struct {
		name, desired, live, want string
	}{
		{
			name:    "pod defaults",
			desired: pod(bare),
			live: pod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"priorityClassName":"everyone","volumes":[` + token + `],
				"containers":[{"name":"c","image":"i","volumeMounts":[` + mount + `]}]}`),
			want: pod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"priorityClassName":"everyone","volumes":[` + token + `],
				"containers":[{"name":"c","image":"i","volumeMounts":[` + mount + `]}]}`),
		},
		{
			name:    "what the design used to set is not copied back",
			desired: pod(bare),
			live: pod(`{"serviceAccountName":"builder","nodeSelector":{"a":"b"},"priorityClassName":"asked-for-it","imagePullSecrets":[{"name":"mine"}],
				"volumes":[{"name":"data","emptyDir":{}}],
				"containers":[{"name":"c","image":"i","env":[{"name":"A","value":"1"}],"resources":{"limits":{"cpu":"1"}},"volumeMounts":[{"name":"data","mountPath":"/data"}]}]}`),
			want: pod(bare),
		},
		{
			name:    "sources that cannot be read are not copied",
			desired: pod(bare),
			live:    pod(`{"serviceAccountName":"other","imagePullSecrets":[{"name":"registry"}],"priorityClassName":"hidden","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(bare),
		},
		{
			name:    "runtime class overhead and init container token mount",
			desired: pod(`{"initContainers":[{"name":"s","image":"i"}],"containers":[{"name":"c","image":"i"}]}`),
			live: pod(`{"overhead":{"cpu":"1"},"volumes":[` + token + `],"initContainers":[{"name":"s","image":"i","volumeMounts":[` + mount + `]}],
				"containers":[{"name":"c","image":"i"}]}`),
			want: pod(`{"overhead":{"cpu":"1"},"volumes":[` + token + `],"initContainers":[{"name":"s","image":"i","volumeMounts":[` + mount + `]}],
				"containers":[{"name":"c","image":"i"}]}`),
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
			live:    pod(`{"volumes":[` + token + `],"containers":[{"name":"c","image":"i","volumeMounts":[` + mount + `]}]}`),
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
			name:    "empty service account name",
			desired: pod(`{"serviceAccountName":"","containers":[{"name":"c","image":"i"}]}`),
			live:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"serviceAccountName":"default","containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "empty priority class name",
			desired: pod(`{"priorityClassName":"","containers":[{"name":"c","image":"i"}]}`),
			live:    pod(`{"priorityClassName":"everyone","containers":[{"name":"c","image":"i"}]}`),
			want:    pod(`{"priorityClassName":"everyone","containers":[{"name":"c","image":"i"}]}`),
		},
		{
			name:    "empty pull secrets",
			desired: pod(`{"imagePullSecrets":[],"containers":[{"name":"c","image":"i"}]}`),
			live:    pod(`{"serviceAccountName":"default","imagePullSecrets":[{"name":"registry"}],"containers":[{"name":"c","image":"i"}]}`),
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
			name:    "claim with an empty class",
			desired: claim(`{"storageClassName":""}`),
			live:    admissionClaim,
			want:    claim(`{"storageClassName":""}`),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			desired, live := decode(t, test.desired), decode(t, test.live)
			live.SetNamespace("default")
			kept := keepAdmissionFields(desired, live, get)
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
		if !keepAdmissionFields(desired, live, get) {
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
			if !keepAdmissionFields(desired, live, get) {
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
		if !keepAdmissionFields(desired, live, get) {
			t.Fatal("nothing kept")
		}
		want := decode(t, pod(`{"containers":[{"name":"c","resources":{"requests":{"memory":"1Gi"}}},{"name":"d"}]}`))
		want.SetAnnotations(map[string]string{limitRangeAnnotation: added})
		if !reflect.DeepEqual(desired.Object, want.Object) {
			t.Errorf("got %v, want %v", desired.Object, want.Object)
		}
	})
}
