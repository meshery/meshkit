package kubernetes

import (
	"net/http"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestGetObjectFromManifest(t *testing.T) {
	object, unstructuredObject, err := GetObjectFromManifest(`apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
  namespace: default
data:
  key: value`)
	if err != nil {
		t.Fatalf("GetObjectFromManifest() error = %v", err)
	}
	if object.GetObjectKind().GroupVersionKind().Kind != "ConfigMap" {
		t.Errorf("object kind = %q, want ConfigMap", object.GetObjectKind().GroupVersionKind().Kind)
	}
	if unstructuredObject.GetName() != "settings" || unstructuredObject.GetNamespace() != "default" {
		t.Errorf("metadata = %q/%q, want default/settings", unstructuredObject.GetNamespace(), unstructuredObject.GetName())
	}
}

func TestGetObjectFromManifestInvalid(t *testing.T) {
	if _, _, err := GetObjectFromManifest("kind: ["); err == nil {
		t.Error("GetObjectFromManifest() error = nil, want invalid manifest error")
	}
}

func TestCreateNamespaceIfNotExist(t *testing.T) {
	client := fake.NewSimpleClientset()
	if err := createNamespaceIfNotExist(t.Context(), client, "meshery"); err != nil {
		t.Fatalf("createNamespaceIfNotExist() error = %v", err)
	}
	namespace, err := client.CoreV1().Namespaces().Get(t.Context(), "meshery", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("namespace was not created: %v", err)
	}
	if namespace.Name != "meshery" {
		t.Fatalf("namespace name = %q, want meshery", namespace.Name)
	}
	if err := createNamespaceIfNotExist(t.Context(), client, "meshery"); err != nil {
		t.Fatalf("createNamespaceIfNotExist() second call error = %v", err)
	}
	namespaces, err := client.CoreV1().Namespaces().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list namespaces: %v", err)
	}
	if len(namespaces.Items) != 1 || namespaces.Items[0].Name != "meshery" {
		t.Fatalf("namespaces = %v, want exactly meshery", namespaces.Items)
	}
}

func TestApplyManifestCreate(t *testing.T) {
	requests := make(chan string, 16)
	server := newKubernetesAPIServer(t, requests)
	defer server.Close()
	config := rest.Config{Host: server.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatalf("NewForConfig() error = %v", err)
	}
	client := &Client{RestConfig: config, KubeClient: clientset}
	manifest := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: default\ndata:\n  key: value\n")
	if err := client.ApplyManifest(manifest, ApplyOptions{}); err != nil {
		t.Fatalf("ApplyManifest() error = %v", err)
	}
	assertAPIRequestObserved(t, requests, "POST /api/v1/namespaces/default/configmaps")
}

func TestApplyManifestDelete(t *testing.T) {
	requests := make(chan string, 16)
	server := newKubernetesAPIServer(t, requests)
	defer server.Close()
	config := rest.Config{Host: server.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatalf("NewForConfig() error = %v", err)
	}
	client := &Client{RestConfig: config, KubeClient: clientset}
	manifest := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: default\n")
	if err := client.ApplyManifest(manifest, ApplyOptions{Delete: true}); err != nil {
		t.Fatalf("ApplyManifest(delete) error = %v", err)
	}
	assertAPIRequestObserved(t, requests, "DELETE /api/v1/namespaces/default/configmaps/settings")
}

func TestApplyManifestUpdateExisting(t *testing.T) {
	requests := make(chan string, 16)
	server := newKubernetesAPIServerWithConfigMapCreateStatus(t, http.StatusConflict, requests)
	defer server.Close()
	config := rest.Config{Host: server.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatalf("NewForConfig() error = %v", err)
	}
	client := &Client{RestConfig: config, KubeClient: clientset}
	manifest := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: default\ndata:\n  key: updated\n")
	if err := client.ApplyManifest(manifest, ApplyOptions{Update: true}); err != nil {
		t.Fatalf("ApplyManifest(update) error = %v", err)
	}
	assertAPIRequestObserved(t, requests, "POST /api/v1/namespaces/default/configmaps")
	assertAPIRequestObserved(t, requests, "PUT /api/v1/namespaces/default/configmaps/settings")
}

func assertAPIRequestObserved(t *testing.T, requests <-chan string, want string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-requests:
			if got == want {
				return
			}
		case <-timer.C:
			t.Fatalf("request %q was not observed", want)
		}
	}
}
