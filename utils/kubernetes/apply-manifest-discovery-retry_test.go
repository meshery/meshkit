package kubernetes

import (
	"context"
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
)

type reviewDiscovery struct {
	discovery.DiscoveryInterface
	load func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
}

func (d reviewDiscovery) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return d.load()
}

type reviewDiscoveryClient struct {
	kubernetes.Interface
	d discovery.DiscoveryInterface
}

func (c reviewDiscoveryClient) Discovery() discovery.DiscoveryInterface { return c.d }
func reviewCRDCache(ctx context.Context, load func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error)) (*manifestHelperCache, *unstructured.Unstructured) {
	cache := newManifestHelperCache(reviewDiscoveryClient{d: reviewDiscovery{load: load}}, rest.Config{Host: "http://127.0.0.1"})
	cache.ctx = ctx
	cache.restMapper = restmapper.NewDiscoveryRESTMapper(nil)
	cache.pendingCRDs[schema.GroupKind{Group: "example.com", Kind: "Widget"}] = map[string]struct{}{"v1": {}}
	obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": map[string]interface{}{"name": "test"}}}
	return cache, obj
}
func reviewWidgetDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return []*metav1.APIGroup{{Name: "example.com", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v1", Version: "v1"}}}, []*metav1.APIResourceList{{GroupVersion: "example.com/v1", APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget", Namespaced: true}}}}, nil
}
func TestCRDDiscoveryRetriesTransientErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	calls := 0
	cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
		calls++
		if calls == 1 {
			return nil, nil, errors.New("temporary discovery failure")
		}
		return reviewWidgetDiscovery()
	})
	if _, err := cache.helperForObject(obj); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls %d, want 2", calls)
	}
}
func TestCRDDiscoveryDeadlineRetainsLastError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	transient := errors.New("temporary discovery failure")
	cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) { return nil, nil, transient })
	_, err := cache.helperForObject(obj)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, transient) {
		t.Fatalf("expected deadline and discovery failure, got %v", err)
	}
}
func TestCRDDiscoveryUsesCallerDeadlineBeyondThirtySeconds(t *testing.T) {
	if testing.Short() {
		t.Skip("exercises discovery publication after the former 30-second limit")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	start := time.Now()
	cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
		if time.Since(start) < 31*time.Second {
			return []*metav1.APIGroup{}, []*metav1.APIResourceList{}, nil
		}
		return reviewWidgetDiscovery()
	})
	if _, err := cache.helperForObject(obj); err != nil {
		t.Fatal(err)
	}
}

func TestCRDDiscoveryReturnsPermanentAccessErrors(t *testing.T) {
	for _, failure := range []error{apierrors.NewUnauthorized("credentials expired"), apierrors.NewForbidden(schema.GroupResource{Resource: "discovery"}, "", errors.New("access denied")), apierrors.NewBadRequest("invalid discovery request")} {
		t.Run(failure.Error(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			calls := 0
			cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) { calls++; return nil, nil, failure })
			_, err := cache.helperForObject(obj)
			if !errors.Is(err, failure) || errors.Is(err, context.DeadlineExceeded) || calls != 1 {
				t.Fatalf("calls %d, got %v, want immediate access error %v", calls, err, failure)
			}
		})
	}
}

func TestCRDDiscoveryInterruptedRefreshRetainsLastError(t *testing.T) {
	for _, partial := range []bool{false, true} {
		for _, deadline := range []bool{false, true} {
			name := "top-level"
			if partial {
				name = "partial-group"
			}
			if deadline {
				name += "/deadline"
			} else {
				name += "/cancel"
			}
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				blocked := make(chan struct{})
				if !deadline {
					go func() {
						select {
						case <-blocked:
							cancel()
						case <-ctx.Done():
						}
					}()
				}
				transient := apierrors.NewServiceUnavailable("discovery temporarily unavailable")
				calls := 0
				cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
					calls++
					var failure error = transient
					if calls > 1 {
						close(blocked)
						<-ctx.Done()
						failure = ctx.Err()
					}
					if partial {
						groups, _, _ := reviewWidgetDiscovery()
						return groups, []*metav1.APIResourceList{}, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
							{Group: "example.com", Version: "v1"}: failure,
						}}
					}
					return nil, nil, failure
				})
				_, err := cache.helperForObject(obj)
				expected := context.Canceled
				if deadline {
					expected = context.DeadlineExceeded
				}
				var status apierrors.APIStatus
				if calls != 2 || !errors.Is(err, expected) || !errors.Is(err, transient) || !errors.As(err, &status) || status.Status().Code != 503 {
					t.Fatalf("calls=%d, expected %v with original 503, got %v", calls, expected, err)
				}
			})
		}
	}
}
