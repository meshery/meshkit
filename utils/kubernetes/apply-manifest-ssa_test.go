package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestApplyManifestSSAPatch(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "force"}[force], func(t *testing.T) {
			patches := 0
			namespaces := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true}}})
				case "/api/v1/namespaces":
					namespaces++
					if r.URL.Query().Get("dryRun") != "All" {
						t.Error("namespace must be dry-run")
					}
					w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
				case "/api/v1/namespaces/demo/configmaps/second":
					patches++
					if r.Method != "PATCH" || r.Header.Get("Content-Type") != "application/apply-patch+yaml" {
						t.Errorf("unexpected request %s %s", r.Method, r.Header.Get("Content-Type"))
					}
					if r.URL.Query().Get("fieldManager") != "meshkit" || r.URL.Query().Get("dryRun") != "All" {
						t.Error(r.URL.RawQuery)
					}
					if (r.URL.Query().Get("force") == "true") != force {
						t.Error("incorrect force")
					}
					w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"second"}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			cfg := rest.Config{Host: s.URL}
			cs, _ := kubernetes.NewForConfig(&cfg)
			c := &Client{RestConfig: cfg, KubeClient: cs}
			if err := c.ApplyManifestContext(context.Background(), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: second\n  namespace: demo\n"), ApplyOptions{ServerSideApply: true, DryRun: true, ForceConflicts: force}); err != nil {
				t.Fatal(err)
			}
			if patches != 1 || namespaces != 1 {
				t.Fatalf("patches %d namespaces %d", patches, namespaces)
			}
		})
	}
}

func TestApplyManifestContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := new(Client).ApplyManifestContext(ctx, []byte(namespaceDoc), ApplyOptions{IgnoreErrors: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
