package kubernetes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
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

// Deleting a resource must not create its namespace: an undeploy after the
// namespace was removed would leave an empty namespace behind. Applying one
// still has to, because the API server refuses resources in a missing namespace.
func TestApplyManifestCreatesTheNamespaceOnlyWhenApplying(t *testing.T) {
	const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: %s\n"

	tests := map[string]struct {
		manifestNS    string
		namespaces    []string // in the cluster beforehand
		options       ApplyOptions
		wantCreated   []string
		wantConfigMap string // the ConfigMap request that must be made
	}{
		"delete from a missing namespace": {
			manifestNS:    "team-a",
			options:       ApplyOptions{Delete: true},
			wantConfigMap: "DELETE /api/v1/namespaces/team-a/configmaps/settings",
		},
		"delete from a missing namespace set in the options": {
			manifestNS:    "team-a",
			options:       ApplyOptions{Delete: true, Namespace: "team-b"},
			wantConfigMap: "DELETE /api/v1/namespaces/team-b/configmaps/settings",
		},
		"delete with a single-character namespace override": {
			manifestNS:    "default",
			namespaces:    []string{"default", "a"},
			options:       ApplyOptions{Delete: true, Namespace: "a"},
			wantConfigMap: "DELETE /api/v1/namespaces/a/configmaps/settings",
		},
		"delete using a single-character manifest namespace": {
			manifestNS:    "a",
			namespaces:    []string{"a"},
			options:       ApplyOptions{Delete: true},
			wantConfigMap: "DELETE /api/v1/namespaces/a/configmaps/settings",
		},
		"delete from an existing namespace": {
			manifestNS:    "team-a",
			namespaces:    []string{"team-a"},
			options:       ApplyOptions{Delete: true},
			wantConfigMap: "DELETE /api/v1/namespaces/team-a/configmaps/settings",
		},
		"apply to a missing namespace": {
			manifestNS:    "team-a",
			wantCreated:   []string{"team-a"},
			wantConfigMap: "POST /api/v1/namespaces/team-a/configmaps",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var created, configMapRequests []string

			mux := http.NewServeMux()
			reply := func(w http.ResponseWriter, code int, body interface{}) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Errorf("failed to reply: %v", err)
				}
			}
			notFound := metav1.Status{
				TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
				Status:   metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound,
			}
			mux.HandleFunc("GET /api", func(w http.ResponseWriter, _ *http.Request) {
				reply(w, http.StatusOK, metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
			})
			mux.HandleFunc("GET /apis", func(w http.ResponseWriter, _ *http.Request) {
				reply(w, http.StatusOK, metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}})
			})
			mux.HandleFunc("GET /api/v1", func(w http.ResponseWriter, _ *http.Request) {
				reply(w, http.StatusOK, metav1.APIResourceList{
					TypeMeta:     metav1.TypeMeta{Kind: "APIResourceList"},
					GroupVersion: "v1",
					APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: metav1.Verbs{"create", "delete"}}},
				})
			})
			mux.HandleFunc("POST /api/v1/namespaces", func(w http.ResponseWriter, r *http.Request) {
				var namespace corev1.Namespace
				if err := json.NewDecoder(r.Body).Decode(&namespace); err != nil {
					t.Errorf("the namespace cannot be read: %v", err)
				}
				if slices.Contains(tt.namespaces, namespace.Name) {
					reply(w, http.StatusConflict, metav1.Status{
						TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
						Status:   metav1.StatusFailure, Reason: metav1.StatusReasonAlreadyExists, Code: http.StatusConflict,
					})
					return
				}
				created = append(created, namespace.Name)
				reply(w, http.StatusCreated, namespace)
			})
			configMaps := func(w http.ResponseWriter, r *http.Request) {
				configMapRequests = append(configMapRequests, r.Method+" "+r.URL.Path)
				namespace := r.PathValue("namespace")
				if !slices.Contains(tt.namespaces, namespace) && !slices.Contains(created, namespace) {
					reply(w, http.StatusNotFound, notFound)
					return
				}
				reply(w, http.StatusOK, corev1.ConfigMap{TypeMeta: metav1.TypeMeta{Kind: "ConfigMap", APIVersion: "v1"}})
			}
			mux.HandleFunc("POST /api/v1/namespaces/{namespace}/configmaps", configMaps)
			mux.HandleFunc("DELETE /api/v1/namespaces/{namespace}/configmaps/settings", configMaps)
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)

			// JSON only, so that the server can read the namespace the client sends.
			config := rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
			clientset, err := kubernetes.NewForConfig(&config)
			if err != nil {
				t.Fatalf("failed to build a client: %v", err)
			}

			client := &Client{RestConfig: config, KubeClient: clientset}
			manifest := fmt.Appendf(nil, configMap, tt.manifestNS)
			if err := client.ApplyManifest(manifest, tt.options); err != nil {
				t.Errorf("ApplyManifest() = %v, want nil", err)
			}

			if !slices.Equal(created, tt.wantCreated) {
				t.Errorf("created namespaces %q, want %q", created, tt.wantCreated)
			}
			if want := []string{tt.wantConfigMap}; !slices.Equal(configMapRequests, want) {
				t.Errorf("got ConfigMap requests %q, want %q", configMapRequests, want)
			}
		})
	}
}
