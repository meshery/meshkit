package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// serveSSADiscovery returns false for the namespace and resource writes.
func serveSSADiscovery(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api":
		_ = json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
	case "/apis":
		_ = json.NewEncoder(w).Encode(&metav1.APIGroupList{})
	case "/api/v1":
		_ = json.NewEncoder(w).Encode(&metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true}}})
	default:
		return false
	}
	return true
}
func ssaTestClient(t *testing.T, host string) *Client {
	t.Helper()
	cfg := rest.Config{Host: host}
	cs, err := kubernetes.NewForConfig(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{RestConfig: cfg, KubeClient: cs}
}

func TestApplyManifestSSAStatusErrors(t *testing.T) {
	for _, code := range []int{409, 422} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveSSADiscovery(w, r) {
					return
				}
				if r.URL.Path == "/api/v1/namespaces" {
					_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
					return
				}
				writes.Add(1)
				reason := metav1.StatusReasonConflict
				if code == 422 {
					reason = metav1.StatusReasonInvalid
				}
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(&metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Code: int32(code), Reason: reason, Message: `conflict with "other-manager": .data.setting`, Details: &metav1.StatusDetails{Name: "second", Kind: "ConfigMap", Causes: []metav1.StatusCause{{Type: metav1.CauseTypeFieldManagerConflict, Field: ".data.setting", Message: `conflict with "other-manager"`}}}})
			}))
			defer server.Close()
			err := ssaTestClient(t, server.URL).ApplyManifestContext(context.Background(), []byte(fmt.Sprintf(namedConfigMapDoc, "second")), ApplyOptions{ServerSideApply: true})
			var status *kubeerror.StatusError
			if !errors.As(err, &status) {
				t.Fatalf("missing status error: %v", err)
			}
			if status.ErrStatus.Code != int32(code) {
				t.Fatal(status.ErrStatus)
			}
			if code == 409 && !kubeerror.IsConflict(err) {
				t.Fatalf("not recognizable as conflict: %v", err)
			}
			if code == 422 && !kubeerror.IsInvalid(err) {
				t.Fatalf("not recognizable as invalid: %v", err)
			}
			for _, part := range []string{"document 1", "ConfigMap", "demo/second", "other-manager", ".data.setting"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("%q absent from %v", part, err)
				}
			}
			if len(status.ErrStatus.Details.Causes) != 1 {
				t.Error("lost conflict causes")
			}
			if writes.Load() != 1 {
				t.Fatalf("retried write %d times", writes.Load())
			}
		})
	}
}

func TestApplyManifestSSARejectsInvalidOptions(t *testing.T) {
	for _, opts := range []ApplyOptions{{ServerSideApply: true, Delete: true}, {DryRun: true}, {ForceConflicts: true}, {FieldManager: "custom"}} {
		if err := new(Client).ApplyManifestContext(context.Background(), []byte(namespaceDoc), opts); err == nil {
			t.Errorf("accepted %+v", opts)
		}
	}
}

func TestApplyManifestContextInterruptsRequests(t *testing.T) {
	for _, phase := range []string{"discovery", "namespace", "resource"} {
		for _, ignore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ignore=%t", phase, ignore), func(t *testing.T) {
				started := make(chan struct{}, 1)
				interrupted := make(chan struct{}, 1)
				var later atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					block := phase == "discovery" && r.URL.Path == "/api" || phase == "namespace" && r.URL.Path == "/api/v1/namespaces" || phase == "resource" && strings.HasSuffix(r.URL.Path, "/second")
					if block {
						_, _ = io.Copy(io.Discard, r.Body)
						select {
						case started <- struct{}{}:
						default:
						}
						<-r.Context().Done()
						select {
						case interrupted <- struct{}{}:
						default:
						}
						return
					}
					if serveSSADiscovery(w, r) {
						return
					}
					if strings.HasSuffix(r.URL.Path, "/third") {
						later.Add(1)
					}
					_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
				}))
				defer server.Close()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan error, 1)
				client := ssaTestClient(t, server.URL)
				go func() {
					done <- client.ApplyManifestContext(ctx, []byte(fmt.Sprintf(namedConfigMapDoc, "second")+"---\n"+fmt.Sprintf(namedConfigMapDoc, "third")), ApplyOptions{ServerSideApply: true, IgnoreErrors: ignore})
				}()
				select {
				case <-started:
				case <-time.After(10 * time.Second):
					t.Fatal("request did not start")
				}
				cancel()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("got %v", err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("apply did not cancel")
				}
				select {
				case <-interrupted:
				case <-time.After(10 * time.Second):
					t.Fatal("server did not see cancellation")
				}
				if later.Load() != 0 {
					t.Error("processed document after cancellation")
				}
			})
		}
	}
}
