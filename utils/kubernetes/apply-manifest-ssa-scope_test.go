package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestApplyManifestSSAScope(t *testing.T) {
	tests := []struct {
		name, kind, resource, manifestNamespace, optionNamespace, wantNamespace string
		namespaced                                                              bool
	}{
		{name: "one character manifest namespace", kind: "ConfigMap", resource: "configmaps", manifestNamespace: "x", wantNamespace: "x", namespaced: true},
		{name: "one character override", kind: "ConfigMap", resource: "configmaps", manifestNamespace: "demo", optionNamespace: "x", wantNamespace: "x", namespaced: true},
		{name: "cluster scope removes namespace", kind: "Namespace", resource: "namespaces", manifestNamespace: "demo", optionNamespace: "x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			patches, creates := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case r.Method == http.MethodGet && r.URL.Path == "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{})
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: tt.resource, Kind: tt.kind, Namespaced: tt.namespaced}}})
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
					creates++
					var ns unstructured.Unstructured
					if err := json.NewDecoder(r.Body).Decode(&ns); err != nil {
						t.Error(err)
					}
					if ns.GetName() != tt.wantNamespace {
						t.Errorf("created namespace %q, want %q", ns.GetName(), tt.wantNamespace)
					}
					json.NewEncoder(w).Encode(&ns)
				case r.Method == http.MethodPatch:
					patches++
					path := "/api/v1/" + tt.resource + "/sample"
					if tt.namespaced {
						path = "/api/v1/namespaces/" + tt.wantNamespace + "/" + tt.resource + "/sample"
					}
					if r.URL.Path != path {
						t.Errorf("path %q, want %q", r.URL.Path, path)
					}
					var obj unstructured.Unstructured
					if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
						t.Error(err)
					}
					if obj.GetNamespace() != tt.wantNamespace {
						t.Errorf("body namespace %q, want %q", obj.GetNamespace(), tt.wantNamespace)
					}
					json.NewEncoder(w).Encode(&obj)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			cfg := rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
			cs, err := kubernetes.NewForConfig(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			client := &Client{RestConfig: cfg, KubeClient: cs}
			manifest := []byte(fmt.Sprintf("apiVersion: v1\nkind: %s\nmetadata:\n  name: sample\n  namespace: %s\n", tt.kind, tt.manifestNamespace))
			if err := client.ApplyManifestContext(context.Background(), manifest, ApplyOptions{ServerSideApply: true, Namespace: tt.optionNamespace}); err != nil {
				t.Fatal(err)
			}
			if patches != 1 {
				t.Errorf("patch count %d, want 1", patches)
			}
			wantCreates := 0
			if tt.namespaced {
				wantCreates = 1
			}
			if creates != wantCreates {
				t.Errorf("namespace POST count %d, want %d", creates, wantCreates)
			}
		})
	}
}
