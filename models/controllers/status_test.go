package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	mesherykube "github.com/meshery/meshkit/utils/kubernetes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func newTestMeshsyncServer(t *testing.T, podsStatus int, podsBody any) *mesherykube.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/meshery.io/v1alpha1/namespaces/meshery/meshsyncs/meshery-meshsync":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "meshery.io/v1alpha1",
				"kind":       "MeshSync",
				"metadata": map[string]any{
					"name":      "meshery-meshsync",
					"namespace": "meshery",
				},
			})
		case "/api/v1/namespaces/meshery/pods":
			w.WriteHeader(podsStatus)
			_ = json.NewEncoder(w).Encode(podsBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := rest.Config{Host: srv.URL}
	clientset, err := kubernetes.NewForConfig(&cfg)
	if err != nil {
		t.Fatalf("creating kubernetes clientset: %v", err)
	}
	return &mesherykube.Client{
		RestConfig: cfg,
		KubeClient: clientset,
	}
}

func TestMeshsyncGetStatus(t *testing.T) {
	t.Run("nil_kclient", func(t *testing.T) {
		ms := &meshsync{name: "MeshSync", status: Enabled}
		if got := ms.GetStatus(); got != Unknown {
			t.Fatalf("GetStatus() = %v, want %v", got, Unknown)
		}
	})

	t.Run("invalid_rest_config", func(t *testing.T) {
		// Invalid Host makes opClient.New fail inside rest.RESTClientFor.
		ms := &meshsync{
			name:   "MeshSync",
			status: Enabled,
			kclient: &mesherykube.Client{
				RestConfig: rest.Config{
					Host: "://bad-host",
				},
			},
		}
		if got := ms.GetStatus(); got != Unknown {
			t.Fatalf("GetStatus() = %v, want %v", got, Unknown)
		}
	})

	t.Run("pods_not_found_keeps_enabled", func(t *testing.T) {
		kclient := newTestMeshsyncServer(t, http.StatusNotFound, &metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure,
			Reason:   metav1.StatusReasonNotFound,
			Code:     http.StatusNotFound,
			Message:  "pods not found",
		})
		ms := &meshsync{name: "MeshSync", status: Unknown, kclient: kclient}
		if got := ms.GetStatus(); got != Enabled {
			t.Fatalf("GetStatus() = %v, want %v", got, Enabled)
		}
		if ms.status != Enabled {
			t.Fatalf("ms.status = %v, want %v", ms.status, Enabled)
		}
	})

	t.Run("pods_server_error_returns_unknown", func(t *testing.T) {
		kclient := newTestMeshsyncServer(t, http.StatusInternalServerError, &metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure,
			Reason:   metav1.StatusReasonInternalError,
			Code:     http.StatusInternalServerError,
			Message:  "internal error",
		})
		ms := &meshsync{name: "MeshSync", status: Unknown, kclient: kclient}
		if got := ms.GetStatus(); got != Unknown {
			t.Fatalf("GetStatus() = %v, want %v", got, Unknown)
		}
		if ms.status != Unknown {
			t.Fatalf("ms.status = %v, want %v", ms.status, Unknown)
		}
	})

	t.Run("pods_empty_list_keeps_enabled", func(t *testing.T) {
		kclient := newTestMeshsyncServer(t, http.StatusOK, map[string]any{
			"apiVersion": "v1",
			"kind":       "PodList",
			"items":      []any{},
		})
		ms := &meshsync{name: "MeshSync", status: Unknown, kclient: kclient}
		if got := ms.GetStatus(); got != Enabled {
			t.Fatalf("GetStatus() = %v, want %v", got, Enabled)
		}
		if ms.status != Enabled {
			t.Fatalf("ms.status = %v, want %v", ms.status, Enabled)
		}
	})
}

func TestMesheryOperatorGetStatusAndRace(t *testing.T) {
	newDeployment := func(ready bool) *unstructured.Unstructured {
		available := int64(0)
		updated := int64(0)
		if ready {
			available = 1
			updated = 1
		}
		return &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata": map[string]any{
					"name":       "meshery-operator",
					"namespace":  "meshery",
					"generation": int64(1),
				},
				"spec": map[string]any{
					"replicas": int64(1),
				},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"replicas":           int64(1),
					"updatedReplicas":    updated,
					"availableReplicas":  available,
				},
			},
		}
	}

	scheme := runtime.NewScheme()

	t.Run("undeployed_short_circuits", func(t *testing.T) {
		mo := &mesheryOperator{
			name:   "MesheryOperator",
			status: Undeployed,
			client: &mesherykube.Client{
				DynamicKubeClient: dynamicfake.NewSimpleDynamicClient(scheme),
			},
		}
		if got := mo.GetStatus(); got != Undeployed {
			t.Fatalf("GetStatus() = %v, want %v", got, Undeployed)
		}
	})

	t.Run("not_found_sets_not_deployed", func(t *testing.T) {
		mo := &mesheryOperator{
			name:   "MesheryOperator",
			status: Unknown,
			client: &mesherykube.Client{
				DynamicKubeClient: dynamicfake.NewSimpleDynamicClient(scheme),
			},
		}
		if got := mo.GetStatus(); got != NotDeployed {
			t.Fatalf("GetStatus() = %v, want %v", got, NotDeployed)
		}
		if got := mo.readStatus(); got != NotDeployed {
			t.Fatalf("readStatus() = %v, want %v", got, NotDeployed)
		}
	})

	t.Run("deploying_updates_saved_status", func(t *testing.T) {
		mo := &mesheryOperator{
			name:   "MesheryOperator",
			status: Unknown,
			client: &mesherykube.Client{
				DynamicKubeClient: dynamicfake.NewSimpleDynamicClient(scheme, newDeployment(false)),
			},
		}
		if got := mo.GetStatus(); got != Deploying {
			t.Fatalf("GetStatus() = %v, want %v", got, Deploying)
		}
		if got := mo.readStatus(); got != Deploying {
			t.Fatalf("readStatus() = %v, want %v", got, Deploying)
		}
	})

	t.Run("deployed_updates_saved_status", func(t *testing.T) {
		mo := &mesheryOperator{
			name:   "MesheryOperator",
			status: Unknown,
			client: &mesherykube.Client{
				DynamicKubeClient: dynamicfake.NewSimpleDynamicClient(scheme, newDeployment(true)),
			},
		}
		if got := mo.GetStatus(); got != Deployed {
			t.Fatalf("GetStatus() = %v, want %v", got, Deployed)
		}
		if got := mo.readStatus(); got != Deployed {
			t.Fatalf("readStatus() = %v, want %v", got, Deployed)
		}
	})

	t.Run("concurrent_get_and_set_no_race", func(t *testing.T) {
		mo := &mesheryOperator{
			name:   "MesheryOperator",
			status: Unknown,
			client: &mesherykube.Client{
				DynamicKubeClient: dynamicfake.NewSimpleDynamicClient(scheme, newDeployment(true)),
			},
		}

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				for range 50 {
					_ = mo.GetStatus()
				}
			}()
			go func() {
				defer wg.Done()
				for i := range 50 {
					if i%2 == 0 {
						mo.setStatus(Undeployed)
					} else {
						mo.setStatus(Unknown)
					}
				}
			}()
		}
		wg.Wait()
	})
}
