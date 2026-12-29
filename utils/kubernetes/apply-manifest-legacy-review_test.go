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

	meta "k8s.io/apimachinery/pkg/api/meta"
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
