package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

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

func TestManifestUnservedCRDVersionPreservesPartialDiscoveryFailure(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, status := range []struct {
			name   string
			code   int
			reason metav1.StatusReason
			check  func(error) bool
		}{
			{name: "forbidden", code: http.StatusForbidden, reason: metav1.StatusReasonForbidden, check: apierrors.IsForbidden},
			{name: "unavailable", code: http.StatusServiceUnavailable, reason: metav1.StatusReasonServiceUnavailable, check: apierrors.IsServiceUnavailable},
		} {
			mode := "applied"
			if existing {
				mode = "existing"
			}
			t.Run(mode+"/"+status.name, func(t *testing.T) {
				var apisCallsAfterCRD, crdReads, widgetWrites atomic.Int32
				var crdHandled atomic.Bool
				writeJSON := func(w http.ResponseWriter, body any) {
					if err := json.NewEncoder(w).Encode(body); err != nil {
						t.Errorf("encoding response: %v", err)
					}
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api":
						writeJSON(w, &metav1.APIVersions{Versions: []string{"v1"}})
					case "/api/v1":
						writeJSON(w, &metav1.APIResourceList{GroupVersion: "v1"})
					case "/apis":
						if crdHandled.Load() {
							apisCallsAfterCRD.Add(1)
						}
						writeJSON(w, &metav1.APIGroupList{Groups: []metav1.APIGroup{
							{
								Name:             "apiextensions.k8s.io",
								Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}},
								PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"},
							},
							{
								Name:             "example.com",
								Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}, {GroupVersion: "example.com/v2", Version: "v2"}},
								PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v1", Version: "v1"},
							},
						}})
					case "/apis/apiextensions.k8s.io/v1":
						writeJSON(w, &metav1.APIResourceList{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"}}})
					case "/apis/example.com/v1":
						writeJSON(w, &metav1.APIResourceList{GroupVersion: "example.com/v1", APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget"}}})
					case "/apis/example.com/v2":
						w.WriteHeader(status.code)
						writeJSON(w, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: status.reason, Code: int32(status.code), Message: "v2 discovery failed"})
					case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
						crdHandled.Store(true)
						if existing {
							w.WriteHeader(http.StatusConflict)
							writeJSON(w, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: metav1.StatusReasonAlreadyExists, Code: http.StatusConflict})
							return
						}
						w.WriteHeader(http.StatusCreated)
						if _, err := w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[{"name":"v1","served":true}]}}`)); err != nil {
							t.Errorf("writing CRD response: %v", err)
						}
					case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com":
						crdReads.Add(1)
						if _, err := w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[{"name":"v1","served":true}]}}`)); err != nil {
							t.Errorf("writing live CRD response: %v", err)
						}
					case "/apis/example.com/v2/widgets":
						widgetWrites.Add(1)
						if _, err := w.Write([]byte(`{"apiVersion":"example.com/v2","kind":"Widget","metadata":{"name":"second"}}`)); err != nil {
							t.Errorf("writing widget response: %v", err)
						}
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				manifest := "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names: {kind: Widget}\n  versions: [{name: v1, served: true}]\n---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: second\n"
				if existing {
					manifest = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names: {kind: Widget}\n  versions: [{name: v1, served: true}, {name: v2, served: true}]\n---\napiVersion: example.com/v2\nkind: Widget\nmetadata:\n  name: second\n"
				}
				err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(manifest), ApplyOptions{})
				if !status.check(err) {
					t.Fatalf("expected %s discovery failure, got %v", status.name, err)
				}
				if ctx.Err() != nil {
					t.Fatalf("expected prompt error before context expired: %v (err=%v)", ctx.Err(), err)
				}
				if apisCallsAfterCRD.Load() != 0 || widgetWrites.Load() != 0 {
					t.Fatalf("apisCallsAfterCRD=%d widgetWrites=%d, want 0", apisCallsAfterCRD.Load(), widgetWrites.Load())
				}
				wantReads := int32(0)
				if existing {
					wantReads = 1
				}
				if crdReads.Load() != wantReads {
					t.Fatalf("crdReads=%d, want %d", crdReads.Load(), wantReads)
				}
			})
		}
	}
}
