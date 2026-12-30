package kubernetes

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/rest"
)

func TestCreateObjectPreservesBindingOnReplace(t *testing.T) {
	for _, kind := range []struct {
		kind, resource, field string
	}{
		{"Pod", "pods", "nodeName"},
		{"PersistentVolumeClaim", "persistentvolumeclaims", "volumeName"},
	} {
		for _, test := range []struct {
			name, desired, live, sent string
			keepsMarkers              bool
			designMarker              string
			group                     string
			forbidLookup              bool
			null, empty               bool
		}{
			{name: "preserve live binding", live: "existing", sent: "existing", keepsMarkers: true},
			{name: "keep explicit matching binding", desired: "existing", live: "existing", sent: "existing", keepsMarkers: true},
			{name: "keep design annotation value", live: "existing", sent: "existing", keepsMarkers: true, designMarker: "from-design"},
			{name: "keep design annotation value with matching binding", desired: "existing", live: "existing", sent: "existing", keepsMarkers: true, designMarker: "from-design"},
			{name: "preserve live binding over null", null: true, live: "existing", sent: "existing", keepsMarkers: true},
			{name: "keep explicit empty binding", empty: true, live: "existing"},
			{name: "keep explicit binding", desired: "different", live: "existing", sent: "different"},
			{name: "leave unbound resource unbound"},
			{name: "leave custom resource binding alone", group: "example.com", live: "existing"},
			{name: "replace when binding lookup is forbidden", live: "existing", forbidLookup: true},
		} {
			t.Run(kind.kind+"/"+test.name, func(t *testing.T) {
				gv := schema.GroupVersion{Group: test.group, Version: "v1"}
				gvr := gv.WithResource(kind.resource)
				apiPath := "/api/" + gv.String()
				if test.group != "" {
					apiPath = "/apis/" + gv.String()
				}
				obj := &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": gv.String(),
					"kind":       kind.kind,
					"metadata":   map[string]any{"name": "binding-test"},
					"spec":       map[string]any{},
				}}
				if test.desired != "" {
					if err := unstructured.SetNestedField(obj.Object, test.desired, "spec", kind.field); err != nil {
						t.Fatal(err)
					}
				}
				if test.null {
					obj.Object["spec"].(map[string]any)[kind.field] = nil
				}
				if test.empty {
					obj.Object["spec"].(map[string]any)[kind.field] = ""
				}
				obj.SetAnnotations(map[string]string{"example.com/from-design": "keep"})
				if test.designMarker != "" {
					obj.SetAnnotations(map[string]string{"pv.kubernetes.io/bind-completed": test.designMarker})
				}
				live := obj.DeepCopy()
				live.SetResourceVersion("12")
				unstructured.RemoveNestedField(live.Object, "spec", kind.field)
				if test.live != "" {
					if err := unstructured.SetNestedField(live.Object, test.live, "spec", kind.field); err != nil {
						t.Fatal(err)
					}
				}
				wantAnnotations := obj.GetAnnotations()
				wantVersion := "12"
				if test.forbidLookup {
					wantVersion = ""
				}
				if kind.kind == "PersistentVolumeClaim" && test.live != "" {
					live.SetAnnotations(map[string]string{
						"pv.kubernetes.io/bind-completed":      "yes",
						"pv.kubernetes.io/bound-by-controller": "yes",
						"example.com/from-cluster":             "unrelated",
					})
					if test.keepsMarkers {
						if test.designMarker == "" {
							wantAnnotations["pv.kubernetes.io/bind-completed"] = "yes"
						}
						wantAnnotations["pv.kubernetes.io/bound-by-controller"] = "yes"
					}
				}
				var lookups atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					collection := apiPath + "/namespaces/default/" + kind.resource
					switch {
					case r.Method == http.MethodPost && r.URL.Path == collection:
						w.WriteHeader(http.StatusConflict)
						err := kubeerror.NewAlreadyExists(gvr.GroupResource(), "binding-test")
						if err := json.NewEncoder(w).Encode(err.Status()); err != nil {
							t.Error(err)
						}
					case r.Method == http.MethodGet && r.URL.Path == collection+"/binding-test":
						lookups.Add(1)
						if test.forbidLookup {
							w.WriteHeader(http.StatusForbidden)
							status := kubeerror.NewForbidden(gvr.GroupResource(), "binding-test", nil)
							if err := json.NewEncoder(w).Encode(status.Status()); err != nil {
								t.Error(err)
							}
							return
						}
						if err := json.NewEncoder(w).Encode(live); err != nil {
							t.Error(err)
						}
					case r.Method == http.MethodPut && r.URL.Path == collection+"/binding-test":
						var update unstructured.Unstructured
						if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
							t.Error(err)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						value, _, err := unstructured.NestedString(update.Object, "spec", kind.field)
						if err != nil || value != test.sent || update.GetResourceVersion() != wantVersion {
							t.Errorf("replace sent %s=%q, resourceVersion=%q, err=%v; want %q and resourceVersion %q",
								kind.field, value, update.GetResourceVersion(), err, test.sent, wantVersion)
						}
						if got := update.GetAnnotations(); !maps.Equal(got, wantAnnotations) {
							t.Errorf("replace sent annotations %v; want %v", got, wantAnnotations)
						}
						if err := json.NewEncoder(w).Encode(&update); err != nil {
							t.Error(err)
						}
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer server.Close()
				client, err := newRestClientContext(context.Background(), rest.Config{Host: server.URL}, gv)
				if err != nil {
					t.Fatal(err)
				}
				helper := resource.NewHelper(client, &meta.RESTMapping{Resource: gvr, Scope: meta.RESTScopeNamespace})
				replaced, err := createObject(context.Background(), helper, "default", obj, true)
				if err != nil {
					t.Fatal(err)
				}
				if got := lookups.Load(); !test.forbidLookup && got != 1 {
					t.Errorf("read the resource %d times; want once, so the replace is tied to the version that was read", got)
				}
				result, ok := replaced.(*unstructured.Unstructured)
				if !ok || result.GetResourceVersion() != wantVersion {
					t.Fatalf("createObject returned %v; want the replaced resource at version %q", replaced, wantVersion)
				}
			})
		}
	}
}
