package kubernetes

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
)

func newCRDTestRESTClient(t *testing.T, serverURL string) rest.Interface {
	t.Helper()
	client, err := rest.RESTClientFor(&rest.Config{
		Host:    serverURL,
		APIPath: "/apis",
		ContentConfig: rest.ContentConfig{
			GroupVersion:         &schema.GroupVersion{Group: "apiextensions.k8s.io", Version: "v1"},
			NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
		},
	})
	if err != nil {
		t.Fatalf("failed to create test REST client: %v", err)
	}
	return client
}

func TestGetAllCustomResourcesInCluster(t *testing.T) {
	t.Run("valid context returns GVRs", func(t *testing.T) {
		var gotPath atomic.Value
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath.Store(r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"items": [
					{
						"spec": {
							"group": "example.com",
							"names": {"plural": "widgets"},
							"versions": [
								{"name": "v1alpha1", "served": true},
								{"name": "v1", "served": true}
							]
						}
					}
				]
			}`)
		}))
		t.Cleanup(server.Close)
		t.Cleanup(server.CloseClientConnections)

		client := newCRDTestRESTClient(t, server.URL)
		gvrs, err := GetAllCustomResourcesInCluster(context.Background(), client)
		if err != nil {
			t.Fatalf("GetAllCustomResourcesInCluster() unexpected error: %v", err)
		}
		path, _ := gotPath.Load().(string)
		if path != "/apis/apiextensions.k8s.io/v1/customresourcedefinitions" {
			t.Errorf("request path = %q, want %q", path, "/apis/apiextensions.k8s.io/v1/customresourcedefinitions")
		}
		if len(gvrs) != 1 {
			t.Fatalf("len(gvrs) = %d, want 1", len(gvrs))
		}
		want := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
		if *gvrs[0] != want {
			t.Errorf("gvrs[0] = %v, want %v", *gvrs[0], want)
		}
	})

	t.Run("canceled context does not send request", func(t *testing.T) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(server.Close)
		t.Cleanup(server.CloseClientConnections)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		client := newCRDTestRESTClient(t, server.URL)
		_, err := GetAllCustomResourcesInCluster(ctx, client)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("GetAllCustomResourcesInCluster() error = %v, want context.Canceled", err)
		}
		if hits.Load() != 0 {
			t.Errorf("expected 0 requests for canceled context, got %d", hits.Load())
		}
	})

	t.Run("deadline exceeded aborts in-flight request", func(t *testing.T) {
		started := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				w.WriteHeader(http.StatusOK)
			}
		}))
		t.Cleanup(server.Close)
		t.Cleanup(server.CloseClientConnections)

		client := newCRDTestRESTClient(t, server.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()

		_, err := GetAllCustomResourcesInCluster(ctx, client)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("GetAllCustomResourcesInCluster() error = %v, want context.DeadlineExceeded", err)
		}
		select {
		case <-started:
		default:
			t.Fatal("expected request to reach the handler before the deadline expired")
		}
	})
}
