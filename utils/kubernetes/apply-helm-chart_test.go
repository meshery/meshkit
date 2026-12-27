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
	"path/filepath"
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
	restClient       resource.RESTClient
	storedKeepPolicy bool
	resourceNames    []string
}

func (c *upgradeTestKubeClient) Build(reader io.Reader, _ bool) (kube.ResourceList, error) {
	manifest, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(manifest), "kind: ConfigMap") {
		return nil, nil
	}

	resourceNames := c.resourceNames
	if len(resourceNames) == 0 {
		resourceNames = []string{"test-cm"}
	}
	annotations := map[string]interface{}{}
	if c.storedKeepPolicy {
		annotations[kube.ResourcePolicyAnno] = kube.KeepPolicy
	}

	resources := make(kube.ResourceList, 0, len(resourceNames))
	for _, name := range resourceNames {
		metadata := map[string]interface{}{
			"name":      name,
			"namespace": "default",
		}
		if len(annotations) > 0 {
			metadata["annotations"] = annotations
		}
		resources = append(resources, &resource.Info{
			Name:      name,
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
		})
	}
	return resources, nil
}

func (c *upgradeTestKubeClient) Update(original, target kube.ResourceList, _ bool) (*kube.Result, error) {
	_, _ = c.Delete(original.Difference(target))
	return &kube.Result{}, nil
}

func (c *upgradeTestKubeClient) Delete(resources kube.ResourceList) (*kube.Result, []error) {
	result := &kube.Result{}
	var errs []error
	for _, info := range resources {
		if err := info.Get(); err == nil {
			objectMeta, err := meta.Accessor(info.Object)
			if err == nil && objectMeta.GetAnnotations()[kube.ResourcePolicyAnno] == kube.KeepPolicy {
				continue
			}
		}

		_, err := resource.NewHelper(info.Client, info.Mapping).DeleteWithOptions(info.Namespace, info.Name, &metav1.DeleteOptions{})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		result.Deleted = append(result.Deleted, info)
	}
	if len(errs) > 0 {
		return result, errs
	}
	return result, nil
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
	liveHook          bool
	storedKeepPolicy  bool
	getForbiddenName  string
	survivorName      string
	resourceNames     []string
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
		t.Fatalf("fake API state after live keep-policy upgrade = present %t, DELETE requests %d; want true and 0", present, deletes)
	}
}

func TestApplyHelmChart_InMemoryUpgradeLiveHookExcluded(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true, liveHook: true, deleteForbidden: true}
	if err := applyInMemoryUpgradeRemovingConfigMap(t, api); err != nil {
		t.Fatalf("ApplyHelmChart() upgrade encountering live hook returned error: %v", err)
	}
	if present, deletes := api.snapshot(); !present || deletes != 1 {
		t.Fatalf("fake API state after live-hook upgrade = present %t, DELETE requests %d; want true and 1", present, deletes)
	}
}

func TestApplyHelmChart_InMemoryUpgradeStoredKeepPolicyDoesNotOverrideLiveObject(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true, storedKeepPolicy: true, deleteForbidden: true}
	err := applyInMemoryUpgradeRemovingConfigMap(t, api)
	if err == nil || !strings.Contains(err.Error(), "these removed resources remain") {
		t.Fatalf("ApplyHelmChart() error = %v, want survivor error when stored keep annotation is absent from live object", err)
	}
	if present, deletes := api.snapshot(); !present || deletes != 1 {
		t.Fatalf("fake API state after stored keep-policy upgrade = present %t, DELETE requests %d; want true and 1", present, deletes)
	}
}

func TestApplyHelmChart_InMemoryUpgradeCustomReleaseNameForDeletionVerification(t *testing.T) {
	api := &upgradeTestAPI{resourcePresent: true, deleteForbidden: true}
	err := applyInMemoryUpgradeWithOptions(t, api, "custom-release", false, true)
	if err == nil || !strings.Contains(err.Error(), "test-cm") {
		t.Fatalf("ApplyHelmChart() error = %v, want deletion verification error for custom release", err)
	}
}

func TestApplyHelmChart_InMemoryUpgradeDryRunSkipsPreviousReleaseRead(t *testing.T) {
	err := applyInMemoryUpgradeWithOptions(t, &upgradeTestAPI{}, "testchart", true, false)
	if err == nil || !strings.Contains(err.Error(), "has no deployed releases") {
		t.Fatalf("ApplyHelmChart() error = %v, want Helm upgrade error after skipping pre-upgrade release read", err)
	}
	if strings.Contains(err.Error(), "release: not found") {
		t.Fatalf("ApplyHelmChart() error = %v, indicates the pre-upgrade release read was not skipped", err)
	}
}

func TestApplyHelmChart_InMemoryUpgradeCombinesLookupErrorsAndSurvivors(t *testing.T) {
	api := &upgradeTestAPI{
		resourcePresent:  true,
		getForbiddenName: "lookup-cm",
		survivorName:     "survivor-cm",
		resourceNames:    []string{"lookup-cm", "survivor-cm"},
	}
	err := applyInMemoryUpgradeRemovingConfigMap(t, api)
	if err == nil {
		t.Fatal("ApplyHelmChart() error = nil, want combined lookup and survivor error")
	}
	for _, expected := range []string{
		"unable to verify deletion of previous resources:",
		"lookup-cm",
		"these removed resources remain and may not have been deleted:",
		"survivor-cm",
	} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("ApplyHelmChart() error = %v, want it to contain %q", err, expected)
		}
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
	return applyInMemoryUpgradeWithOptions(t, testAPI, "testchart", false, true)
}

func applyInMemoryUpgradeWithOptions(t *testing.T, testAPI *upgradeTestAPI, releaseName string, dryRun, seedRelease bool) error {
	t.Helper()

	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)
	resourceNames := testAPI.resourceNames
	if len(resourceNames) == 0 {
		resourceNames = []string{"test-cm"}
	}
	var manifest strings.Builder
	for _, name := range resourceNames {
		manifest.WriteString("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ")
		manifest.WriteString(name)
		manifest.WriteString("\n  namespace: default\n")
		if testAPI.storedKeepPolicy {
			manifest.WriteString("  annotations:\n    helm.sh/resource-policy: keep\n")
		}
		manifest.WriteString("---\n")
	}
	existingRel := &release.Release{
		Name:      releaseName,
		Namespace: "default",
		Version:   1,
		Manifest:  manifest.String(),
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
	if seedRelease {
		if err := memStorage.Create(existingRel); err != nil {
			t.Fatalf("failed to seed existing release: %v", err)
		}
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
			resourceName := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if resourceName != testAPI.survivorName {
				testAPI.resourcePresent = false
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Success","code":200}`)
		case http.MethodGet:
			resourceName := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if testAPI.getForbidden || resourceName == testAPI.getForbiddenName {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","message":"configmaps \"`+resourceName+`\" is forbidden: cannot get","code":403}`)
				return
			}
			if !testAPI.resourcePresent && resourceName != testAPI.survivorName {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"NotFound","message":"configmaps \"`+resourceName+`\" not found","code":404}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			object := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + resourceName + `","namespace":"default"`
			if testAPI.deletionTimestamp != "" && resourceName == "test-cm" {
				object += `,"deletionTimestamp":"` + testAPI.deletionTimestamp + `"`
			}
			var annotations []string
			if testAPI.keepPolicy {
				annotations = append(annotations, `"helm.sh/resource-policy":"keep"`)
			}
			if testAPI.liveHook {
				annotations = append(annotations, `"helm.sh/hook":"post-upgrade"`)
			}
			if len(annotations) > 0 {
				object += `,"annotations":{` + strings.Join(annotations, ",") + `}`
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
		storedKeepPolicy:   testAPI.storedKeepPolicy,
		resourceNames:      resourceNames,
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
		ReleaseName:      releaseName,
		Namespace:        "default",
		DryRun:           dryRun,
	})
}

func TestGetPreviousReleaseForUpgradeUsesDeployedBaseline(t *testing.T) {
	for _, latestStatus := range []release.Status{release.StatusFailed, release.StatusSuperseded} {
		t.Run(string(latestStatus), func(t *testing.T) {
			memStorage := storage.Init(driver.NewMemory())
			deployed := &release.Release{
				Name: "testchart", Namespace: "default", Version: 1,
				Manifest: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: adapter\n",
				Info:     &release.Info{Status: release.StatusDeployed},
			}
			latest := &release.Release{
				Name: "testchart", Namespace: "default", Version: 2,
				Manifest: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: replacement\n",
				Info:     &release.Info{Status: latestStatus},
			}
			if err := memStorage.Create(deployed); err != nil {
				t.Fatal(err)
			}
			if err := memStorage.Create(latest); err != nil {
				t.Fatal(err)
			}

			actionConfig := &action.Configuration{
				Releases:   memStorage,
				KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
			}
			previous, err := getPreviousReleaseForUpgrade(actionConfig, "testchart")
			if err != nil {
				t.Fatalf("getPreviousReleaseForUpgrade() error = %v", err)
			}
			if previous == nil || previous.Version != 1 {
				t.Fatalf("previous release = %#v, want deployed revision 1", previous)
			}
			if !strings.Contains(previous.Manifest, "kind: Deployment") {
				t.Fatalf("previous manifest = %q, want deployed Deployment manifest", previous.Manifest)
			}
		})
	}
}

func TestGetPreviousReleaseForUpgradeFallsBackToLatestFailedRelease(t *testing.T) {
	memStorage := storage.Init(driver.NewMemory())
	failed := &release.Release{
		Name: "testchart", Namespace: "default", Version: 1,
		Manifest: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: only-release\n",
		Info:     &release.Info{Status: release.StatusFailed},
	}
	if err := memStorage.Create(failed); err != nil {
		t.Fatal(err)
	}

	previous, err := getPreviousReleaseForUpgrade(&action.Configuration{
		Releases:   memStorage,
		KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
	}, "testchart")
	if err != nil {
		t.Fatalf("getPreviousReleaseForUpgrade() error = %v", err)
	}
	if previous == nil || previous.Version != 1 {
		t.Fatalf("previous release = %#v, want latest failed revision 1", previous)
	}
}

func TestHelmResourceIdentityIgnoresAPIVersion(t *testing.T) {
	previous := &resource.Info{
		Name:      "sample",
		Namespace: "default",
		Mapping: &meta.RESTMapping{
			GroupVersionKind: schema.GroupVersionKind{Group: "example.com", Version: "v1beta1", Kind: "Widget"},
			Scope:            meta.RESTScopeNamespace,
		},
	}
	upgraded := &resource.Info{
		Name:      "sample",
		Namespace: "default",
		Mapping: &meta.RESTMapping{
			GroupVersionKind: schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"},
			Scope:            meta.RESTScopeNamespace,
		},
	}
	previousIdentity, err := getHelmResourceIdentity(previous, "default")
	if err != nil {
		t.Fatal(err)
	}
	upgradedIdentity, err := getHelmResourceIdentity(upgraded, "default")
	if err != nil {
		t.Fatal(err)
	}
	if previousIdentity != upgradedIdentity {
		t.Fatalf("identities differ across API versions: previous=%#v upgraded=%#v", previousIdentity, upgradedIdentity)
	}
}

func TestHelmResourceIdentityIncludesGroup(t *testing.T) {
	previous, err := getHelmResourceIdentity(&resource.Info{
		Name: "sample", Namespace: "default",
		Mapping: &meta.RESTMapping{GroupVersionKind: schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Widget"}, Scope: meta.RESTScopeNamespace},
	}, "default")
	if err != nil {
		t.Fatal(err)
	}
	other, err := getHelmResourceIdentity(&resource.Info{
		Name: "sample", Namespace: "default",
		Mapping: &meta.RESTMapping{GroupVersionKind: schema.GroupVersionKind{Group: "other.io", Version: "v1", Kind: "Widget"}, Scope: meta.RESTScopeNamespace},
	}, "default")
	if err != nil {
		t.Fatal(err)
	}
	if previous == other {
		t.Fatalf("identities unexpectedly match for different groups: %#v", previous)
	}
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

func TestFetchHelmChart_CachesPerSource(t *testing.T) {
	var mu sync.Mutex
	requests := map[string]int{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		_, _ = w.Write([]byte("chart from " + r.URL.Path))
	}))
	t.Cleanup(ts.Close)

	dir := t.TempDir()
	// A file cached under the old, basename-only name does not record its source, so it must not be reused.
	if err := os.WriteFile(filepath.Join(dir, "app-1.0.0.tgz"), []byte("chart from unknown source"), 0o600); err != nil {
		t.Fatal(err)
	}

	sources := []string{"/repo-a/app-1.0.0.tgz", "/repo-b/app-1.0.0.tgz"}
	// The second pass must be served from the cache.
	for pass := 1; pass <= 2; pass++ {
		for _, source := range sources {
			path, err := fetchHelmChart(ts.URL+source, dir)
			if err != nil {
				t.Fatalf("pass %d: fetchHelmChart(%s) error = %v", pass, source, err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if want := "chart from " + source; string(got) != want {
				t.Errorf("pass %d: fetchHelmChart(%s) content = %q, want %q", pass, source, got, want)
			}
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, source := range sources {
		if requests[source] != 1 {
			t.Errorf("%s was downloaded %d times, want 1", source, requests[source])
		}
	}
}

// The query can select the chart, so it is part of the cache key. It must not
// reach the file name, which has to stay short, end in .tgz and hold no token.
func TestFetchHelmChart_URLWithQuery(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("chart for " + r.URL.RawQuery))
	}))
	t.Cleanup(ts.Close)

	dir := t.TempDir()
	for _, query := range []string{"version=1", "version=2", "token=" + strings.Repeat("s3cret", 50)} {
		path, err := fetchHelmChart(ts.URL+"/app.tgz?"+query, dir)
		if err != nil {
			t.Fatalf("fetchHelmChart(?%s) error = %v", query, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := "chart for " + query; string(got) != want {
			t.Errorf("content = %q, want %q", got, want)
		}
		if name := filepath.Base(path); filepath.Ext(name) != ".tgz" || strings.ContainsAny(name, "?=") || len(name) > 100 {
			t.Errorf("file name = %q, want a short name ending in .tgz without the query", name)
		}
	}
}

func TestApplyHelmChart_InMemoryUpgradeCustomReleaseName(t *testing.T) {
	memDriver := driver.NewMemory()
	memDriver.SetNamespace("default")
	memStorage := storage.Init(memDriver)

	for _, name := range []string{"my-custom-release", "testchart"} {
		rel := &release.Release{
			Name:      name,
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
		if err := memStorage.Create(rel); err != nil {
			t.Fatalf("failed to seed release %q: %v", name, err)
		}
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
		ReleaseName:        "my-custom-release",
		Namespace:          "default",
	})
	if err != nil {
		t.Fatalf("ApplyHelmChart() upgrade unexpected error: %v", err)
	}

	upgraded, err := memStorage.Get("my-custom-release", 2)
	if err != nil {
		t.Fatalf("expected upgraded release my-custom-release v2, got error: %v", err)
	}
	if upgraded.Chart.Metadata.Version != "0.2.0" {
		t.Fatalf("upgraded chart version = %q, want %q", upgraded.Chart.Metadata.Version, "0.2.0")
	}

	if _, err := memStorage.Get("testchart", 2); !errors.Is(err, driver.ErrReleaseNotFound) {
		t.Fatalf("expected unrelated release testchart not to be upgraded, got err=%v", err)
	}
}
