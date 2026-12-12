package kubernetes

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type helmIndexCloseTrackingBody struct {
	io.Reader
	closed bool
}

func (b *helmIndexCloseTrackingBody) Close() error {
	b.closed = true
	return nil
}

type helmIndexRoundTripper func(*http.Request) (*http.Response, error)

func (f helmIndexRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCreateHelmIndexClosesBodyOnNonOKStatus(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		body := &helmIndexCloseTrackingBody{Reader: strings.NewReader("error page")}

		orig := http.DefaultTransport
		http.DefaultTransport = helmIndexRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: status,
				Status:     http.StatusText(status),
				Body:       body,
				Header:     make(http.Header),
			}, nil
		})
		idx, err := createHelmIndex("https://charts.example.invalid")
		http.DefaultTransport = orig

		if err == nil {
			t.Fatalf("status %d: expected an error, got nil", status)
		}
		if idx != nil {
			t.Fatalf("status %d: expected nil index, got %v", status, idx)
		}
		if !body.closed {
			t.Fatalf("status %d: response body was not closed", status)
		}
	}
}
