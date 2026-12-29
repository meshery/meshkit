package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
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

type observingRetryBackoff struct {
	entered chan time.Duration
	once    sync.Once
}

func (b *observingRetryBackoff) UpdateBackoff(actualURL *url.URL, err error, responseCode int) {}
func (b *observingRetryBackoff) UpdateBackoffWithContext(ctx context.Context, actualURL *url.URL, err error, responseCode int) {
}
func (b *observingRetryBackoff) CalculateBackoff(actualURL *url.URL) time.Duration { return 0 }
func (b *observingRetryBackoff) CalculateBackoffWithContext(ctx context.Context, actualURL *url.URL) time.Duration {
	return 0
}
func (b *observingRetryBackoff) Sleep(d time.Duration) {
	b.SleepWithContext(context.Background(), d)
}
func (b *observingRetryBackoff) SleepWithContext(ctx context.Context, d time.Duration) {
	if d >= 60*time.Second {
		b.once.Do(func() { b.entered <- d })
	}
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func installObservingRetryBackoff(t *testing.T) chan time.Duration {
	t.Helper()
	entered := make(chan time.Duration, 1)
	b := &observingRetryBackoff{entered: entered}
	prev := testRetryBackoff
	testRetryBackoff = func() rest.BackoffManagerWithContext { return b }
	t.Cleanup(func() { testRetryBackoff = prev })
	return entered
}

func TestLegacyWriteDeadlinePreservesDeadlineExceeded(t *testing.T) {
	for _, opts := range []ApplyOptions{{}, {Update: true}, {Delete: true}} {
		t.Run(fmt.Sprint(opts), func(t *testing.T) {
			var writeCalls atomic.Int32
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
					writeCalls.Add(1)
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
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			err := ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(namespaceDoc), opts)
			if got := writeCalls.Load(); got != 1 {
				t.Fatalf("write requests reaching server = %d, want 1 (err=%v)", got, err)
			}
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
			enteredWait := installObservingRetryBackoff(t)
			var retryHits atomic.Int32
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
					retryHits.Add(1)
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					retryHits.Add(1)
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(namespaceDoc), tc.opts) }()
			select {
			case delay := <-enteredWait:
				if delay < 60*time.Second {
					t.Fatalf("unexpected retry delay %v, want >= 60s", delay)
				}
			case <-time.After(time.Second):
				t.Fatal("legacy request never entered Retry-After wait")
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
			if got := retryHits.Load(); got != 1 {
				t.Fatalf("expected single request before cancellation, got %d", got)
			}
		})
	}
}

func TestManifestDiscoveryCancellationInterruptsRetryAfter(t *testing.T) {
	for _, retryPath := range []string{"/api", "/apis", "/api/v1"} {
		t.Run(retryPath, func(t *testing.T) {
			enteredWait := installObservingRetryBackoff(t)
			var retryHits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == retryPath {
					retryHits.Add(1)
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "namespaces", Kind: "Namespace"}}})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(namespaceDoc), ApplyOptions{})
			}()
			select {
			case delay := <-enteredWait:
				if delay < 60*time.Second {
					t.Fatalf("unexpected discovery retry delay %v, want >= 60s", delay)
				}
			case <-time.After(time.Second):
				t.Fatal("discovery request never entered Retry-After wait")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled during discovery Retry-After wait, got %v", err)
				}
			case <-time.After(250 * time.Millisecond):
				t.Fatal("discovery ignored caller cancellation during Retry-After wait")
			}
			if got := retryHits.Load(); got != 1 {
				t.Fatalf("expected single discovery request before cancellation, got %d", got)
			}
		})
	}
}

func TestJobExistsPropagatesContextErrors(t *testing.T) {
	const jobDoc = "apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: demo-job\n  namespace: demo\nspec:\n  template:\n    spec:\n      restartPolicy: Never\n      containers:\n      - name: c\n        image: busybox\n"
	for _, tc := range []struct {
		name      string
		wantErr   error
		cancelNow bool
	}{
		{name: "canceled-during-get", wantErr: context.Canceled, cancelNow: true},
		{name: "deadline-during-get", wantErr: context.DeadlineExceeded},
		{name: "healthy-context-keeps-invalid", wantErr: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cancel context.CancelFunc
			getStarted := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
				case "/api/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1"})
				case "/apis":
					json.NewEncoder(w).Encode(&metav1.APIGroupList{Groups: []metav1.APIGroup{{
						Name:             "batch",
						Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "batch/v1", Version: "v1"}},
						PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "batch/v1", Version: "v1"},
					}}})
				case "/apis/batch/v1":
					json.NewEncoder(w).Encode(&metav1.APIResourceList{
						GroupVersion: "batch/v1",
						APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true}},
					})
				case "/api/v1/namespaces":
					w.WriteHeader(http.StatusCreated)
					w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
				case "/apis/batch/v1/namespaces/demo/jobs":
					w.WriteHeader(http.StatusUnprocessableEntity)
					json.NewEncoder(w).Encode(&metav1.Status{
						TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
						Status:   metav1.StatusFailure,
						Reason:   metav1.StatusReasonInvalid,
						Code:     http.StatusUnprocessableEntity,
						Message:  "selector is invalid",
					})
				case "/apis/batch/v1/namespaces/demo/jobs/demo-job":
					if tc.wantErr == nil {
						w.WriteHeader(http.StatusNotFound)
						json.NewEncoder(w).Encode(&metav1.Status{
							TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
							Status:   metav1.StatusFailure,
							Reason:   metav1.StatusReasonNotFound,
							Code:     http.StatusNotFound,
						})
						return
					}
					select {
					case getStarted <- struct{}{}:
					default:
					}
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			ctx := context.Background()
			if tc.cancelNow {
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
			} else if tc.wantErr == context.DeadlineExceeded {
				ctx, cancel = context.WithTimeout(ctx, 80*time.Millisecond)
				defer cancel()
			}

			done := make(chan error, 1)
			go func() {
				done <- ssaTestClient(t, server.URL).ApplyManifestContext(ctx, []byte(jobDoc), ApplyOptions{Update: true})
			}()
			if tc.cancelNow {
				select {
				case <-getStarted:
				case <-time.After(time.Second):
					t.Fatal("jobExists GET not reached")
				}
				cancel()
			}
			select {
			case err := <-done:
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("got %v, want error wrapping %v", err, tc.wantErr)
					}
				} else if err == nil || !strings.Contains(err.Error(), "selector is invalid") {
					t.Fatalf("got %v, want original invalid error", err)
				}
			case <-time.After(time.Second):
				t.Fatal("apply did not finish promptly")
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReadCloser struct {
	err error
}

func (r errReadCloser) Read([]byte) (int, error) { return 0, r.err }
func (r errReadCloser) Close() error             { return nil }

func TestManifestContextTransportBodyReadDeadline(t *testing.T) {
	t.Run("same-context-skips-cancel-wrapper", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		var gotCtx context.Context
		tr := &manifestContextTransport{
			ctx: ctx,
			next: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotCtx = req.Context()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       errReadCloser{err: context.Canceled},
				}, nil
			}),
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("unexpected RoundTrip error: %v", err)
		}
		defer resp.Body.Close()
		if gotCtx != ctx {
			t.Fatal("expected request context to pass through without wrapping when identical to caller context")
		}
		<-ctx.Done()
		_, err = resp.Body.Read(make([]byte, 8))
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected joined DeadlineExceeded and read error, got %v", err)
		}
	})

	t.Run("different-context-joins-deadline-on-read-error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		var gotCtx context.Context
		tr := &manifestContextTransport{
			ctx: ctx,
			next: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotCtx = req.Context()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       errReadCloser{err: context.Canceled},
				}, nil
			}),
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("unexpected RoundTrip error: %v", err)
		}
		defer resp.Body.Close()
		if gotCtx == ctx || gotCtx == req.Context() {
			t.Fatal("expected derived request context when request context differs from caller context")
		}
		<-ctx.Done()
		_, err = resp.Body.Read(make([]byte, 8))
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected joined DeadlineExceeded and read error, got %v", err)
		}
	})

	t.Run("preserves-eof-after-deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		tr := &manifestContextTransport{
			ctx: ctx,
			next: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       errReadCloser{err: io.EOF},
				}, nil
			}),
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("unexpected RoundTrip error: %v", err)
		}
		defer resp.Body.Close()
		<-ctx.Done()
		_, err = resp.Body.Read(make([]byte, 8))
		if err != io.EOF {
			t.Fatalf("expected io.EOF, got %v", err)
		}
	})

	t.Run("healthy-context-leaves-read-error-unchanged", func(t *testing.T) {
		readErr := errors.New("boom")
		tr := &manifestContextTransport{
			ctx: context.Background(),
			next: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       errReadCloser{err: readErr},
				}, nil
			}),
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("unexpected RoundTrip error: %v", err)
		}
		defer resp.Body.Close()
		_, err = resp.Body.Read(make([]byte, 8))
		if err != readErr {
			t.Fatalf("expected %v, got %v", readErr, err)
		}
	})
}
