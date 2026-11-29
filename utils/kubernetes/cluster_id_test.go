package kubernetes

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	meshkiterrors "github.com/meshery/meshkit/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestGetClusterID(t *testing.T) {
	t.Run("nil client returns structured error", func(t *testing.T) {
		id, err := GetClusterID(context.Background(), nil)
		if err == nil {
			t.Fatal("expected error for nil client, got nil")
		}
		if id != "" {
			t.Fatalf("expected empty cluster ID, got %q", id)
		}
		var mkErr *meshkiterrors.ErrorV2
		if !stderrors.As(err, &mkErr) {
			t.Fatalf("expected *meshkiterrors.ErrorV2, got %T", err)
		}
	})

	t.Run("typed nil client returns structured error", func(t *testing.T) {
		var client *kubernetes.Clientset
		id, err := GetClusterID(context.Background(), client)
		if err == nil {
			t.Fatal("expected error for typed nil client, got nil")
		}
		if id != "" {
			t.Fatalf("expected empty cluster ID, got %q", id)
		}
		var mkErr *meshkiterrors.ErrorV2
		if !stderrors.As(err, &mkErr) {
			t.Fatalf("expected *meshkiterrors.ErrorV2, got %T", err)
		}
	})

	t.Run("returns kube-system namespace UID", func(t *testing.T) {
		const wantUID = "3f6c1a52-kube-system"
		client := fake.NewSimpleClientset(&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: "kube-system",
				UID:  types.UID(wantUID),
			},
		})

		id, err := GetClusterID(context.Background(), client)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != wantUID {
			t.Fatalf("GetClusterID = %q, want %q", id, wantUID)
		}
	})

	t.Run("queries the API on every call", func(t *testing.T) {
		const wantUID = "live-kube-system-uid"
		var calls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/namespaces/kube-system" {
				http.NotFound(w, r)
				return
			}
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system","uid":"` + wantUID + `"}}`))
		}))
		defer srv.Close()

		client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
		if err != nil {
			t.Fatalf("NewForConfig: %v", err)
		}

		for i := 0; i < 2; i++ {
			id, err := GetClusterID(context.Background(), client)
			if err != nil {
				t.Fatalf("GetClusterID call %d: %v", i+1, err)
			}
			if id != wantUID {
				t.Fatalf("GetClusterID call %d = %q, want %q", i+1, id, wantUID)
			}
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("API request count = %d, want 2", got)
		}
	})

	t.Run("missing kube-system preserves both MeshKit and StatusError", func(t *testing.T) {
		client := fake.NewSimpleClientset()

		id, err := GetClusterID(context.Background(), client)
		if err == nil {
			t.Fatal("expected error when kube-system is missing, got nil")
		}
		if id != "" {
			t.Fatalf("expected empty cluster ID, got %q", id)
		}

		var mkErr *meshkiterrors.ErrorV2
		if !stderrors.As(err, &mkErr) {
			t.Fatalf("expected *meshkiterrors.ErrorV2 in error chain, got %T", err)
		}
		var statusErr *apierrors.StatusError
		if !stderrors.As(err, &statusErr) {
			t.Fatalf("expected *apierrors.StatusError in error chain, got %T", err)
		}
	})

	t.Run("empty kube-system UID returns structured error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/namespaces/kube-system" {
				http.NotFound(w, r)
				return
			}
			t.Logf("Kubernetes API request: %s %s", r.Method, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system"}}`))
		}))
		defer srv.Close()

		client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
		if err != nil {
			t.Fatalf("NewForConfig: %v", err)
		}

		id, err := GetClusterID(context.Background(), client)
		if err == nil {
			t.Fatal("expected error for empty kube-system UID, got nil")
		}
		if id != "" {
			t.Fatalf("expected empty cluster ID, got %q", id)
		}
		var mkErr *meshkiterrors.ErrorV2
		if !stderrors.As(err, &mkErr) {
			t.Fatalf("expected *meshkiterrors.ErrorV2, got %T", err)
		}
		t.Logf("GetClusterID rejected namespace with empty UID: id=%q error=%T", id, err)
	})

	t.Run("cancelled context is forwarded to blocking server", func(t *testing.T) {
		requestStarted := make(chan struct{})
		requestCanceled := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(requestStarted)
			<-r.Context().Done()
			close(requestCanceled)
		}))
		defer srv.Close()

		client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
		if err != nil {
			t.Fatalf("NewForConfig: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		result := make(chan error, 1)
		go func() {
			_, requestErr := GetClusterID(ctx, client)
			result <- requestErr
		}()
		select {
		case <-requestStarted:
		case <-time.After(time.Second):
			t.Fatal("Kubernetes API request did not reach blocking server")
		}
		cancel()

		select {
		case err = <-result:
		case <-time.After(time.Second):
			t.Fatal("GetClusterID did not return after context cancellation")
		}
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled in error chain, got %v", err)
		}
		var mkErr *meshkiterrors.ErrorV2
		if !stderrors.As(err, &mkErr) {
			t.Fatalf("expected *meshkiterrors.ErrorV2 in error chain, got %T", err)
		}
		select {
		case <-requestCanceled:
			t.Log("blocking Kubernetes API handler observed request context cancellation")
		case <-time.After(time.Second):
			t.Fatal("Kubernetes API handler did not observe request context cancellation")
		}
	})
}

func TestClientClusterID(t *testing.T) {
	t.Run("nil Client and nil KubeClient return error", func(t *testing.T) {
		var nilClient *Client
		if _, err := nilClient.ClusterID(context.Background()); err == nil {
			t.Fatal("expected error for nil *Client, got nil")
		}

		emptyClient := &Client{}
		if _, err := emptyClient.ClusterID(context.Background()); err == nil {
			t.Fatal("expected error for nil KubeClient, got nil")
		}
	})

	t.Run("caches success and retries after failure", func(t *testing.T) {
		const wantUID = "cached-cluster-uid"
		var calls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/namespaces/kube-system" {
				http.NotFound(w, r)
				return
			}
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","status":"Failure","message":"temporary failure","reason":"InternalError","code":500}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system","uid":"` + wantUID + `"}}`))
		}))
		defer srv.Close()

		cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
		if err != nil {
			t.Fatalf("NewForConfig: %v", err)
		}
		client := &Client{KubeClient: cs}

		if _, err := client.ClusterID(context.Background()); err == nil {
			t.Fatal("expected first call to fail, got nil")
		} else {
			var mkErr *meshkiterrors.ErrorV2
			if !stderrors.As(err, &mkErr) {
				t.Fatalf("expected *meshkiterrors.ErrorV2 in error chain, got %T", err)
			}
			const wantShortDescription = "Failed to resolve Kubernetes cluster ID"
			if len(mkErr.ShortDescription) != 1 || mkErr.ShortDescription[0] != wantShortDescription {
				t.Fatalf("StatusError ShortDescription = %v, want [%q]", mkErr.ShortDescription, wantShortDescription)
			}
			t.Logf("StatusError retained default ShortDescription: %q", mkErr.ShortDescription[0])
			var statusErr *apierrors.StatusError
			if !stderrors.As(err, &statusErr) {
				t.Fatalf("expected Kubernetes StatusError in error chain, got %T: %v", err, err)
			}
		}

		id, err := client.ClusterID(context.Background())
		if err != nil {
			t.Fatalf("expected retry to succeed, got %v", err)
		}
		if id != wantUID {
			t.Fatalf("ClusterID = %q, want %q", id, wantUID)
		}

		// Subsequent call must use the cached value without hitting the server.
		id2, err := client.ClusterID(context.Background())
		if err != nil {
			t.Fatalf("unexpected error on cached call: %v", err)
		}
		if id2 != wantUID {
			t.Fatalf("cached ClusterID = %q, want %q", id2, wantUID)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("server call count = %d, want 2 (1 failed + 1 cached success)", got)
		}
	})

	t.Run("concurrent calls across multiple clients", func(t *testing.T) {
		const wantUID = "concurrent-uid"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/namespaces/kube-system" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system","uid":"` + wantUID + `"}}`))
		}))
		defer srv.Close()

		clients := make([]*Client, 4)
		for i := range clients {
			cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
			if err != nil {
				t.Fatalf("NewForConfig: %v", err)
			}
			clients[i] = &Client{KubeClient: cs}
		}

		const workersPerClient = 8
		var wg sync.WaitGroup
		for _, c := range clients {
			for j := 0; j < workersPerClient; j++ {
				wg.Add(1)
				go func(client *Client) {
					defer wg.Done()
					id, err := client.ClusterID(context.Background())
					if err != nil {
						t.Errorf("ClusterID error: %v", err)
						return
					}
					if id != wantUID {
						t.Errorf("ClusterID = %q, want %q", id, wantUID)
					}
				}(c)
			}
		}
		wg.Wait()
	})
}
