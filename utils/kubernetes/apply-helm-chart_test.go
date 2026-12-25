package kubernetes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/kube"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
)

func TestWithHelmSQLConnectionStringRestoresExistingValue(t *testing.T) {
	t.Setenv(helmDriverSQLConnectionStringEnv, "existing-value")

	err := withHelmSQLConnectionString("temporary-value", func() error {
		if got := os.Getenv(helmDriverSQLConnectionStringEnv); got != "temporary-value" {
			t.Fatalf("SQL connection string during initialization = %q, want %q", got, "temporary-value")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("withHelmSQLConnectionString() error = %v", err)
	}
	if got := os.Getenv(helmDriverSQLConnectionStringEnv); got != "existing-value" {
		t.Fatalf("restored SQL connection string = %q, want %q", got, "existing-value")
	}
}

func TestWithHelmSQLConnectionStringRestoresAfterInitializationError(t *testing.T) {
	t.Setenv(helmDriverSQLConnectionStringEnv, "existing-value")
	wantErr := errors.New("initialization failed")

	err := withHelmSQLConnectionString("temporary-value", func() error {
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("withHelmSQLConnectionString() error = %v, want %v", err, wantErr)
	}
	if got := os.Getenv(helmDriverSQLConnectionStringEnv); got != "existing-value" {
		t.Fatalf("restored SQL connection string = %q, want %q", got, "existing-value")
	}
}

func TestWithHelmSQLConnectionStringChecksSetenvError(t *testing.T) {
	called := false
	err := withHelmSQLConnectionString("invalid\x00value", func() error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("withHelmSQLConnectionString() error = nil, want invalid environment value error")
	}
	if called {
		t.Fatal("initializer was called after os.Setenv failed")
	}
}

func TestCreateHelmActionConfigDoesNotSetSQLConnectionStringForNonSQLDriver(t *testing.T) {
	t.Setenv(helmDriverSQLConnectionStringEnv, "existing-value")

	_, err := (&Client{}).createHelmActionConfig(ApplyHelmChartConfig{
		HelmDriver:          Secret,
		SQLConnectionString: "unused-sensitive-value",
	}, nil)
	if err != nil {
		t.Fatalf("createHelmActionConfig() error = %v", err)
	}
	if got := os.Getenv(helmDriverSQLConnectionStringEnv); got != "existing-value" {
		t.Fatalf("SQL connection string = %q, want unchanged value %q", got, "existing-value")
	}
}

func createTestChartArchive(t *testing.T, chartName, version string) []byte {
	return createTestChartArchiveWithConfigMap(t, chartName, version, true)
}

func createTestChartArchiveWithConfigMap(t *testing.T, chartName, version string, includeConfigMap bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	chartYAML := fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\ntype: application\n", chartName, version)
	cmYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: test-cm\ndata:\n  key: value\n"

	files := []struct {
		name string
		body string
	}{
		{name: chartName + "/Chart.yaml", body: chartYAML},
	}
	if includeConfigMap {
		files = append(files, struct {
			name string
			body string
		}{name: chartName + "/templates/configmap.yaml", body: cmYAML})
	}

	for _, file := range files {
		hdr := &tar.Header{
			Name: file.name,
			Mode: 0644,
			Size: int64(len(file.body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write tar header: %v", err)
		}
		if _, err := tw.Write([]byte(file.body)); err != nil {
			t.Fatalf("failed to write tar body: %v", err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("failed to close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("failed to close gzip writer: %v", err)
	}

	return buf.Bytes()
}

type upgradeTestKubeClient struct {
	kubefake.PrintingKubeClient
	restClient resource.RESTClient
	keepPolicy bool
}

func (c *upgradeTestKubeClient) Build(reader io.Reader, _ bool) (kube.ResourceList, error) {
	manifest, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(manifest), "kind: ConfigMap") {
		return nil, nil
	}

	annotations := map[string]interface{}{}
	if c.keepPolicy {
		annotations[kube.ResourcePolicyAnno] = kube.KeepPolicy
	}
	metadata := map[string]interface{}{
		"name":      "test-cm",
		"namespace": "default",
	}
	if len(annotations) > 0 {
		metadata["annotations"] = annotations
	}

	return kube.ResourceList{{
		Name:      "test-cm",
		Namespace: "default",
		Client:    c.restClient,
		Mapping: &meta.RESTMapping{
			GroupVersionKind: schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"},
			Resource:         schema.GroupVersionResource{Version: "v1", Resource: "configmaps"},
			Scope:            meta.RESTScopeNamespace,
		},
		Object: &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   metadata,
		}},
	}}, nil
}

func (c *upgradeTestKubeClient) Update(original, target kube.ResourceList, _ bool) (*kube.Result, error) {
	for _, info := range original.Difference(target) {
		objectMeta, err := meta.Accessor(info.Object)
		if err == nil && objectMeta.GetAnnotations()[kube.ResourcePolicyAnno] == kube.KeepPolicy {
			continue
		}
		_, _ = resource.NewHelper(info.Client, info.Mapping).DeleteWithOptions(info.Namespace, info.Name, &metav1.DeleteOptions{})
	}
	return &kube.Result{}, nil
}

func (c *upgradeTestKubeClient) Get(resources kube.ResourceList, _ bool) (map[string][]runtime.Object, error) {
	return make(map[string][]runtime.Object), nil
}

type upgradeTestAPI struct {
	mu                sync.Mutex
	resourcePresent   bool
	deleteForbidden   bool
	getForbidden      bool
	keepPolicy        bool
	deletionTimestamp string
	deleteRequests    int
}

func (api *upgradeTestAPI) snapshot() (bool, int) {
	api.mu.Lock()
	defer api.mu.Unlock()
	return api.resourcePresent, api.deleteRequests
}

func TestApplyHelmChart_InMemoryUpgradeForbiddenDelete(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true, deleteForbidden: true}
	err := applyInMemoryUpgradeRemovingConfigMap(t, api)
	if err == nil {
		t.Fatal("ApplyHelmChart() error = nil, want forbidden DELETE failure for surviving ConfigMap test-cm")
	}
	if !strings.Contains(err.Error(), "test-cm") {
		t.Fatalf("ApplyHelmChart() error = %v, want it to identify surviving ConfigMap test-cm", err)
	}
	if present, deletes := api.snapshot(); !present || deletes != 1 {
		t.Fatalf("fake API state after forbidden DELETE = present %t, DELETE requests %d; want true and 1", present, deletes)
	}
}

func TestApplyHelmChart_InMemoryUpgradeSuccessfulDelete(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true}
	if err := applyInMemoryUpgradeRemovingConfigMap(t, api); err != nil {
		t.Fatalf("ApplyHelmChart() upgrade with successful DELETE returned error: %v", err)
	}
	if present, deletes := api.snapshot(); present || deletes != 1 {
		t.Fatalf("fake API state after successful DELETE = present %t, DELETE requests %d; want false and 1", present, deletes)
	}
}

func TestApplyHelmChart_InMemoryUpgradeKeepPolicy(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true, keepPolicy: true}
	if err := applyInMemoryUpgradeRemovingConfigMap(t, api); err != nil {
		t.Fatalf("ApplyHelmChart() upgrade removing a keep-policy resource returned error: %v", err)
	}
	if present, deletes := api.snapshot(); !present || deletes != 0 {
		t.Fatalf("fake API state after keep-policy upgrade = present %t, DELETE requests %d; want true and 0", present, deletes)
	}
}

func TestApplyHelmChart_InMemoryUpgradeTerminatingResource(t *testing.T) {
	api := &upgradeTestAPI{
		resourcePresent:   true,
		deleteForbidden:   true,
		deletionTimestamp: "2026-12-24T00:00:00Z",
	}
	if err := applyInMemoryUpgradeRemovingConfigMap(t, api); err != nil {
		t.Fatalf("ApplyHelmChart() upgrade with a terminating resource returned error: %v", err)
	}
}

func TestApplyHelmChart_InMemoryUpgradeLookupForbidden(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true, deleteForbidden: true, getForbidden: true}
	err := applyInMemoryUpgradeRemovingConfigMap(t, api)
	if err == nil {
		t.Fatal("ApplyHelmChart() error = nil, want error when deletion status cannot be verified")
	}
	if !strings.Contains(err.Error(), "unable to verify deletion") || !strings.Contains(err.Error(), "test-cm") {
		t.Fatalf("ApplyHelmChart() error = %v, want a verification error identifying test-cm", err)
	}
}

func applyInMemoryUpgradeRemovingConfigMap(t *testing.T, testAPI *upgradeTestAPI) error {
	t.Helper()

	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)
	manifest := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: test-cm\n  namespace: default\n"
	if testAPI.keepPolicy {
		manifest += "  annotations:\n    helm.sh/resource-policy: keep\n"
	}
	existingRel := &release.Release{
		Name:      "testchart",
		Namespace: "default",
		Version:   1,
		Manifest:  manifest,
		Info: &release.Info{
			Status: release.StatusDeployed,
		},
		Chart: &chart.Chart{
			Metadata: &chart.Metadata{
				Name:    "testchart",
				Version: "0.1.0",
				Type:    "application",
			},
		},
	}
	if err := memStorage.Create(existingRel); err != nil {
		t.Fatalf("failed to seed existing release: %v", err)
	}

	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		testAPI.mu.Lock()
		defer testAPI.mu.Unlock()
		switch r.Method {
		case http.MethodDelete:
			testAPI.deleteRequests++
			if testAPI.deleteForbidden {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","message":"configmaps \"test-cm\" is forbidden: cannot delete","code":403}`)
				return
			}
			testAPI.resourcePresent = false
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Success","code":200}`)
		case http.MethodGet:
			if testAPI.getForbidden {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","message":"configmaps \"test-cm\" is forbidden: cannot get","code":403}`)
				return
			}
			if !testAPI.resourcePresent {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"NotFound","message":"configmaps \"test-cm\" not found","code":404}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			object := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"test-cm","namespace":"default"`
			if testAPI.deletionTimestamp != "" {
				object += `,"deletionTimestamp":"` + testAPI.deletionTimestamp + `"`
			}
			_, _ = io.WriteString(w, object+`}}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(apiServer.Close)

	apiClient, err := rest.RESTClientFor(&rest.Config{
		Host:    apiServer.URL,
		APIPath: "/api",
		ContentConfig: rest.ContentConfig{
			GroupVersion:         &schema.GroupVersion{Version: "v1"},
			NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
		},
	})
	if err != nil {
		t.Fatalf("failed to create fake Kubernetes API client: %v", err)
	}
	kubeClient := &upgradeTestKubeClient{
		PrintingKubeClient: kubefake.PrintingKubeClient{Out: io.Discard},
		restClient:         apiClient,
		keepPolicy:         testAPI.keepPolicy,
	}
	actionConfig := &action.Configuration{
		Releases:     memStorage,
		KubeClient:   kubeClient,
		Capabilities: chartutil.DefaultCapabilities,
		Log:          func(format string, v ...interface{}) {},
	}

	orig := newHelmActionConfig
	t.Cleanup(func() { newHelmActionConfig = orig })
	newHelmActionConfig = func(c *Client, cfg ApplyHelmChartConfig, getter genericclioptions.RESTClientGetter) (*action.Configuration, error) {
		return actionConfig, nil
	}

	chartData := createTestChartArchiveWithConfigMap(t, "testchart", "0.2.0", false)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chartData)
	}))
	t.Cleanup(ts.Close)

	client := &Client{}
	return client.ApplyHelmChart(ApplyHelmChartConfig{
		URL:              ts.URL + "/testchart-0.2.0.tgz",
		DownloadLocation: t.TempDir(),
		Action:           UPGRADE,
		Namespace:        "default",
	})
}

func TestSetKubeClientNamespace(t *testing.T) {
	t.Run("sets namespace on real kube.Client", func(t *testing.T) {
		kc := kube.New(genericclioptions.NewConfigFlags(false))
		actionConfig := &action.Configuration{
			KubeClient: kc,
		}
		setKubeClientNamespace(actionConfig, "custom-namespace")
		if kc.Namespace != "custom-namespace" {
			t.Fatalf("kc.Namespace = %q, want %q", kc.Namespace, "custom-namespace")
		}
	})

	t.Run("safely handles nil action configuration", func(t *testing.T) {
		setKubeClientNamespace(nil, "custom-namespace")
	})

	t.Run("does nothing for empty namespace", func(t *testing.T) {
		kc := kube.New(genericclioptions.NewConfigFlags(false))
		kc.Namespace = "existing-namespace"
		actionConfig := &action.Configuration{
			KubeClient: kc,
		}
		setKubeClientNamespace(actionConfig, "")
		if kc.Namespace != "existing-namespace" {
			t.Fatalf("kc.Namespace = %q, want unchanged %q", kc.Namespace, "existing-namespace")
		}
	})

	t.Run("safely leaves fake and non-concrete KubeClient unchanged", func(t *testing.T) {
		fakeClient := &kubefake.PrintingKubeClient{Out: io.Discard}
		actionConfig := &action.Configuration{
			KubeClient: fakeClient,
		}
		setKubeClientNamespace(actionConfig, "custom-namespace")
		if actionConfig.KubeClient != fakeClient {
			t.Fatal("expected KubeClient reference to be unchanged")
		}
	})
}

func TestApplyHelmChart_InMemoryInstallSuccess(t *testing.T) {
	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)
	actionConfig := &action.Configuration{
		Releases:     memStorage,
		KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
		Capabilities: chartutil.DefaultCapabilities,
		Log:          func(format string, v ...interface{}) {},
	}

	orig := newHelmActionConfig
	t.Cleanup(func() { newHelmActionConfig = orig })
	newHelmActionConfig = func(c *Client, cfg ApplyHelmChartConfig, getter genericclioptions.RESTClientGetter) (*action.Configuration, error) {
		return actionConfig, nil
	}

	chartData := createTestChartArchive(t, "testchart", "0.1.0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chartData)
	}))
	t.Cleanup(ts.Close)

	client := &Client{}
	err := client.ApplyHelmChart(ApplyHelmChartConfig{
		URL:              ts.URL + "/testchart-0.1.0.tgz",
		DownloadLocation: t.TempDir(),
		Action:           INSTALL,
		Namespace:        "default",
	})
	if err != nil {
		t.Fatalf("ApplyHelmChart() unexpected error: %v", err)
	}

	rel, err := memStorage.Get("testchart", 1)
	if err != nil {
		t.Fatalf("failed to retrieve installed release from storage: %v", err)
	}
	if rel.Name != "testchart" {
		t.Fatalf("installed release name = %q, want %q", rel.Name, "testchart")
	}
}

func TestApplyHelmChart_InMemoryInstallFailure(t *testing.T) {
	createErr := errors.New("simulated cluster failure during create")
	failingClient := &kubefake.FailingKubeClient{
		CreateError: createErr,
	}
	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)
	actionConfig := &action.Configuration{
		Releases:     memStorage,
		KubeClient:   failingClient,
		Capabilities: chartutil.DefaultCapabilities,
		Log:          func(format string, v ...interface{}) {},
	}

	orig := newHelmActionConfig
	t.Cleanup(func() { newHelmActionConfig = orig })
	newHelmActionConfig = func(c *Client, cfg ApplyHelmChartConfig, getter genericclioptions.RESTClientGetter) (*action.Configuration, error) {
		return actionConfig, nil
	}

	chartData := createTestChartArchive(t, "testchart", "0.1.0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chartData)
	}))
	t.Cleanup(ts.Close)

	client := &Client{}
	err := client.ApplyHelmChart(ApplyHelmChartConfig{
		URL:              ts.URL + "/testchart-0.1.0.tgz",
		DownloadLocation: t.TempDir(),
		Action:           INSTALL,
		CreateNamespace:  true,
		Namespace:        "default",
	})
	if err == nil {
		t.Fatal("expected ApplyHelmChart() to fail with create error, got nil")
	}
	if !strings.Contains(err.Error(), "simulated cluster failure during create") {
		t.Fatalf("error = %v, want error containing simulated failure", err)
	}
}

func TestApplyHelmChart_InMemoryUpgrade(t *testing.T) {
	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)

	existingRel := &release.Release{
		Name:      "testchart",
		Namespace: "default",
		Version:   1,
		Info: &release.Info{
			Status: release.StatusDeployed,
		},
		Chart: &chart.Chart{
			Metadata: &chart.Metadata{
				Name:    "testchart",
				Version: "0.1.0",
				Type:    "application",
			},
		},
	}
	if err := memStorage.Create(existingRel); err != nil {
		t.Fatalf("failed to seed existing release: %v", err)
	}

	actionConfig := &action.Configuration{
		Releases:     memStorage,
		KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
		Capabilities: chartutil.DefaultCapabilities,
		Log:          func(format string, v ...interface{}) {},
	}

	orig := newHelmActionConfig
	t.Cleanup(func() { newHelmActionConfig = orig })
	newHelmActionConfig = func(c *Client, cfg ApplyHelmChartConfig, getter genericclioptions.RESTClientGetter) (*action.Configuration, error) {
		return actionConfig, nil
	}

	chartData := createTestChartArchive(t, "testchart", "0.2.0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chartData)
	}))
	t.Cleanup(ts.Close)

	client := &Client{}
	err := client.ApplyHelmChart(ApplyHelmChartConfig{
		URL:                ts.URL + "/testchart-0.2.0.tgz",
		DownloadLocation:   t.TempDir(),
		Action:             INSTALL,
		UpgradeIfInstalled: true,
		Namespace:          "default",
	})
	if err != nil {
		t.Fatalf("ApplyHelmChart() upgrade unexpected error: %v", err)
	}

	rel, err := memStorage.Get("testchart", 2)
	if err != nil {
		t.Fatalf("failed to retrieve upgraded revision 2: %v", err)
	}
	if rel.Chart.Metadata.Version != "0.2.0" {
		t.Fatalf("upgraded chart version = %q, want %q", rel.Chart.Metadata.Version, "0.2.0")
	}
}

func TestApplyHelmChart_InMemoryUninstall(t *testing.T) {
	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)

	existingRel := &release.Release{
		Name:      "testchart",
		Namespace: "default",
		Version:   1,
		Info: &release.Info{
			Status: release.StatusDeployed,
		},
		Chart: &chart.Chart{
			Metadata: &chart.Metadata{
				Name:    "testchart",
				Version: "0.1.0",
				Type:    "application",
			},
		},
	}
	if err := memStorage.Create(existingRel); err != nil {
		t.Fatalf("failed to seed existing release: %v", err)
	}

	actionConfig := &action.Configuration{
		Releases:     memStorage,
		KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
		Capabilities: chartutil.DefaultCapabilities,
		Log:          func(format string, v ...interface{}) {},
	}

	orig := newHelmActionConfig
	t.Cleanup(func() { newHelmActionConfig = orig })
	newHelmActionConfig = func(c *Client, cfg ApplyHelmChartConfig, getter genericclioptions.RESTClientGetter) (*action.Configuration, error) {
		return actionConfig, nil
	}

	chartData := createTestChartArchive(t, "testchart", "0.1.0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chartData)
	}))
	t.Cleanup(ts.Close)

	client := &Client{}
	err := client.ApplyHelmChart(ApplyHelmChartConfig{
		URL:              ts.URL + "/testchart-0.1.0.tgz",
		DownloadLocation: t.TempDir(),
		Action:           UNINSTALL,
		Namespace:        "default",
	})
	if err != nil {
		t.Fatalf("ApplyHelmChart() uninstall unexpected error: %v", err)
	}

	_, err = memStorage.Get("testchart", 1)
	if !errors.Is(err, driver.ErrReleaseNotFound) {
		t.Fatalf("expected release to be purged (ErrReleaseNotFound), got %v", err)
	}
}
