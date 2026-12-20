package kubernetes

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type helmIndexCloseTrackingBody struct {
	io.ReadCloser
	closed bool
}

func (b *helmIndexCloseTrackingBody) Close() error {
	b.closed = true
	return b.ReadCloser.Close()
}

type helmIndexRoundTripper func(*http.Request) (*http.Response, error)

func (f helmIndexRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCreateHelmIndexClosesBodyOnNonOKStatus(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			body := &helmIndexCloseTrackingBody{
				ReadCloser: io.NopCloser(strings.NewReader("error page")),
			}

			// This test swaps the global http.DefaultTransport, so it must not
			// run in parallel with other tests that use the default transport.
			orig := http.DefaultTransport
			http.DefaultTransport = helmIndexRoundTripper(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: status,
					Status:     http.StatusText(status),
					Body:       body,
					Header:     make(http.Header),
					Request:    r,
				}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = orig })

			idx, err := createHelmIndex("https://charts.example.invalid")

			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if idx != nil {
				t.Fatalf("expected nil index, got %v", idx)
			}
			if !body.closed {
				t.Error("response body was not closed")
			}
			if !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Errorf("expected the error to include status %d, got: %v", status, err)
			}
		})
	}
}
