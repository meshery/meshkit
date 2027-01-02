package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	v1 "k8s.io/api/core/v1"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer/yaml"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/util/flowcontrol"
)

type ApplyOptions struct {
	Namespace    string
	Update       bool
	Delete       bool
	IgnoreErrors bool
	// ServerSideApply upserts named resources with an apply PATCH, regardless of Update.
	ServerSideApply bool
	// FieldManager identifies the SSA workflow and defaults to meshkit.
	FieldManager string
	// DryRun previews SSA and namespace writes without persistence.
	DryRun bool
	// ForceConflicts explicitly takes ownership of conflicting SSA fields.
	ForceConflicts bool
}

// ApplyManifest applies, updates or deletes resources as specified in ApplyOptions.
// The namespace specified in ApplyOptions is used, if no namespace is specified then
// the namespace from manifest is used.
// If the namespace does not exist, it is created when the credentials allow it,
// unless ApplyOptions.Delete is set.
// Credentials that cannot create namespaces are still allowed through, and the
// resource operation reports whether they can act inside the namespace.
// An update that changes an immutable field returns the API server's error,
// unless ApplyOptions.IgnoreErrors is set.
func (client *Client) ApplyManifest(contents []byte, recvOptions ApplyOptions) error {
	return client.ApplyManifestContext(context.Background(), contents, recvOptions)
}

// ApplyManifestContext applies manifests with cancellation and optional server-side apply.
func (client *Client) ApplyManifestContext(ctx context.Context, contents []byte, recvOptions ApplyOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateApplyOptions(recvOptions); err != nil {
		return err
	}
	manifests := splitManifests(contents)

	// Number the documents that hold something to apply, so an error names the
	// manifest a reader can find in the file rather than a chunk index.
	var (
		kubeClient kubernetes.Interface
		restConfig rest.Config
	)
	if client != nil {
		if client.KubeClient != nil {
			kubeClient = client.KubeClient
		}
		restConfig = client.RestConfig
	}

	if ctx.Done() != nil {
		restConfig.Wrap(func(rt http.RoundTripper) http.RoundTripper { return &manifestContextTransport{ctx: ctx, next: rt} })
		if kubeClient != nil {
			var err error
			kubeClient, err = manifestClientWithContext(ctx, client.KubeClient)
			if err != nil {
				return err
			}
		}
	}
	document := 0
	cache := newManifestHelperCache(kubeClient, restConfig)
	cache.ctx = ctx
	ensuredNamespaces := make(map[string]struct{})

	completedDocument := true
	for _, manifest := range manifests {
		if isEmptyDocument(manifest) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		completedDocument = false
		document++

		// create a fresh options var at each run
		options := recvOptions

		// get the runtime.Object
		object, _, err := GetObjectFromManifest(manifest)
		if err != nil {
			if recvOptions.IgnoreErrors {
				continue
			}

			return fmt.Errorf("document %d: %w", document, err)
		}

		helper, err := cache.helperForObject(object)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return errors.Join(ctxErr, err)
			}
			if recvOptions.IgnoreErrors {
				continue
			}

			return err
		}

		// An explicit namespace takes precedence over the manifest namespace.
		manifestNS, err := meta.NewAccessor().Namespace(object)
		if helper.NamespaceScoped && err == nil && manifestNS != "" {
			if options.Namespace != "" {
				er := meta.NewAccessor().SetNamespace(object, options.Namespace)
				if er != nil {
					if recvOptions.IgnoreErrors {
						continue
					}

					return er
				}
			} else {
				options.Namespace = manifestNS
			}
		}

		if options.ServerSideApply {
			if err = resolveSSAScope(helper, object, recvOptions.Namespace, &options); err != nil {
				if options.IgnoreErrors {
					continue
				}
				return fmt.Errorf("document %d: %w", document, err)
			}
		}
		// Create namespace if it doesnt already exist (at most once per namespace in this ApplyManifest call)
		if helper.NamespaceScoped && options.Namespace != "" && !options.Delete {
			if _, ok := ensuredNamespaces[options.Namespace]; !ok {
				ensureNamespace := createNamespaceIfNotExist
				if options.DryRun {
					ensureNamespace = func(ctx context.Context, k kubernetes.Interface, ns string) error {
						return createNamespaceWithOptions(ctx, k, ns, true)
					}
				}
				if err = ensureNamespace(ctx, kubeClient, options.Namespace); err != nil {
					if recvOptions.IgnoreErrors {
						continue
					}

					return err
				}
				ensuredNamespaces[options.Namespace] = struct{}{}
			}
		}

		if options.ServerSideApply {
			applied, err := applyObjectContext(ctx, helper, options.Namespace, object, options)
			if err != nil {
				if options.IgnoreErrors {
					continue
				}
				name, _ := meta.NewAccessor().Name(object)
				return fmt.Errorf("document %d: %s %s/%s: %w", document, object.GetObjectKind().GroupVersionKind().Kind, options.Namespace, name, err)
			}
			if !options.DryRun && object.GetObjectKind().GroupVersionKind().GroupKind() == (schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}) {
				cache.recordAppliedCRD(applied)
			}
		} else if options.Delete {
			_, err = deleteObject(ctx, helper, options.Namespace, object)
			if err != nil && !kubeerror.IsNotFound(err) {
				if recvOptions.IgnoreErrors {
					continue
				}

				return err
			}
		} else {
			_, err = cache.createManifestObject(helper, options.Namespace, object, options.Update)
			if err != nil && !kubeerror.IsAlreadyExists(err) {
				if recvOptions.IgnoreErrors {
					continue
				}
				return err
			}
		}
		completedDocument = true
	}

	// An ignored error on the final document must not hide cancellation.
	// A completed final operation retains its result if cancellation arrives later.
	if !completedDocument {
		return ctx.Err()
	}
	return nil
}

// splitManifests splits a multi-document YAML stream on Kubernetes document
// separators. Splitting on the literal "\n---\n" missed a separator followed by
// a comment or trailing whitespace, and missed CRLF line endings entirely, so
// every document after the first was dropped without an error.
//
// A separator is a line whose "---" is followed by whitespace or nothing. Text
// after the marker is kept on the line, because "--- {apiVersion: v1, ...}" is
// a document that starts and ends on the marker line. Every line is returned
// exactly once, so a document that cannot be decoded is reported by the caller
// rather than taking the rest of the stream down with it.
func splitManifests(contents []byte) []string {
	var (
		manifests []string
		current   strings.Builder
	)
	flush := func() {
		manifests = append(manifests, current.String())
		current.Reset()
	}

	for _, line := range strings.Split(string(contents), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if rest, ok := strings.CutPrefix(line, "---"); ok && isSeparatorRest(rest) {
			flush()
			// The separator itself is not content, but anything after it is.
			if content := strings.TrimSpace(rest); content != "" && !strings.HasPrefix(content, "#") {
				current.WriteString(line)
				current.WriteString("\n")
			}
			continue
		}

		current.WriteString(line)
		current.WriteString("\n")
	}
	flush()

	return manifests
}

// isSeparatorRest reports whether what follows "---" turns the line into a
// document separator: nothing, whitespace, or whitespace and a comment.
// "----" and "---foo" are content, not separators.
func isSeparatorRest(rest string) bool {
	return rest == "" || rest[0] == ' ' || rest[0] == '\t'
}

// isEmptyDocument reports whether a document has nothing to apply: only
// whitespace and comments. Decoding one fails, and continuing past it is
// correct. Any other document that fails to decode is an error, because
// skipping it reports a deploy that never happened as a success.
func isEmptyDocument(manifest string) bool {
	for _, line := range strings.Split(manifest, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return false
		}
	}
	return true
}

func GetObjectFromManifest(manifest string) (runtime.Object, *unstructured.Unstructured, error) {
	// decode YAML into unstructured.Unstructured
	obj := &unstructured.Unstructured{}
	dec := yaml.NewDecodingSerializer(unstructured.UnstructuredJSONScheme)
	object, _, err := dec.Decode([]byte(manifest), nil, obj)
	if err != nil {
		return nil, obj, ErrApplyManifest(err)
	}
	return object, obj, nil
}

// manifestHelperCache caches API discovery and per-GroupVersion REST clients
// across all documents of a single ApplyManifest call.
type manifestHelperCache struct {
	ctx               context.Context
	kubeClientset     kubernetes.Interface
	restConfig        rest.Config
	restMapper        meta.RESTMapper
	discoveryFailures map[schema.GroupVersion]error
	restClients       map[schema.GroupVersion]rest.Interface
	pendingCRDs       map[schema.GroupKind]map[string]struct{}
	existingCRDs      map[schema.GroupKind]existingCRDRef
}

func newManifestHelperCache(kubeClientset kubernetes.Interface, restConfig rest.Config) *manifestHelperCache {
	return &manifestHelperCache{
		ctx:           context.Background(),
		kubeClientset: kubeClientset,
		restConfig:    restConfig,
		restClients:   make(map[schema.GroupVersion]rest.Interface),
		pendingCRDs:   make(map[schema.GroupKind]map[string]struct{}),
		existingCRDs:  make(map[schema.GroupKind]existingCRDRef),
	}
}

func (c *manifestHelperCache) recordAppliedCRD(obj runtime.Object) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return
	}
	group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
	kind, _, _ := unstructured.NestedString(u.Object, "spec", "names", "kind")
	if group != "" && kind != "" {
		gk := schema.GroupKind{Group: group, Kind: kind}
		delete(c.existingCRDs, gk)
		c.pendingCRDs[gk] = servedCRDVersions(u)
	}
}

func (c *manifestHelperCache) refreshMapper() error {
	if c.kubeClientset == nil {
		return fmt.Errorf("kubernetes client is not initialized")
	}
	groups, resources, err := c.kubeClientset.Discovery().ServerGroupsAndResources()
	if groups == nil || resources == nil {
		return err
	}
	var partial *discovery.ErrGroupDiscoveryFailed
	c.discoveryFailures = nil
	if errors.As(err, &partial) {
		c.discoveryFailures = partial.Groups
	} else if err != nil {
		return err
	}
	byVersion := make(map[string][]metav1.APIResource)
	for _, resourceList := range resources {
		byVersion[resourceList.GroupVersion] = resourceList.APIResources
	}
	groupResources := make([]*restmapper.APIGroupResources, 0, len(groups))
	for _, group := range groups {
		entry := &restmapper.APIGroupResources{Group: *group, VersionedResources: make(map[string][]metav1.APIResource)}
		for _, version := range group.Versions {
			if list, ok := byVersion[version.GroupVersion]; ok {
				entry.VersionedResources[version.Version] = list
			}
		}
		groupResources = append(groupResources, entry)
	}
	c.restMapper = restmapper.NewDiscoveryRESTMapper(groupResources)
	return nil
}

func (c *manifestHelperCache) helperForObject(obj runtime.Object) (*resource.Helper, error) {
	if c.restMapper == nil {
		if err := c.refreshMapper(); err != nil {
			return nil, err
		}
	}

	gvk := obj.GetObjectKind().GroupVersionKind()
	gk := schema.GroupKind{Group: gvk.Group, Kind: gvk.Kind}
	mapping, err := c.restMapper.RESTMapping(gk, gvk.Version)
	if err != nil && meta.IsNoMatchError(err) {
		if _, ok := c.pendingCRDs[gk]; !ok {
			if ref, pending := c.existingCRDs[gk]; pending {
				if readErr := c.resolveExistingCRD(gk, ref); readErr != nil {
					return nil, readErr
				}
			}
		}
		if _, served := c.pendingCRDs[gk][gvk.Version]; served {
			// CRD writes return before establishment and discovery publication.
			// Only retry kinds introduced by this manifest, and honor cancellation.
			mapping, err = c.waitForCRDMapping(gvk)
		}
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			if failure := c.discoveryFailures[gvk.GroupVersion()]; failure != nil {
				return nil, failure
			}
		}
		return nil, err
	}

	gv := mapping.GroupVersionKind.GroupVersion()
	restClient, ok := c.restClients[gv]
	if !ok {
		restClient, err = newRestClientContext(c.ctx, c.restConfig, gv)
		if err != nil {
			return nil, err
		}
		c.restClients[gv] = restClient
	}

	return resource.NewHelper(restClient, mapping), nil
}

func newRestClientContext(ctx context.Context, restConfig rest.Config, gv schema.GroupVersion) (rest.Interface, error) {
	if ctx.Done() != nil {
		limiter := restConfig.RateLimiter
		if limiter == nil {
			qps, burst := restConfig.QPS, restConfig.Burst
			if qps == 0 {
				qps = rest.DefaultQPS
			}
			if burst == 0 {
				burst = rest.DefaultBurst
			}
			if qps > 0 {
				limiter = flowcontrol.NewTokenBucketRateLimiter(qps, burst)
			}
		}
		if limiter != nil {
			restConfig.RateLimiter = &manifestContextRateLimiter{RateLimiter: limiter, ctx: ctx}
		}
	}
	restConfig.ContentConfig = resource.UnstructuredPlusDefaultContentConfig()
	restConfig.GroupVersion = &gv
	if len(gv.Group) == 0 {
		restConfig.APIPath = "/api"
	} else {
		restConfig.APIPath = "/apis"
	}

	return rest.RESTClientFor(&restConfig)
}

func getObjectContext(ctx context.Context, h *resource.Helper, namespace, name string) (runtime.Object, error) {
	req := h.RESTClient.Get().
		NamespaceIfScoped(namespace, h.NamespaceScoped).
		Resource(h.Resource).
		Name(name).
		SubResource(h.Subresource)
	return withTestBackoff(req).Do(ctx).Get()
}

func createResourceContext(ctx context.Context, h *resource.Helper, namespace string, modify bool, obj runtime.Object) (runtime.Object, error) {
	options := &metav1.CreateOptions{}
	if h.ServerDryRun {
		options.DryRun = []string{metav1.DryRunAll}
	}
	if h.FieldManager != "" {
		options.FieldManager = h.FieldManager
	}
	if h.FieldValidation != "" {
		options.FieldValidation = h.FieldValidation
	}
	if modify {
		accessor := meta.NewAccessor()
		if version, err := accessor.ResourceVersion(obj); err == nil && version != "" {
			if err := accessor.SetResourceVersion(obj, ""); err != nil {
				return nil, err
			}
		}
	}
	req := h.RESTClient.Post().
		NamespaceIfScoped(namespace, h.NamespaceScoped).
		Resource(h.Resource).
		VersionedParams(options, metav1.ParameterCodec).
		Body(obj)
	return withTestBackoff(req).Do(ctx).Get()
}

func replaceResourceContext(ctx context.Context, h *resource.Helper, namespace, name string, overwrite bool, obj runtime.Object) (runtime.Object, error) {
	options := &metav1.UpdateOptions{}
	if h.ServerDryRun {
		options.DryRun = []string{metav1.DryRunAll}
	}
	if h.FieldManager != "" {
		options.FieldManager = h.FieldManager
	}
	if h.FieldValidation != "" {
		options.FieldValidation = h.FieldValidation
	}
	accessor := meta.NewAccessor()
	if version, err := accessor.ResourceVersion(obj); err == nil && version == "" && overwrite {
		// Retrieve the current version of the object to overwrite the server object.
		serverObj, getErr := getObjectContext(ctx, h, namespace, name)
		if getErr == nil {
			serverVersion, rvErr := accessor.ResourceVersion(serverObj)
			if rvErr != nil {
				return nil, rvErr
			}
			if rvErr := accessor.SetResourceVersion(obj, serverVersion); rvErr != nil {
				return nil, rvErr
			}
		} else if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, errors.Join(ctxErr, getErr)
		}
	}
	req := h.RESTClient.Put().
		NamespaceIfScoped(namespace, h.NamespaceScoped).
		Resource(h.Resource).
		Name(name).
		SubResource(h.Subresource).
		VersionedParams(options, metav1.ParameterCodec).
		Body(obj)
	return withTestBackoff(req).Do(ctx).Get()
}

func deleteObjectContext(ctx context.Context, h *resource.Helper, namespace, name string, options *metav1.DeleteOptions) (runtime.Object, error) {
	if options == nil {
		options = &metav1.DeleteOptions{}
	}
	if h.ServerDryRun {
		options.DryRun = []string{metav1.DryRunAll}
	}
	req := h.RESTClient.Delete().
		NamespaceIfScoped(namespace, h.NamespaceScoped).
		Resource(h.Resource).
		Name(name).
		Body(options)
	return withTestBackoff(req).Do(ctx).Get()
}

func createObject(ctx context.Context, restHelper *resource.Helper, namespace string, obj runtime.Object, update bool) (runtime.Object, error) {
	name, err := meta.NewAccessor().Name(obj)
	if err != nil {
		return nil, err
	}

	var object runtime.Object
	var er error

	object, err = createResourceContext(ctx, restHelper, namespace, update, obj)
	if err != nil {
		shouldReplace := update && kubeerror.IsAlreadyExists(err)
		if update && !shouldReplace && kubeerror.IsInvalid(err) {
			var existsErr error
			shouldReplace, existsErr = canReplaceAfterInvalidCreate(ctx, restHelper, namespace, name, obj, err)
			if existsErr != nil {
				return nil, existsErr
			}
		}
		if shouldReplace {
			if er = keepJobSelector(ctx, restHelper, namespace, name, obj); er != nil {
				return nil, er
			}
			object, er = replaceObject(ctx, restHelper, namespace, name, obj)
			if er != nil {
				// A redeployed manifest leaves out the clusterIP the API server
				// assigned, so this one is not a change the user asked for.
				if kubeerror.IsInvalid(er) && strings.Contains(er.Error(), "primary clusterIP can not be unset") {
					return object, nil
				}
				return nil, er
			}
			return object, nil
		}

		return nil, err
	}

	return object, nil
}

// Kubernetes can reject a Job selector or a static Service IP before checking
// whether the name is taken. Only replace an object we can confirm exists.
func canReplaceAfterInvalidCreate(ctx context.Context, helper *resource.Helper, namespace, name string, obj runtime.Object, createErr error) (bool, error) {
	kind := obj.GetObjectKind().GroupVersionKind().GroupKind()
	isJob := kind == (schema.GroupKind{Group: "batch", Kind: "Job"})
	if !isJob {
		if kind != (schema.GroupKind{Kind: "Service"}) || name == "" {
			return false, nil
		}
		if !isServiceIPAllocated(createErr) {
			return false, nil
		}
	}

	current, err := getObjectContext(ctx, helper, namespace, name)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, errors.Join(ctxErr, err)
		}
		return false, nil
	}
	if isJob {
		return true, nil
	}

	desired, ok := obj.(*unstructured.Unstructured)
	live, liveOK := current.(*unstructured.Unstructured)
	if !ok || !liveOK || live.GetResourceVersion() == "" {
		return false, nil
	}
	ip, _, _ := unstructured.NestedString(desired.Object, "spec", "clusterIP")
	liveIP, _, _ := unstructured.NestedString(live.Object, "spec", "clusterIP")
	if ip == "" || ip == v1.ClusterIPNone || ip != liveIP {
		return false, nil
	}
	ips, specified, err := unstructured.NestedStringSlice(desired.Object, "spec", "clusterIPs")
	if err != nil {
		return false, nil
	}
	if specified {
		liveIPs, found, err := unstructured.NestedStringSlice(live.Object, "spec", "clusterIPs")
		if err != nil || !found || !slices.Equal(ips, liveIPs) {
			return false, nil
		}
	}
	// Update mode clears the manifest version before POST. Pin the PUT to
	// the Service we just checked so a concurrent change causes a conflict.
	desired.SetResourceVersion(live.GetResourceVersion())
	return true, nil
}

// Kubernetes also uses FieldValueInvalid on spec.clusterIPs for malformed
// IP lists. Only retry a single allocation conflict, never a mixed error.
func isServiceIPAllocated(err error) bool {
	var status kubeerror.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	details := status.Status().Details
	if details == nil || len(details.Causes) != 1 {
		return false
	}
	cause := details.Causes[0]
	return cause.Type == metav1.CauseTypeFieldValueInvalid &&
		(cause.Field == "spec.clusterIPs" || cause.Field == "spec.clusterIP") &&
		strings.Contains(cause.Message, "provided IP is already allocated")
}

// keepJobSelector copies the selector and pod labels the API server generated
// for an existing Job onto the manifest that is about to replace it. Without
// them, replacing a Job with an unchanged manifest is rejected as a change to
// immutable fields. A selector or pod label set in the manifest is kept, and
// only the generated labels it leaves out are copied.
func keepJobSelector(ctx context.Context, restHelper *resource.Helper, namespace, name string, obj runtime.Object) error {
	job, ok := obj.(*unstructured.Unstructured)
	if !ok || job.GroupVersionKind().GroupKind() != (schema.GroupKind{Group: "batch", Kind: "Job"}) {
		return nil
	}
	dropNull(job.Object, "spec", "selector")
	dropNull(job.Object, "spec", "template", "metadata", "labels")
	own, _, err := unstructured.NestedMap(job.Object, "spec", "selector")
	if err != nil {
		return err
	}
	matchLabels, _ := own["matchLabels"].(map[string]interface{})
	matchExpressions, _ := own["matchExpressions"].([]interface{})
	hasOwnSelector := len(matchLabels)+len(matchExpressions) > 0

	current, err := getObjectContext(ctx, restHelper, namespace, name)
	if err != nil {
		return err
	}
	live, ok := current.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	selector, found, err := unstructured.NestedMap(live.Object, "spec", "selector")
	if err != nil || !found {
		return err
	}
	// With a manual selector the pod labels are the user's own, not generated.
	if manual, _, _ := unstructured.NestedBool(live.Object, "spec", "manualSelector"); manual {
		return nil
	}
	liveLabels, _, err := unstructured.NestedStringMap(live.Object, "spec", "template", "metadata", "labels")
	if err != nil {
		return err
	}
	labels, _, err := unstructured.NestedMap(job.Object, "spec", "template", "metadata", "labels")
	if err != nil {
		return err
	}
	if labels == nil {
		labels = map[string]interface{}{}
	}
	for _, key := range []string{"controller-uid", "job-name", "batch.kubernetes.io/controller-uid", "batch.kubernetes.io/job-name"} {
		value, ok := liveLabels[key]
		if _, set := labels[key]; ok && !set {
			labels[key] = value
		}
	}
	if err := unstructured.SetNestedMap(job.Object, labels, "spec", "template", "metadata", "labels"); err != nil {
		return err
	}
	if hasOwnSelector {
		return nil
	}
	return unstructured.SetNestedMap(job.Object, selector, "spec", "selector")
}

// dropNull removes the first null key along path, so it reads as left out.
func dropNull(object map[string]interface{}, path ...string) {
	for _, key := range path {
		value, found := object[key]
		if found && value == nil {
			delete(object, key)
			return
		}
		next, ok := value.(map[string]interface{})
		if !ok {
			return
		}
		object = next
	}
}

func deleteObject(ctx context.Context, restHelper *resource.Helper, namespace string, obj runtime.Object) (runtime.Object, error) {
	name, err := meta.NewAccessor().Name(obj)
	if err != nil {
		return nil, err
	}

	// Without a policy the API server deletes a Job or a ReplicationController but keeps its pods running.
	background := metav1.DeletePropagationBackground

	return deleteObjectContext(ctx, restHelper, namespace, name, &metav1.DeleteOptions{PropagationPolicy: &background})
}

func createNamespaceIfNotExist(ctx context.Context, kubeClientset kubernetes.Interface, namespace string) error {
	return createNamespaceWithOptions(ctx, kubeClientset, namespace, false)
}

func createNamespaceWithOptions(ctx context.Context, kubeClientset kubernetes.Interface, namespace string, dryRun bool) error {
	if namespace == "" {
		return nil
	}
	if kubeClientset == nil {
		return fmt.Errorf("kubernetes client is not initialized")
	}

	nsSpec := &v1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
	opts := metav1.CreateOptions{}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	_, err := kubeClientset.CoreV1().Namespaces().Create(ctx, nsSpec, opts)
	if err == nil || kubeerror.IsAlreadyExists(err) {
		return nil
	}
	// Namespace-scoped credentials cannot create namespaces at cluster scope,
	// even when the namespace exists and they can create resources inside it.
	// Let the resource operation that follows report the real error
	// instead of blocking every manifest on this pre-step.
	if kubeerror.IsForbidden(err) {
		return nil
	}
	return err
}
