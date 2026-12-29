package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/flowcontrol"
)

func TestLegacyApplyCancellationInterruptsWriteLimiter(t *testing.T) {
	for _, opts := range []ApplyOptions{{}, {Update: true}, {Delete: true}} {
		t.Run(fmt.Sprint(opts), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "namespaces", Kind: "Namespace"}}})
				default:
					t.Error("write dispatched after cancellation")
				}
			}))
			defer server.Close()
			client := ssaTestClient(t, server.URL)
			limiter := &waitingDiscoveryLimiter{RateLimiter: flowcontrol.NewFakeAlwaysRateLimiter(), started: make(chan struct{}), release: make(chan struct{})}
			defer close(limiter.release)
			client.RestConfig.RateLimiter = limiter
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- client.ApplyManifestContext(ctx, []byte(namespaceDoc), opts) }()
			select {
			case <-limiter.started:
			case <-time.After(time.Second):
				t.Fatal("limiter not reached")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("got %v", err)
				}
			case <-time.After(150 * time.Millisecond):
				t.Fatal("legacy write ignored caller cancellation in limiter")
			}
		})
	}
}

func TestLegacyAlreadyExistingCRDUsesLiveVersions(t *testing.T) {
	for _, liveV2 := range []bool{false, true} {
		for _, standalone := range []bool{false, true} {
			t.Run(fmt.Sprintf("v2=%t/standalone=%t", liveV2, standalone), func(t *testing.T) {
				var reads, writes atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api":
						json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
					case "/api/v1":
						json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1"})
					case "/apis":
						versions := []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}}
						if liveV2 && reads.Load() > 0 {
							versions = append(versions, metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v2", Version: "v2"})
						}
						json.NewEncoder(w).Encode(&metav1.APIGroupList{Groups: []metav1.APIGroup{{Name: "apiextensions.k8s.io", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}}, {Name: "example.com", Versions: versions, PreferredVersion: versions[0]}}})
					case "/apis/apiextensions.k8s.io/v1":
						json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"}}})
					case "/apis/example.com/v1", "/apis/example.com/v2":
						json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: r.URL.Path[len("/apis/"):], APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget"}}})
					case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
						w.WriteHeader(409)
						json.NewEncoder(w).Encode(&metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Reason: metav1.StatusReasonAlreadyExists, Code: 409, Status: metav1.StatusFailure})
					case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com":
						reads.Add(1)
						if standalone {
							http.Error(w, "get is forbidden", http.StatusForbidden)
							return
						}
						fmt.Fprintf(w, `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[{"name":"v1","served":true},{"name":"v2","served":%t}]}}`, liveV2)
					case "/apis/example.com/v2/widgets":
						writes.Add(1)
						w.Write([]byte(`{"apiVersion":"example.com/v2","kind":"Widget","metadata":{"name":"second"}}`))
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				manifest := []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names: {kind: Widget}\n  versions: [{name: v1, served: true}, {name: v2, served: true}]\n---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: second\n")
				if standalone {
					manifest = []byte(strings.SplitN(string(manifest), "---", 2)[0])
				}
				err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, manifest, ApplyOptions{})
				if standalone {
					if err != nil || reads.Load() != 0 || writes.Load() != 0 {
						t.Fatalf("standalone redeploy changed: err=%v reads=%d writes=%d", err, reads.Load(), writes.Load())
					}
					return
				}
				if liveV2 {
					if err != nil || writes.Load() != 1 {
						t.Fatalf("live served version not applied: %v writes=%d", err, writes.Load())
					}
				} else if !meta.IsNoMatchError(err) || writes.Load() != 0 {
					t.Fatalf("unserved version entered polling: %v writes=%d", err, writes.Load())
				}
				if reads.Load() != 1 {
					t.Fatalf("live CRD reads %d, want 1", reads.Load())
				}
			})
		}
	}
}

func TestLegacyCRDCreateRecordsServerReturnedObject(t *testing.T) {
	for _, serverServesV2 := range []bool{false, true} {
		name := "admission-clears-served"
		if serverServesV2 {
			name = "admission-adds-served"
		}
		t.Run(name, func(t *testing.T) {
			var crdWritten, widgetWrites atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1"})
				case "/apis":
					versions := []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}}
					if serverServesV2 && crdWritten.Load() > 0 {
						versions = append(versions, metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v2", Version: "v2"})
					}
					json.NewEncoder(w).Encode(&metav1.APIGroupList{Groups: []metav1.APIGroup{
						{Name: "apiextensions.k8s.io", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}},
						{Name: "example.com", Versions: versions, PreferredVersion: versions[0]},
					}})
				case "/apis/apiextensions.k8s.io/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"}}})
				case "/apis/example.com/v1", "/apis/example.com/v2":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: r.URL.Path[len("/apis/"):], APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget"}}})
				case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
					crdWritten.Add(1)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[{"name":"v1","served":true},{"name":"v2","served":%t}]}}`, serverServesV2)
				case "/apis/example.com/v2/widgets":
					widgetWrites.Add(1)
					w.Write([]byte(`{"apiVersion":"example.com/v2","kind":"Widget","metadata":{"name":"second"}}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			manifest := []byte(fmt.Sprintf(
				"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names: {kind: Widget}\n  versions: [{name: v1, served: true}, {name: v2, served: %t}]\n---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: second\n",
				!serverServesV2,
			))
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, manifest, ApplyOptions{})
			if serverServesV2 {
				if err != nil || widgetWrites.Load() != 1 {
					t.Fatalf("server-added served version was not applied: err=%v writes=%d", err, widgetWrites.Load())
				}
			} else if !meta.IsNoMatchError(err) || widgetWrites.Load() != 0 {
				t.Fatalf("admission-cleared version entered polling: err=%v writes=%d", err, widgetWrites.Load())
			}
		})
	}
}

func TestLegacyDeferredCRDReadRetriesAfterTransientFailure(t *testing.T) {
	var reads, writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
		case "/api/v1":
			json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1"})
		case "/apis":
			versions := []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}}
			if reads.Load() >= 2 {
				versions = append(versions, metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v2", Version: "v2"})
			}
			json.NewEncoder(w).Encode(&metav1.APIGroupList{Groups: []metav1.APIGroup{
				{Name: "apiextensions.k8s.io", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}},
				{Name: "example.com", Versions: versions, PreferredVersion: versions[0]},
			}})
		case "/apis/apiextensions.k8s.io/v1":
			json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"}}})
		case "/apis/example.com/v1", "/apis/example.com/v2":
			json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: r.URL.Path[len("/apis/"):], APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget"}}})
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(&metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Reason: metav1.StatusReasonAlreadyExists, Code: 409, Status: metav1.StatusFailure})
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com":
			if reads.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(&metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Reason: metav1.StatusReasonServiceUnavailable, Code: 503, Status: metav1.StatusFailure})
				return
			}
			w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[{"name":"v1","served":true},{"name":"v2","served":true}]}}`))
		case "/apis/example.com/v2/widgets":
			writes.Add(1)
			w.Write([]byte(`{"apiVersion":"example.com/v2","kind":"Widget","metadata":{"name":"second"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	manifest := []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names: {kind: Widget}\n  versions: [{name: v1, served: true}, {name: v2, served: true}]\n---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: first\n---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: second\n")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, manifest, ApplyOptions{IgnoreErrors: true})
	if err != nil || reads.Load() != 2 || writes.Load() != 1 {
		t.Fatalf("expected deferred CRD GET retry to recover second widget: err=%v reads=%d writes=%d", err, reads.Load(), writes.Load())
	}
}

func TestLegacyWriteDeadlinePreservesDeadlineExceeded(t *testing.T) {
	for _, opts := range []ApplyOptions{{}, {Update: true}, {Delete: true}} {
		t.Run(fmt.Sprint(opts), func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "namespaces", Kind: "Namespace"}}})
				default:
					select {
					case <-r.Context().Done():
					case <-release:
					}
				}
			}))
			defer func() {
				close(release)
				server.CloseClientConnections()
				server.Close()
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(namespaceDoc), opts)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("caller deadline lost on legacy write: %v", err)
			}
		})
	}
}

func TestLegacyWriteCancellationInterruptsRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts ApplyOptions
	}{
		{name: "create", opts: ApplyOptions{}},
		{name: "replace-get", opts: ApplyOptions{Update: true}},
		{name: "delete", opts: ApplyOptions{Delete: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retrying := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "namespaces", Kind: "Namespace"}}})
				case "/api/v1/namespaces":
					if tc.name == "replace-get" && r.Method == http.MethodPost {
						w.WriteHeader(http.StatusConflict)
						json.NewEncoder(w).Encode(&metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Reason: metav1.StatusReasonAlreadyExists, Code: 409, Status: metav1.StatusFailure})
						return
					}
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusServiceUnavailable)
					select {
					case retrying <- struct{}{}:
					default:
					}
				default:
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusServiceUnavailable)
					select {
					case retrying <- struct{}{}:
					default:
					}
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(namespaceDoc), tc.opts) }()
			select {
			case <-retrying:
			case <-time.After(time.Second):
				t.Fatal("legacy request never hit Retry-After response")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled during Retry-After sleep, got %v", err)
				}
			case <-time.After(250 * time.Millisecond):
				t.Fatal("legacy request ignored caller cancellation during Retry-After sleep")
			}
		})
	}
}
