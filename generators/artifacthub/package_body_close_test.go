package artifacthub

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

type bodyCloseTracker struct {
	io.ReadCloser
	closed bool
}

func (b *bodyCloseTracker) Close() error {
	b.closed = true
	return b.ReadCloser.Close()
}

type rewriteTransport struct {
	serverURL *url.URL
	base      http.RoundTripper
	body      *bodyCloseTracker
}

func (rt *rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.URL.Scheme = rt.serverURL.Scheme
	req.URL.Host = rt.serverURL.Host
	resp, err := rt.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	rt.body = &bodyCloseTracker{ReadCloser: resp.Body}
	resp.Body = rt.body
	return resp, nil
}

func TestGetAllAhHelmPackagesClosesBodyOnNon200(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer server.Close()
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	tr := &rewriteTransport{serverURL: serverURL, base: server.Client().Transport}
	// This test swaps the global http.DefaultTransport, so it must not
	// run in parallel with other tests that use the default transport.
	orig := http.DefaultTransport
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = orig })

	if _, err := GetAllAhHelmPackages(); err == nil {
		t.Fatal("expected an error for a non-200 response, got nil")
	}
	if tr.body == nil {
		t.Fatal("localhost server response body was not observed")
	}
	if !tr.body.closed {
		t.Error("response body was not closed on the non-200 path")
	}
	t.Logf("non-200 localhost response returned an error and body_closed=%t", tr.body.closed)
}

func TestGetAllAhHelmPackagesSuccessPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	tr := &rewriteTransport{serverURL: serverURL, base: server.Client().Transport}
	// This test swaps the global http.DefaultTransport, so it must not
	// run in parallel with other tests that use the default transport.
	orig := http.DefaultTransport
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = orig })

	pkgs, err := GetAllAhHelmPackages()
	if err != nil {
		t.Fatalf("expected success for a 200 response, got %v", err)
	}
	if len(pkgs) != 0 {
		t.Fatalf("expected no packages for an empty response, got %d", len(pkgs))
	}
	if tr.body == nil {
		t.Fatal("localhost server response body was not observed")
	}
	if !tr.body.closed {
		t.Error("response body was not closed on the 200 path")
	}
	t.Logf("200 localhost response returned %d packages and body_closed=%t", len(pkgs), tr.body.closed)
}
