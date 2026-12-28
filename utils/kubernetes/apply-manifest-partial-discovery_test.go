package kubernetes

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

func TestManifestPartialDiscoveryLookup(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		for _, cached := range []bool{false, true} {
			for _, failure := range []error{apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("denied")), apierrors.NewServiceUnavailable("discovery unavailable")} {
				t.Run(failure.Error()+"/cached="+map[bool]string{false: "false", true: "true"}[cached]+"/canceled="+map[bool]string{false: "false", true: "true"}[canceled], func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					calls := 0
					cache := newManifestHelperCache(reviewDiscoveryClient{d: reviewDiscovery{load: func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
						calls++
						groups, resources, _ := reviewWidgetDiscovery()
						groups = append(groups, &metav1.APIGroup{Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "v1", Version: "v1"}}})
						if canceled {
							cancel()
						}
						return groups, resources, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Version: "v1"}: failure}}
					}}}, rest.Config{Host: "http://127.0.0.1"})
					cache.ctx = ctx
					if cached {
						_, widget := reviewCRDCache(ctx, nil)
						if _, err := cache.helperForObject(widget); err != nil {
							t.Fatalf("unrelated valid mapping blocked: %v", err)
						}
					}
					obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMap"}}
					_, err := cache.helperForObject(obj)
					if !errors.Is(err, failure) {
						t.Fatalf("expected original discovery failure %v, got %v", failure, err)
					}
					if calls != 1 {
						t.Fatalf("discovery calls = %d, want 1", calls)
					}
				})
			}
		}
	}
}

func TestManifestInitialPartialDiscoveryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failure := apierrors.NewServiceUnavailable("initial discovery unavailable")
	cache, obj := reviewCRDCache(ctx, func() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
		cancel()
		groups, _, _ := reviewWidgetDiscovery()
		return groups, []*metav1.APIResourceList{}, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "example.com", Version: "v1"}: failure}}
	})
	cache.restMapper = nil
	_, err := cache.helperForObject(obj)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, failure) {
		t.Fatalf("expected cancellation and initial 503, got %v", err)
	}
}
