package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"time"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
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
	var lastRefreshErr error
	retryErr := wait.PollUntilContextCancel(c.ctx, 100*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		gv := gvk.GroupVersion()
		if refreshErr := c.refreshMapper(&gv); refreshErr != nil {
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
		candidate, err := c.restMapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if meta.IsNoMatchError(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		mapping = candidate
		return true, nil
	})
	if retryErr != nil {
		return nil, fmt.Errorf("waiting for discovery of %s: %w", gvk, errors.Join(retryErr, lastRefreshErr))
	}
	return mapping, nil
}
