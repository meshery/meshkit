package artifacthub

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type bodyCloseTracker struct {
	io.Reader
	closed bool
}

func (b *bodyCloseTracker) Close() error {
	b.closed = true
	return nil
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGetAllAhHelmPackagesClosesBodyOnNon200(t *testing.T) {
	body := &bodyCloseTracker{Reader: strings.NewReader("server error")}

	// NOTE: this test swaps the global http.DefaultTransport, so it must not
	// run in parallel with other tests that use the default transport
	// (do not add t.Parallel() here or to neighbouring tests that use http.Get).
	orig := http.DefaultTransport
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Body:       body,
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = orig })

	if _, err := GetAllAhHelmPackages(); err == nil {
		t.Fatal("expected an error for a non-200 response, got nil")
	}
	if !body.closed {
		t.Error("response body was not closed on the non-200 path")
	}
}
