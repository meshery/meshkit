package kubernetes

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	liveDeployment = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"demo","resourceVersion":"1"},
"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"}},"spec":{"containers":[{"name":"c","image":"nginx:1.25"}]}}}}`
	liveJob = `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"once","namespace":"demo","resourceVersion":"1"},
"spec":{"selector":{"matchLabels":{"batch.kubernetes.io/controller-uid":"u1"}},"template":{"metadata":{"labels":{"batch.kubernetes.io/controller-uid":"u1","controller-uid":"u1","batch.kubernetes.io/job-name":"once","job-name":"once"}},"spec":{"restartPolicy":"Never","containers":[{"name":"c","image":"busybox:1.35"}]}}}}`
)

// newImmutableTestClient serves a Deployment and a Job that already exist. A
// replace is rejected as immutable unless it keeps the live selector and pod
// template, which is what the API server does for these fields.
func newImmutableTestClient(t *testing.T) *Client {
	t.Helper()

	reply := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	discovery := func(w http.ResponseWriter, body any) {
		out, err := json.Marshal(body)
		if err != nil {
			t.Errorf("writing fake discovery response: %v", err)
		}
		reply(w, http.StatusOK, string(out))
	}
	immutableFields := func(body []byte) string {
		var o unstructured.Unstructured
		if err := json.Unmarshal(body, &o.Object); err != nil {
			t.Errorf("reading request body: %v", err)
		}
		selector, _, _ := unstructured.NestedMap(o.Object, "spec", "selector")
		fields := []any{selector}
		if o.GetKind() == "Job" {
			template, _, _ := unstructured.NestedMap(o.Object, "spec", "template")
			fields = append(fields, template)
		}
		out, _ := json.Marshal(fields)
		return string(out)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		live := liveDeployment
		if strings.Contains(r.URL.Path, "/jobs") {
			live = liveJob
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			groups := &metav1.APIGroupList{}
			for _, name := range []string{"apps", "batch"} {
				version := metav1.GroupVersionForDiscovery{GroupVersion: name + "/v1", Version: "v1"}
				groups.Groups = append(groups.Groups, metav1.APIGroup{Name: name, Versions: []metav1.GroupVersionForDiscovery{version}, PreferredVersion: version})
			}
			discovery(w, groups)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			discovery(w, &metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "namespaces", Kind: "Namespace"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1":
			discovery(w, &metav1.APIResourceList{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{{Name: "deployments", Kind: "Deployment", Namespaced: true}}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1":
			discovery(w, &metav1.APIResourceList{GroupVersion: "batch/v1", APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			reply(w, http.StatusCreated, `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`)
		case r.Method == http.MethodPost:
			reply(w, http.StatusConflict, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"AlreadyExists","code":409,"message":"already exists"}`)
		case r.Method == http.MethodGet:
			reply(w, http.StatusOK, live)
		case r.Method == http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("reading request body: %v", err)
			}
			if immutableFields(body) != immutableFields([]byte(live)) {
				reply(w, http.StatusUnprocessableEntity, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Invalid","code":422,"message":"spec.selector: Invalid value: field is immutable"}`)
				return
			}
			reply(w, http.StatusOK, string(body))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		t.Fatalf("building the clientset: %v", err)
	}

	return &Client{KubeClient: kubeClient, RestConfig: restConfig}
}

func TestApplyManifestUpdateOfImmutableFields(t *testing.T) {
	deployment := func(tier string) string {
		return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"demo"},
"spec":{"selector":{"matchLabels":{"app":"` + tier + `"}},"template":{"metadata":{"labels":{"app":"` + tier + `"}},"spec":{"containers":[{"name":"c","image":"nginx:1.26"}]}}}}`
	}
	job := func(image string) string {
		return `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"once","namespace":"demo"},
"spec":{"template":{"spec":{"restartPolicy":"Never","containers":[{"name":"c","image":"` + image + `"}]}}}}`
	}

	tests := []struct {
		name     string
		manifest string
		rejected bool
	}{
		{name: "deployment selector changed", manifest: deployment("other"), rejected: true},
		{name: "job unchanged", manifest: job("busybox:1.35")},
		{name: "job image changed", manifest: job("busybox:1.36"), rejected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newImmutableTestClient(t).ApplyManifest([]byte(tt.manifest), ApplyOptions{Update: true})
			if !tt.rejected {
				if err != nil {
					t.Fatalf("ApplyManifest() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "field is immutable") {
				t.Fatalf("ApplyManifest() = %v, want the immutable field error", err)
			}
		})
	}
}
