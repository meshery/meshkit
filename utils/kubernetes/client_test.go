package kubernetes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectKubeConfigReturnsExplicitKubeconfigError(t *testing.T) {
	const invalidProxyURL = "://invalid-proxy"
	kubeconfig := []byte(`apiVersion: v1
kind: Config
clusters:
- name: test-cluster
  cluster:
    server: https://cluster.example.com
    proxy-url: "://invalid-proxy"
contexts:
- name: test-context
  context:
    cluster: test-cluster
    user: test-user
current-context: test-context
users:
- name: test-user
  user:
    token: test-token
`)

	kubeconfigPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(kubeconfigPath, kubeconfig, 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", kubeconfigPath, err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	t.Setenv("KUBECONFIG", kubeconfigPath)

	_, _, err := detectKubeConfig(nil)
	if err == nil {
		t.Fatal("detectKubeConfig() error = nil, want invalid explicit kubeconfig error")
	}
	if !strings.Contains(err.Error(), invalidProxyURL) {
		t.Fatalf("detectKubeConfig() error = %q, want error for explicit proxy %q", err, invalidProxyURL)
	}
}

func TestProcessConfigUnsupportedType(t *testing.T) {
	cases := []struct {
		name       string
		kubeConfig interface{}
		wantType   string
	}{
		{name: "nil", kubeConfig: nil, wantType: "<nil>"},
		{name: "int", kubeConfig: 42, wantType: "int"},
		{name: "struct", kubeConfig: struct{}{}, wantType: "struct {}"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, data, err := ProcessConfig(tc.kubeConfig, "")
			if err == nil {
				t.Fatalf("ProcessConfig(%T) error = nil, want unsupported type error", tc.kubeConfig)
			}
			if cfg != nil || data != nil {
				t.Fatalf("ProcessConfig(%T) = (%v, %v), want (nil, nil)", tc.kubeConfig, cfg, data)
			}
			if !strings.Contains(err.Error(), "unsupported kubeConfig type "+tc.wantType) {
				t.Fatalf("ProcessConfig(%T) error = %q, want substring %q", tc.kubeConfig, err.Error(), tc.wantType)
			}
		})
	}
}
