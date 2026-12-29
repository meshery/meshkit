package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	apidiscoveryv2 "k8s.io/api/apidiscovery/v2"
	apidiscoveryv2beta1 "k8s.io/api/apidiscovery/v2beta1"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/flowcontrol"
)

// testRetryBackoff allows package tests to observe client-go Retry-After waits
// deterministically; it is nil in production.
var testRetryBackoff func() rest.BackoffManagerWithContext

func withTestBackoff(req *rest.Request) *rest.Request {
	if testRetryBackoff != nil {
		return req.BackOffWithContext(testRetryBackoff())
	}
	return req
}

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
	return &manifestScopedClient{
		Interface: client,
		discovery: &manifestContextDiscovery{DiscoveryClient: scoped, ctx: ctx},
	}, nil
}

type manifestScopedClient struct {
	kubernetes.Interface
	discovery discovery.DiscoveryInterface
}

func (c *manifestScopedClient) Discovery() discovery.DiscoveryInterface { return c.discovery }

// manifestContextDiscovery overrides client-go discovery methods so HTTP requests
// pass the caller context into Do(ctx), ensuring Retry-After waits honor cancellation.
type manifestContextDiscovery struct {
	*discovery.DiscoveryClient
	ctx context.Context
}

var (
	discoveryV2GVK      = schema.GroupVersionKind{Group: "apidiscovery.k8s.io", Version: "v2", Kind: "APIGroupDiscoveryList"}
	discoveryV2Beta1GVK = schema.GroupVersionKind{Group: "apidiscovery.k8s.io", Version: "v2beta1", Kind: "APIGroupDiscoveryList"}
)

func (d *manifestContextDiscovery) discoveryAcceptHeader() string {
	if d.UseLegacyDiscovery {
		return discovery.AcceptV1
	}
	formats := discovery.AcceptV2 + "," + discovery.AcceptV2Beta1 + "," + discovery.AcceptV1
	if d.NoPeerDiscovery {
		return discovery.AcceptV2NoPeer + "," + formats
	}
	return formats
}

func (d *manifestContextDiscovery) downloadAggregatedDiscovery(path string) ([]byte, string, error) {
	var contentType string
	req := d.RESTClient().Get().AbsPath(path).SetHeader("Accept", d.discoveryAcceptHeader())
	body, err := withTestBackoff(req).Do(d.ctx).ContentType(&contentType).Raw()
	return body, contentType, err
}

func (d *manifestContextDiscovery) decodeDiscovery(body []byte, contentType string) (*metav1.APIGroupList, map[schema.GroupVersion]*metav1.APIResourceList, map[schema.GroupVersion]error, bool, error) {
	if ok, _ := discovery.ContentTypeIsGVK(contentType, discoveryV2GVK); ok {
		var aggregated apidiscoveryv2.APIGroupDiscoveryList
		if err := json.Unmarshal(body, &aggregated); err != nil {
			return nil, nil, nil, true, err
		}
		groups, resources, failed := discovery.SplitGroupsAndResources(aggregated)
		return groups, resources, failed, true, nil
	}
	if ok, _ := discovery.ContentTypeIsGVK(contentType, discoveryV2Beta1GVK); ok {
		var aggregated apidiscoveryv2beta1.APIGroupDiscoveryList
		if err := json.Unmarshal(body, &aggregated); err != nil {
			return nil, nil, nil, true, err
		}
		groups, resources, failed := discovery.SplitGroupsAndResourcesV2Beta1(aggregated)
		return groups, resources, failed, true, nil
	}
	return nil, nil, map[schema.GroupVersion]error{}, false, nil
}

func (d *manifestContextDiscovery) downloadLegacy() (*metav1.APIGroupList, map[schema.GroupVersion]*metav1.APIResourceList, map[schema.GroupVersion]error, error) {
	body, contentType, err := d.downloadAggregatedDiscovery("/api")
	if err != nil {
		if kubeerror.IsNotFound(err) {
			return &metav1.APIGroupList{}, map[schema.GroupVersion]*metav1.APIResourceList{}, map[schema.GroupVersion]error{}, nil
		}
		return nil, nil, nil, err
	}
	if groups, resources, failed, aggregated, decErr := d.decodeDiscovery(body, contentType); aggregated || decErr != nil {
		return groups, resources, failed, decErr
	}
	var versions metav1.APIVersions
	if err := json.Unmarshal(body, &versions); err != nil {
		return nil, nil, nil, err
	}
	group := metav1.APIGroup{}
	if len(versions.Versions) != 0 {
		gvs := make([]metav1.GroupVersionForDiscovery, len(versions.Versions))
		for i, v := range versions.Versions {
			gvs[i] = metav1.GroupVersionForDiscovery{GroupVersion: v, Version: v}
		}
		group.Versions = gvs
		group.PreferredVersion = gvs[0]
	}
	return &metav1.APIGroupList{Groups: []metav1.APIGroup{group}}, nil, map[schema.GroupVersion]error{}, nil
}

func (d *manifestContextDiscovery) downloadAPIs() (*metav1.APIGroupList, map[schema.GroupVersion]*metav1.APIResourceList, map[schema.GroupVersion]error, error) {
	body, contentType, err := d.downloadAggregatedDiscovery("/apis")
	if err != nil {
		return nil, nil, nil, err
	}
	if groups, resources, failed, aggregated, decErr := d.decodeDiscovery(body, contentType); aggregated || decErr != nil {
		return groups, resources, failed, decErr
	}
	var groupList metav1.APIGroupList
	if err := json.Unmarshal(body, &groupList); err != nil {
		return nil, nil, nil, err
	}
	return &groupList, nil, map[schema.GroupVersion]error{}, nil
}

func (d *manifestContextDiscovery) GroupsAndMaybeResources() (*metav1.APIGroupList, map[schema.GroupVersion]*metav1.APIResourceList, map[schema.GroupVersion]error, error) {
	groups, resources, failedGVs, err := d.downloadLegacy()
	if err != nil {
		return nil, nil, nil, err
	}
	apiGroups, apiResources, failedAPIs, err := d.downloadAPIs()
	if err != nil {
		return nil, nil, nil, err
	}
	groups.Groups = append(groups.Groups, apiGroups.Groups...)
	if resources != nil && apiResources != nil {
		for gv, list := range apiResources {
			resources[gv] = list
		}
	} else {
		resources = nil
	}
	for gv, gvErr := range failedAPIs {
		failedGVs[gv] = gvErr
	}
	return groups, resources, failedGVs, nil
}

func (d *manifestContextDiscovery) ServerGroups() (*metav1.APIGroupList, error) {
	groups, _, _, err := d.GroupsAndMaybeResources()
	if err != nil {
		return nil, err
	}
	return groups, nil
}

func (d *manifestContextDiscovery) ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error) {
	if len(groupVersion) == 0 {
		return nil, fmt.Errorf("groupVersion shouldn't be empty")
	}
	u := url.URL{}
	if len(d.LegacyPrefix) > 0 && groupVersion == "v1" {
		u.Path = d.LegacyPrefix + "/" + groupVersion
	} else {
		u.Path = "/apis/" + groupVersion
	}
	resources := &metav1.APIResourceList{GroupVersion: groupVersion}
	req := d.RESTClient().Get().AbsPath(u.String())
	err := withTestBackoff(req).Do(d.ctx).Into(resources)
	if err != nil {
		if groupVersion == "v1" && kubeerror.IsNotFound(err) {
			return resources, nil
		}
		return nil, err
	}
	return resources, nil
}

func (d *manifestContextDiscovery) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	var (
		groups    []*metav1.APIGroup
		resources []*metav1.APIResourceList
		err       error
	)
	failures := make(map[schema.GroupVersion]error)
	for range 2 {
		if ctxErr := d.ctx.Err(); ctxErr != nil {
			if err != nil {
				return groups, resources, errors.Join(ctxErr, &discovery.ErrGroupDiscoveryFailed{Groups: failures}, err)
			}
			return nil, nil, ctxErr
		}
		groups, resources, err = discovery.ServerGroupsAndResources(d)
		if err == nil {
			return groups, resources, nil
		}
		var partial *discovery.ErrGroupDiscoveryFailed
		if errors.As(err, &partial) {
			for gv, failure := range partial.Groups {
				if !errors.Is(failure, context.Canceled) && !errors.Is(failure, context.DeadlineExceeded) {
					failures[gv] = failure
				}
			}
		}
		if ctxErr := d.ctx.Err(); ctxErr != nil {
			return groups, resources, errors.Join(ctxErr, &discovery.ErrGroupDiscoveryFailed{Groups: failures}, err)
		}
		if !errors.As(err, &partial) {
			return nil, nil, err
		}
	}
	return groups, resources, err
}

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
