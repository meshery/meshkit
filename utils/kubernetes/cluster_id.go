package kubernetes

import (
	"context"
	stderrors "errors"
	"reflect"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// GetClusterID returns the UID of the kube-system namespace as the canonical
// cluster identifier. It does not cache the result; callers that probe live
// reachability should use GetClusterID directly.
func GetClusterID(ctx context.Context, client kubernetes.Interface) (string, error) {
	if client == nil || isNilClient(client) {
		return "", ErrGetClusterID(stderrors.New("kubernetes client is nil"))
	}

	ns, err := client.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return "", stderrors.Join(ErrGetClusterID(err), err)
	}

	uid := string(ns.GetUID())
	if uid == "" {
		return "", ErrGetClusterID(stderrors.New("kube-system namespace has an empty UID"))
	}

	return uid, nil
}

func isNilClient(client kubernetes.Interface) bool {
	value := reflect.ValueOf(client)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// ClusterID returns and caches the cluster's kube-system namespace UID for
// this Client. The network lookup runs without holding the mutex, and failed
// lookups are not cached so subsequent calls can retry.
func (c *Client) ClusterID(ctx context.Context) (string, error) {
	if c == nil || c.KubeClient == nil {
		return "", ErrGetClusterID(stderrors.New("kubernetes client is nil"))
	}

	c.clusterIDMu.Lock()
	cached := c.clusterID
	c.clusterIDMu.Unlock()
	if cached != "" {
		return cached, nil
	}

	id, err := GetClusterID(ctx, c.KubeClient)
	if err != nil {
		return "", err
	}

	c.clusterIDMu.Lock()
	if c.clusterID == "" {
		c.clusterID = id
	}
	cached = c.clusterID
	c.clusterIDMu.Unlock()

	return cached, nil
}
