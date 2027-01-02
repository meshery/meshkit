package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestApplyManifestSSARefreshesDiscoveryAfterCRD(t *testing.T) {
	t.Run("partial SSA uses returned CRD identity", func(t *testing.T) { testSSARefreshAfterCRD(t, false, true, "") })
	t.Run("delayed discovery", func(t *testing.T) { testSSARefreshAfterCRD(t, false, false, "") })
	t.Run("canceled discovery", func(t *testing.T) { testSSARefreshAfterCRD(t, true, false, "") })
	t.Run("multiple versions", func(t *testing.T) { testSSARefreshAfterCRD(t, false, false, "versions") })
	for _, mode := range []string{"deadline", "deadline with later document", "partial forbidden", "deadline partial", "partial transient", "unrelated", "deadline interrupted partial", "canceled interrupted partial"} {
		t.Run(mode, func(t *testing.T) { testSSARefreshAfterCRD(t, false, false, mode) })
	}
}

func testSSARefreshAfterCRD(t *testing.T, cancelDiscovery bool, partial bool, mode string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if strings.HasPrefix(mode, "deadline") || mode == "partial forbidden" {
		var deadlineCancel context.CancelFunc
		ctx, deadlineCancel = context.WithTimeout(ctx, 500*time.Millisecond)
		defer deadlineCancel()
	}
	var (
		apisCalls     atomic.Int64
		crdPatches    atomic.Int64
		widgetPatches atomic.Int64
		partialFailed atomic.Bool
		blockedRetry  atomic.Bool
		crdCreated    atomic.Bool
		widgetCreated atomic.Bool
	)

	discovery := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("writing fake discovery response: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "namespaces", Kind: "Namespace"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			if strings.Contains(mode, "interrupted") && partialFailed.Load() {
				blockedRetry.Store(true)
				if strings.HasPrefix(mode, "canceled") {
					cancel()
				}
				<-r.Context().Done()
				return
			}
			apisCalls.Add(1)
			if strings.HasPrefix(mode, "deadline") && mode != "deadline partial" && !strings.Contains(mode, "interrupted") && crdCreated.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"discovery temporarily unavailable","reason":"ServiceUnavailable","code":503}`))
				return
			}
			if cancelDiscovery && crdCreated.Load() {
				cancel()
			}
			groups := []metav1.APIGroup{
				{
					Name: "apiextensions.k8s.io",
					Versions: []metav1.GroupVersionForDiscovery{
						{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"},
					},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"},
				},
			}
			// CRD acceptance precedes its appearance in discovery.
			if crdCreated.Load() && apisCalls.Load() >= 4 {
				groups = append(groups, metav1.APIGroup{
					Name: "example.com",
					Versions: []metav1.GroupVersionForDiscovery{
						{GroupVersion: "example.com/v1", Version: "v1"},
					},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v1", Version: "v1"},
				})
			}
			if mode == "versions" && widgetCreated.Load() && len(groups) == 2 {
				groups[1].Versions = append(groups[1].Versions, metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v2", Version: "v2"})
			}
			if mode == "unrelated" {
				groups = append(groups, metav1.APIGroup{Name: "broken.example.com", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "broken.example.com/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "broken.example.com/v1", Version: "v1"}})
			}
			discovery(w, &metav1.APIGroupList{Groups: groups})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apiextensions.k8s.io/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "apiextensions.k8s.io/v1",
				APIResources: []metav1.APIResource{
					{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition", Namespaced: false},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/broken.example.com/v1":
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodGet && (r.URL.Path == "/apis/example.com/v1" || r.URL.Path == "/apis/example.com/v2") && crdCreated.Load():
			if strings.Contains(mode, "interrupted") || mode == "partial forbidden" || mode == "deadline partial" || (mode == "partial transient" && apisCalls.Load() == 4) {
				code, reason := http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable
				if mode == "partial forbidden" {
					code, reason = http.StatusForbidden, metav1.StatusReasonForbidden
				}
				partialFailed.Store(true)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				discovery(w, &metav1.Status{Status: "Failure", Reason: reason, Code: int32(code), Message: "resource discovery failed"})
				return
			}
			discovery(w, &metav1.APIResourceList{
				GroupVersion: strings.TrimPrefix(r.URL.Path, "/apis/"),
				APIResources: []metav1.APIResource{
					{Name: "widgets", Kind: "Widget", Namespaced: true},
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com":
			crdPatches.Add(1)
			crdCreated.Store(true)
			if r.URL.Query().Get("fieldManager") != "meshkit" {
				t.Error("missing field manager")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[{"name":"v1","served":true,"storage":true},{"name":"v2","served":true,"storage":false}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
		case r.Method == http.MethodPatch && (r.URL.Path == "/apis/example.com/v1/namespaces/demo/widgets/my-widget" || r.URL.Path == "/apis/example.com/v2/namespaces/demo/widgets/my-widget"):
			widgetPatches.Add(1)
			widgetCreated.Store(true)
			if !crdCreated.Load() {
				t.Error("custom resource applied before CRD")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"my-widget","namespace":"demo"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL, QPS: -1}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		t.Fatalf("building clientset: %v", err)
	}
	client := &Client{KubeClient: kubeClient, RestConfig: restConfig}

	manifest := strings.Join([]string{
		"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names:\n    kind: Widget\n  versions:\n  - name: v1\n    served: true\n    storage: true\n  - name: v2\n    served: true\n    storage: false\n",
		"apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: my-widget\n  namespace: demo\n",
	}, "---\n")

	if partial {
		manifest = strings.Replace(manifest, "spec:\n  group: example.com\n  names:\n    kind: Widget\n  versions:\n  - name: v1\n    served: true\n    storage: true\n  - name: v2\n    served: true\n    storage: false\n", "", 1)
	}
	if mode == "versions" || mode == "deadline with later document" {
		manifest += "---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: my-widget\n  namespace: demo\n"
	}
	err = client.ApplyManifestContext(ctx, []byte(manifest), ApplyOptions{ServerSideApply: true, IgnoreErrors: strings.HasPrefix(mode, "deadline")})
	if strings.Contains(mode, "interrupted") {
		var status apierrors.APIStatus
		if !partialFailed.Load() || !blockedRetry.Load() || crdPatches.Load() != 1 || widgetPatches.Load() != 0 {
			t.Fatal("fixture did not reach interrupted discovery after CRD write")
		}
		if !errors.Is(err, ctx.Err()) || ctx.Err() == nil || !errors.As(err, &status) || status.Status().Code != http.StatusServiceUnavailable {
			t.Fatalf("expected caller cancellation and original 503, got %v", err)
		}
		return
	}
	if strings.HasPrefix(mode, "deadline") {
		var status apierrors.APIStatus
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &status) || status.Status().Code != http.StatusServiceUnavailable {
			t.Fatalf("expected deadline and discovery diagnostic, got %v", err)
		}
		if widgetPatches.Load() != 0 {
			t.Fatal("resource written after discovery deadline")
		}
		return
	}
	if mode == "partial forbidden" {
		if !apierrors.IsForbidden(err) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected prompt forbidden, got %v", err)
		}
		if widgetPatches.Load() != 0 {
			t.Fatal("resource written after forbidden discovery")
		}
		return
	}
	if cancelDiscovery {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ApplyManifestContext() = %v, want context.Canceled", err)
		}
		if widgetPatches.Load() != 0 {
			t.Fatal("custom resource written after cancellation")
		}
		return
	}
	if err != nil {
		t.Fatalf("ApplyManifest() = %v, want nil", err)
	}
	if !crdCreated.Load() || !widgetCreated.Load() {
		t.Fatalf("expected both CRD (%v) and Widget CR (%v) to be created", crdCreated.Load(), widgetCreated.Load())
	}
	wantWidgets, wantDiscovery := int64(1), int64(4)
	if mode == "versions" {
		wantWidgets, wantDiscovery = 2, 5
	}
	if crdPatches.Load() != 1 || widgetPatches.Load() != wantWidgets {
		t.Fatalf("patch counts CRD=%d CR=%d", crdPatches.Load(), widgetPatches.Load())
	}
	if got := apisCalls.Load(); mode != "unrelated" && mode != "partial transient" && got != wantDiscovery {
		t.Fatalf("GET /apis = %d, want %d", got, wantDiscovery)
	}
}
