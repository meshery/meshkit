package kubernetes

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// This test requires a disposable cluster selected explicitly through MESHKIT_SSA_KUBECONFIG.
func TestApplyManifestSSAIntegration(t *testing.T) {
	path := os.Getenv("MESHKIT_SSA_KUBECONFIG")
	if path == "" {
		t.Skip("set MESHKIT_SSA_KUBECONFIG to a disposable cluster kubeconfig")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{KubeClient: cs, RestConfig: *cfg}
	ctx := context.Background()
	created, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshkit-ssa-test-"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ns := created.Name
	t.Cleanup(func() {
		if err := cs.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("cleaning integration namespace: %v", err)
		}
	})
	manifest := func(env string) []byte {
		return []byte(fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: %s
spec:
  selector:
    matchLabels: {app: web}
  template:
    metadata:
      labels: {app: web}
    spec:
      containers:
      - name: app
        image: nginx:alpine
%s`, ns, env))
	}
	apply := func(doc []byte, o ApplyOptions) {
		t.Helper()
		if err := c.ApplyManifestContext(ctx, doc, o); err != nil {
			t.Fatal(err)
		}
	}
	opts := ApplyOptions{ServerSideApply: true, FieldManager: "manager-a"}
	apply(manifest("        env: [{name: LEGACY, value: present}]"), ApplyOptions{Update: true})
	apply(manifest(""), opts)
	dep, err := cs.AppsV1().Deployments(ns).Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dep.Spec.Template.Spec.Containers[0].Env) != 1 {
		t.Fatal("legacy field lost")
	}
	// Explicitly remove the legacy value, equivalent to kubectl set env ... LEGACY-.
	_, err = cs.AppsV1().Deployments(ns).Patch(ctx, "web", types.StrategicMergePatchType, []byte(`{"spec":{"template":{"spec":{"containers":[{"name":"app","env":[{"name":"LEGACY","$patch":"delete"}]}]}}}}`), metav1.PatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	apply(manifest("        env: [{name: OWNED, value: present}]"), opts)
	dep, err = cs.AppsV1().Deployments(ns).Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	env := dep.Spec.Template.Spec.Containers[0].Env
	if len(env) != 1 || env[0].Name != "OWNED" || env[0].Value != "present" {
		t.Fatalf("SSA did not create OWNED=present: %+v", env)
	}
	apply(manifest(""), opts)
	dep, err = cs.AppsV1().Deployments(ns).Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dep.Spec.Template.Spec.Containers[0].Env) != 0 {
		t.Fatal("owned field not removed")
	}
	cm := func(value string) []byte {
		return []byte(fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shared\n  namespace: %s\ndata:\n  other: %s\n", ns, value))
	}
	apply(cm("b"), ApplyOptions{ServerSideApply: true, FieldManager: "manager-b"})
	// Manager A omits B's data field while adding its own annotation.
	preserve := []byte(fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shared\n  namespace: %s\n  annotations:\n    owned-by-a: present\n", ns))
	apply(preserve, opts)
	apply(preserve, opts)
	shared, err := cs.CoreV1().ConfigMaps(ns).Get(ctx, "shared", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if shared.Data["other"] != "b" {
		t.Fatalf("lost another manager's field: %v", shared.Data)
	}
	err = c.ApplyManifestContext(ctx, cm("a"), opts)
	if !apierrors.IsConflict(err) {
		t.Fatalf("expected conflict, got %v", err)
	}
	opts.ForceConflicts = true
	apply(cm("a"), opts)
	shared, err = cs.CoreV1().ConfigMaps(ns).Get(ctx, "shared", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if shared.Data["other"] != "a" {
		t.Fatalf("force did not update field: %v", shared.Data)
	}
	// Changing both selector and pod labels is internally valid, but the selector
	// remains immutable even when force is enabled.
	immutable := []byte(strings.ReplaceAll(string(manifest("")), "app: web", "app: changed"))
	if err := c.ApplyManifestContext(ctx, immutable, opts); !apierrors.IsInvalid(err) {
		t.Fatalf("force bypassed immutable selector validation: %v", err)
	}
	preview := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: preview\n  namespace: " + ns + "\n")
	apply(preview, ApplyOptions{ServerSideApply: true, DryRun: true})
	_, err = cs.CoreV1().ConfigMaps(ns).Get(ctx, "preview", metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("dry run persisted: %v", err)
	}
	// The generated namespace name gives this absent sibling a unique suffix.
	absentNamespace := ns + "-preview"
	if _, err := cs.CoreV1().Namespaces().Get(ctx, absentNamespace, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("preview namespace must be absent: %v", err)
	}
	missingPreview := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: preview\n  namespace: " + absentNamespace + "\n")
	err = c.ApplyManifestContext(ctx, missingPreview, ApplyOptions{ServerSideApply: true, DryRun: true})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("unexpected missing namespace preview error: %v", err)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, absentNamespace, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("namespace persisted during preview: %v", err)
	}
	if _, err := cs.CoreV1().ConfigMaps(absentNamespace).Get(ctx, "preview", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("resource persisted during preview: %v", err)
	}
}
