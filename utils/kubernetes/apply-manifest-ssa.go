package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/cli-runtime/pkg/resource"
	"net/http"
)

// Bind helper and discovery requests to this call without modifying shared clients.
type manifestContextTransport struct {
	ctx  context.Context
	next http.RoundTripper
}

func (t *manifestContextTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(t.ctx, cancel)
	if t.ctx.Err() != nil {
		cancel()
	}
	resp, err := t.next.RoundTrip(req.Clone(ctx))
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	resp.Body = &manifestContextBody{ReadCloser: resp.Body, cleanup: func() { stop(); cancel() }}
	return resp, nil
}

type manifestContextBody struct {
	io.ReadCloser
	cleanup func()
}

func (b *manifestContextBody) Close() error { defer b.cleanup(); return b.ReadCloser.Close() }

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
