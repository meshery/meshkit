package kubernetes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// The API server keeps the pods of a deleted Job unless the request asks for
// their deletion, so a Job removed without a policy goes on running.
func TestApplyManifestDeletesTheDependentsOfAnObject(t *testing.T) {
	var deletes []metav1.DeleteOptions

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(body interface{}) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("failed to reply to %s %s: %v", r.Method, r.URL.Path, err)
			}
		}
		batch := metav1.GroupVersionForDiscovery{GroupVersion: "batch/v1", Version: "v1"}

		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/apis/batch/v1/namespaces/default/jobs/report":
			options := metav1.DeleteOptions{}
			if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
				t.Errorf("the delete request has no readable options: %v", err)
			}
			deletes = append(deletes, options)
			reply(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess})
		case r.URL.Path == "/api":
			reply(metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
		case r.URL.Path == "/api/v1":
			reply(metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList"}, GroupVersion: "v1"})
		case r.URL.Path == "/apis":
			reply(metav1.APIGroupList{
				TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"},
				Groups:   []metav1.APIGroup{{Name: "batch", Versions: []metav1.GroupVersionForDiscovery{batch}, PreferredVersion: batch}},
			})
		case r.URL.Path == "/apis/batch/v1":
			reply(metav1.APIResourceList{
				TypeMeta:     metav1.TypeMeta{Kind: "APIResourceList"},
				GroupVersion: "batch/v1",
				APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true, Verbs: metav1.Verbs{"create", "delete"}}},
			})
		default:
			reply(map[string]interface{}{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]interface{}{"name": "default"}})
		}
	}))
	t.Cleanup(server.Close)

	config := rest.Config{Host: server.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatalf("failed to build a client: %v", err)
	}

	job := "apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: report\n  namespace: default\n"
	client := &Client{RestConfig: config, KubeClient: clientset}
	if err := client.ApplyManifest([]byte(job), ApplyOptions{Delete: true}); err != nil {
		t.Fatalf("ApplyManifest: %v", err)
	}

	if len(deletes) != 1 {
		t.Fatalf("got %d delete requests, want 1", len(deletes))
	}
	if policy := deletes[0].PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationBackground {
		t.Errorf("got the propagation policy %v, want %s", policy, metav1.DeletePropagationBackground)
	}
}
