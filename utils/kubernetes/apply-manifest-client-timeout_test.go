package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

type manifestClientFailureTransport struct{ failure error }

func (t manifestClientFailureTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.failure
}

func TestApplyManifestIgnoreErrorsWithHealthyCallerContext(t *testing.T) {
	for _, failure := range []error{context.DeadlineExceeded, context.Canceled} {
		for _, cancellable := range []bool{false, true} {
			for _, ignore := range []bool{false, true} {
				t.Run(fmt.Sprintf("%v/cancellable=%t/ignore=%t", failure, cancellable, ignore), func(t *testing.T) {
					ctx := context.Background()
					if cancellable {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						defer cancel()
					}
					cfg := rest.Config{Host: "https://discovery.invalid", Transport: manifestClientFailureTransport{failure: failure}}
					cs, err := kubernetes.NewForConfig(&cfg)
					if err != nil {
						t.Fatal(err)
					}
					client := &Client{KubeClient: cs, RestConfig: cfg}
					err = client.ApplyManifestContext(ctx, []byte(namespaceDoc), ApplyOptions{IgnoreErrors: ignore})
					if ctx.Err() != nil {
						t.Fatalf("caller context unexpectedly expired: %v", ctx.Err())
					}
					if ignore && err != nil {
						t.Fatalf("client-local failure bypassed IgnoreErrors with healthy caller: %v", err)
					}
					if !ignore && !errors.Is(err, failure) {
						t.Fatalf("got %v, want client-local failure %v", err, failure)
					}
				})
			}
		}
	}
}
