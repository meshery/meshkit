package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"time"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/discovery"
)

func servedCRDVersions(crd *unstructured.Unstructured) map[string]struct{} {
	served := make(map[string]struct{})
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	for _, version := range versions {
		entry, ok := version.(map[string]interface{})
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(entry, "name")
		enabled, _, _ := unstructured.NestedBool(entry, "served")
		if name != "" && enabled {
			served[name] = struct{}{}
		}
	}
	// Older v1beta1 manifests can declare their served version through spec.version.
	if len(versions) == 0 {
		legacy, _, _ := unstructured.NestedString(crd.Object, "spec", "version")
		if legacy != "" {
			served[legacy] = struct{}{}
		}
	}
	return served
}

func (c *manifestHelperCache) waitForCRDMapping(gvk schema.GroupVersionKind) (*meta.RESTMapping, error) {
	var mapping *meta.RESTMapping
	lastRefreshErr := c.discoveryFailures[gvk.GroupVersion()]
	if kubeerror.IsUnauthorized(lastRefreshErr) || kubeerror.IsForbidden(lastRefreshErr) || kubeerror.IsBadRequest(lastRefreshErr) {
		return nil, lastRefreshErr
	}
	retryErr := wait.PollUntilContextCancel(c.ctx, 100*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		refreshErr := c.refreshMapper()
		if refreshErr == nil {
			candidate, err := c.restMapper.RESTMapping(gvk.GroupKind(), gvk.Version)
			if !meta.IsNoMatchError(err) {
				mapping = candidate
				return err == nil, err
			}
			refreshErr = c.discoveryFailures[gvk.GroupVersion()]
		}
		var partial *discovery.ErrGroupDiscoveryFailed
		if errors.As(refreshErr, &partial) {
			refreshErr = partial.Groups[gvk.GroupVersion()]
		}
		if refreshErr != nil {
			if kubeerror.IsUnauthorized(refreshErr) || kubeerror.IsForbidden(refreshErr) || kubeerror.IsBadRequest(refreshErr) {
				return false, refreshErr
			}
			// Keep a real failure that arrives with cancellation. An interrupted refresh
			// reporting only a context error must not replace the preceding diagnostic.
			if ctx.Err() == nil || (!errors.Is(refreshErr, context.Canceled) && !errors.Is(refreshErr, context.DeadlineExceeded)) {
				lastRefreshErr = refreshErr
			}
			if err := ctx.Err(); err != nil {
				return false, err
			}
			return false, nil
		}
		return false, nil
	})
	if retryErr != nil {
		return nil, fmt.Errorf("waiting for discovery of %s: %w", gvk, errors.Join(retryErr, lastRefreshErr))
	}
	return mapping, nil
}

type existingCRDRef struct {
	helper    *resource.Helper
	namespace string
	name      string
}

func (c *manifestHelperCache) recordExistingCRD(helper *resource.Helper, namespace, name string, obj runtime.Object) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return
	}
	group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
	kind, _, _ := unstructured.NestedString(u.Object, "spec", "names", "kind")
	if group == "" || kind == "" {
		return
	}
	gk := schema.GroupKind{Group: group, Kind: kind}
	if _, ok := c.pendingCRDs[gk]; ok {
		return
	}
	c.existingCRDs[gk] = existingCRDRef{
		helper:    helper,
		namespace: namespace,
		name:      name,
	}
}

func (c *manifestHelperCache) resolveExistingCRD(gk schema.GroupKind, ref existingCRDRef) error {
	live, err := getObjectContext(c.ctx, ref.helper, ref.namespace, ref.name)
	if err != nil {
		return err
	}
	if u, ok := live.(*unstructured.Unstructured); ok {
		c.pendingCRDs[gk] = servedCRDVersions(u)
	}
	delete(c.existingCRDs, gk)
	return nil
}

// A create-only redeploy may name versions that were never installed. Record the
// existing CRD reference and defer reading its live served versions until a later
// document encounters a missing discovery mapping for that kind.
func (c *manifestHelperCache) createManifestObject(helper *resource.Helper, namespace string, obj runtime.Object, update bool) (runtime.Object, error) {
	applied, err := createObject(c.ctx, helper, namespace, obj, update)
	if obj.GetObjectKind().GroupVersionKind().GroupKind() != (schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}) {
		return applied, err
	}
	if kubeerror.IsAlreadyExists(err) {
		name, nameErr := meta.NewAccessor().Name(obj)
		if nameErr != nil {
			return nil, nameErr
		}
		c.recordExistingCRD(helper, namespace, name, obj)
	} else if err == nil {
		c.recordAppliedCRD(applied)
	}
	return applied, err
}
