package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/flowcontrol"
)

func TestApplyManifestDiscoveryPreservesCallerDeadline(t *testing.T) {
	for _, phase := range []string{"groups", "resources"} {
		for _, ignore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ignore=%t", phase, ignore), func(t *testing.T) {
				var started atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					blocked := phase == "groups" && r.URL.Path == "/api" || phase == "resources" && r.URL.Path == "/api/v1"
					if blocked {
						started.Store(true)
						<-r.Context().Done()
						return
					}
					if !serveSSADiscovery(w, r) {
						t.Errorf("unexpected write or discovery request %s", r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
				defer cancel()
				err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(fmt.Sprintf(namedConfigMapDoc, "second")), ApplyOptions{ServerSideApply: true, IgnoreErrors: ignore})
				if !started.Load() {
					t.Fatal("fixture never reached blocked discovery request")
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("caller deadline lost: %v", err)
				}
				if err.Error() == ctx.Err().Error() {
					t.Fatalf("lookup diagnostics lost: %v", err)
				}
			})
		}
	}
}

func TestCRDDiscoveryRejectsUnservedVersions(t *testing.T) {
	for _, version := range []string{"v2", "v9"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			calls := 0
			cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) { calls++; return reviewWidgetDiscovery() })
			crd := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{"group": "example.com", "names": map[string]interface{}{"kind": "Widget"}, "versions": []interface{}{map[string]interface{}{"name": "v1", "served": true}, map[string]interface{}{"name": "v2", "served": false}}}}}
			cache.recordAppliedCRD(crd)
			obj.SetAPIVersion("example.com/" + version)
			_, err := cache.helperForObject(obj)
			if !meta.IsNoMatchError(err) || calls != 0 {
				t.Fatalf("unserved version entered polling: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestCRDDiscoveryKeepsFirstFailureWhenCancellationArrives(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprint(partial), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			transient := apierrors.NewServiceUnavailable("first discovery failure")
			cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
				cancel()
				if partial {
					groups, _, _ := reviewWidgetDiscovery()
					return groups, []*metav1.APIResourceList{}, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "example.com", Version: "v1"}: transient}}
				}
				return nil, nil, transient
			})
			_, err := cache.helperForObject(obj)
			if !errors.Is(err, context.Canceled) || !errors.Is(err, transient) {
				t.Fatalf("first failure lost during cancellation: %v", err)
			}
		})
	}
}

type waitingDiscoveryLimiter struct {
	flowcontrol.RateLimiter
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *waitingDiscoveryLimiter) Wait(ctx context.Context) error {
	l.once.Do(func() { close(l.started) })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-l.release:
		return nil
	}
}
func TestManifestDiscoveryCancellationInterruptsThrottle(t *testing.T) {
	limiter := &waitingDiscoveryLimiter{RateLimiter: flowcontrol.NewFakeAlwaysRateLimiter(), started: make(chan struct{}), release: make(chan struct{})}
	defer close(limiter.release)
	cfg := rest.Config{Host: "https://discovery.invalid", RateLimiter: limiter, Transport: manifestClientFailureTransport{failure: errors.New("unexpected HTTP dispatch")}}
	original, err := kubernetes.NewForConfig(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scoped, err := manifestClientWithContext(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := scoped.Discovery().ServerGroups(); done <- err }()
	select {
	case <-limiter.started:
	case <-time.After(time.Second):
		t.Fatal("discovery did not wait on supplied limiter")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected throttle error: %v", err)
		}
	case <-time.After(150 * time.Millisecond):
		t.Fatal("cancellation did not interrupt discovery throttling")
	}
}
func TestManifestDiscoveryPreservesDisabledRateLimit(t *testing.T) {
	cfg := rest.Config{Host: "https://discovery.invalid", QPS: -1}
	original, err := kubernetes.NewForConfig(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if original.Discovery().RESTClient().GetRateLimiter() != nil {
		t.Fatal("fixture rate limiter is enabled")
	}
	scoped, err := manifestClientWithContext(context.Background(), original)
	if err != nil {
		t.Fatal(err)
	}
	if scoped.Discovery().RESTClient().GetRateLimiter() != nil {
		t.Fatal("disabled discovery rate limiter was replaced")
	}
}

func TestManifestDiscoveryRetryRetainsFailureOnCancellation(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint(deadline), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
			}
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{Groups: []metav1.APIGroup{{Name: "example.com", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v1", Version: "v1"}}}})
				case "/apis/example.com/v1":
					if calls.Add(1) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						json.NewEncoder(w).Encode(&metav1.Status{Status: "Failure", Reason: metav1.StatusReasonServiceUnavailable, Code: 503, Message: "original discovery failure"})
						return
					}
					if !deadline {
						cancel()
					}
					<-r.Context().Done()
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			original, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
			if err != nil {
				t.Fatal(err)
			}
			scoped, err := manifestClientWithContext(ctx, original)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = scoped.Discovery().ServerGroupsAndResources()
			if !errors.Is(err, ctx.Err()) || ctx.Err() == nil {
				t.Fatalf("caller cancellation lost: %v", err)
			}
			var partial *discovery.ErrGroupDiscoveryFailed
			if !errors.As(err, &partial) || !apierrors.IsServiceUnavailable(partial.Groups[schema.GroupVersion{Group: "example.com", Version: "v1"}]) {
				t.Fatalf("original 503 lost: %v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("resource requests = %d, want 2", calls.Load())
			}
		})
	}
}
