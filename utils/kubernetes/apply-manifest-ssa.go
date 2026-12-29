package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/flowcontrol"
)

// Bind helper and discovery requests to this call without modifying shared clients.
type manifestContextTransport struct {
	ctx  context.Context
	next http.RoundTripper
}

func (t *manifestContextTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var cleanup func()
	if req.Context() != t.ctx {
		ctx, cancel := context.WithCancel(req.Context())
		stop := context.AfterFunc(t.ctx, cancel)
		if t.ctx.Err() != nil {
			cancel()
		}
		req = req.Clone(ctx)
		cleanup = func() { stop(); cancel() }
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		if ctxErr := t.ctx.Err(); ctxErr != nil {
			return nil, errors.Join(ctxErr, err)
		}
		return nil, err
	}
	resp.Body = &manifestContextBody{ReadCloser: resp.Body, ctx: t.ctx, cleanup: cleanup}
	return resp, nil
}

type manifestContextBody struct {
	io.ReadCloser
	ctx     context.Context
	cleanup func()
}

func (b *manifestContextBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && b.ctx.Err() != nil {
		return n, errors.Join(b.ctx.Err(), err)
	}
	return n, err
}

func (b *manifestContextBody) Close() error {
	if b.cleanup != nil {
		defer b.cleanup()
	}
	return b.ReadCloser.Close()
}

func applyObjectContext(ctx context.Context, h *resource.Helper, namespace string, obj runtime.Object, opts ApplyOptions) (runtime.Object, error) {
	desired := obj.(*unstructured.Unstructured).DeepCopy()
	desired.SetManagedFields(nil)
	body, err := json.Marshal(desired)
	if err != nil {
		return nil, err
	}
	manager := opts.FieldManager
	if manager == "" {
		manager = "meshkit"
	}
	patch := metav1.PatchOptions{FieldManager: manager}
	if opts.DryRun {
		patch.DryRun = []string{metav1.DryRunAll}
	}
	if opts.ForceConflicts {
		force := true
		patch.Force = &force
	}
	return h.RESTClient.Patch(types.ApplyPatchType).NamespaceIfScoped(namespace, h.NamespaceScoped).Resource(h.Resource).Name(desired.GetName()).VersionedParams(&patch, metav1.ParameterCodec).Body(body).Do(ctx).Get()
}

func resolveSSAScope(h *resource.Helper, obj runtime.Object, override string, opts *ApplyOptions) error {
	u := obj.(*unstructured.Unstructured)
	if u.GetName() == "" {
		return fmt.Errorf("server-side apply requires metadata.name")
	}
	opts.Namespace = ""
	if h.NamespaceScoped {
		opts.Namespace = override
		if opts.Namespace == "" {
			opts.Namespace = u.GetNamespace()
		}
		if opts.Namespace == "" {
			opts.Namespace = "default"
		}
	}
	u.SetNamespace(opts.Namespace)
	return nil
}

func validateApplyOptions(opts ApplyOptions) error {
	if opts.ServerSideApply && opts.Delete {
		return fmt.Errorf("server-side apply cannot be combined with delete")
	}
	if !opts.ServerSideApply && (opts.DryRun || opts.ForceConflicts || opts.FieldManager != "") {
		return fmt.Errorf("fieldManager, dryRun and forceConflicts require server-side apply")
	}
	return nil
}

// Namespace requests already accept ctx. Clone only discovery's HTTP client,
// retaining the caller's credentials, transport policy and discovery settings.
func manifestClientWithContext(ctx context.Context, client *kubernetes.Clientset) (kubernetes.Interface, error) {
	original := client.Discovery()
	originalREST, ok := original.RESTClient().(*rest.RESTClient)
	if !ok || originalREST == nil {
		return nil, fmt.Errorf("discovery REST client is not initialized")
	}
	httpClient := http.DefaultClient
	if originalREST.Client != nil {
		httpClient = originalREST.Client
	}
	clonedHTTP := *httpClient
	transport := clonedHTTP.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	clonedHTTP.Transport = &manifestContextTransport{ctx: ctx, next: transport}
	limiter := originalREST.GetRateLimiter()
	if limiter != nil {
		limiter = &manifestContextRateLimiter{RateLimiter: limiter, ctx: ctx}
	}
	// A negative QPS preserves an explicitly disabled (nil) original limiter.
	scoped, err := discovery.NewDiscoveryClientForConfigAndClient(&rest.Config{
		Host:        originalREST.Get().URL().String(),
		QPS:         -1,
		RateLimiter: limiter,
	}, &clonedHTTP)
	if err != nil {
		return nil, err
	}
	if settings, ok := original.(*discovery.DiscoveryClient); ok {
		scoped.LegacyPrefix = settings.LegacyPrefix
		scoped.UseLegacyDiscovery = settings.UseLegacyDiscovery
		scoped.NoPeerDiscovery = settings.NoPeerDiscovery
	}
	return &manifestScopedClient{Interface: client, discovery: scoped}, nil
}

type manifestScopedClient struct {
	kubernetes.Interface
	discovery discovery.DiscoveryInterface
}

func (c *manifestScopedClient) Discovery() discovery.DiscoveryInterface { return c.discovery }

// Share token accounting while allowing an apply to stop before HTTP dispatch.
type manifestContextRateLimiter struct {
	flowcontrol.RateLimiter
	ctx context.Context
}

func (l *manifestContextRateLimiter) Wait(ctx context.Context) error {
	scoped, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(l.ctx, cancel)
	defer func() { stop(); cancel() }()
	if l.ctx.Err() != nil {
		cancel()
	}
	err := l.RateLimiter.Wait(scoped)
	if err != nil && l.ctx.Err() != nil {
		return errors.Join(l.ctx.Err(), err)
	}
	return err
}
