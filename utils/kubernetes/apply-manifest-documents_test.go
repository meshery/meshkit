package kubernetes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	namespaceDoc = "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: first\n"
	configMapDoc = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: second\n"

	namedConfigMapDoc = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\n  namespace: demo\n"
)

// Only a "\n---\n" separator was recognised. A separator followed by a comment
// or a trailing space, and a separator in a file with CRLF line endings, were
// not split on, and every document after the first was silently dropped.
func TestSplitManifests(t *testing.T) {
	tests := []struct {
		name      string
		contents  string
		wantKinds []string
	}{
		{"plain separator", namespaceDoc + "---\n" + configMapDoc, []string{"Namespace", "ConfigMap"}},
		{"separator with a comment", namespaceDoc + "--- # second\n" + configMapDoc, []string{"Namespace", "ConfigMap"}},
		{"CRLF line endings", strings.ReplaceAll(namespaceDoc+"---\n"+configMapDoc, "\n", "\r\n"), []string{"Namespace", "ConfigMap"}},
		{"separator with trailing space", namespaceDoc + "--- \n" + configMapDoc, []string{"Namespace", "ConfigMap"}},
		{"leading separator", "---\n" + namespaceDoc + "---\n" + configMapDoc, []string{"Namespace", "ConfigMap"}},
		{"consecutive separators", namespaceDoc + "---\n---\n" + configMapDoc, []string{"Namespace", "ConfigMap"}},
		{"comment-only document", namespaceDoc + "---\n# just a comment\n---\n" + configMapDoc, []string{"Namespace", "ConfigMap"}},
		{"single document", configMapDoc, []string{"ConfigMap"}},
		{
			// A document may start on the separator line itself, and the marker
			// must stay on that line for the decoder to accept it.
			"inline document on the separator line",
			namespaceDoc + "--- {apiVersion: v1, kind: ConfigMap, metadata: {name: second}}\n",
			[]string{"Namespace", "ConfigMap"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Chunks holding nothing but a separator are expected; ApplyManifest
			// skips them. Every other chunk has to decode.
			var kinds []string
			for i, manifest := range splitManifests([]byte(tt.contents)) {
				if isEmptyDocument(manifest) {
					continue
				}
				_, obj, err := GetObjectFromManifest(manifest)
				if err != nil {
					t.Fatalf("document %d: GetObjectFromManifest() = %v", i, err)
				}
				kinds = append(kinds, obj.GetKind())
			}
			if strings.Join(kinds, ",") != strings.Join(tt.wantKinds, ",") {
				t.Fatalf("kinds = %v, want %v", kinds, tt.wantKinds)
			}
		})
	}
}

// A document that cannot be decoded used to be dropped whenever nothing had
// been decoded from it yet, so ApplyManifest returned nil for a manifest that
// was never applied.
func TestApplyManifestReportsDocumentsItCannotDecode(t *testing.T) {
	for name, manifest := range map[string]string{
		"broken yaml":  "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n  labels: [unclosed\n",
		"missing kind": "apiVersion: v1\nmetadata:\n  name: b\n",
		"tab indent":   "apiVersion: v1\nkind: ConfigMap\nmetadata:\n\tname: b\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := new(Client).ApplyManifest([]byte(manifest), ApplyOptions{}); err == nil {
				t.Fatal("ApplyManifest() = nil, want an error for a document it cannot apply")
			}
		})
	}
}

// The error has to name the document that failed, not the chunk the splitter
// produced, so a reader can find it in a multi-document manifest.
func TestApplyManifestNamesTheDocumentThatCannotBeDecoded(t *testing.T) {
	client := newTestAPIClient(t, func(string, string) {})

	contents := strings.Replace(namedConfigMapDoc, "%s", "a", 1) +
		"---\n---\n" +
		"apiVersion: v1\nmetadata:\n  name: b\n"

	err := client.ApplyManifest([]byte(contents), ApplyOptions{})
	if err == nil {
		t.Fatal("ApplyManifest() = nil, want an error")
	}
	if !strings.Contains(err.Error(), "document 2") {
		t.Fatalf("ApplyManifest() = %v, want it to name document 2", err)
	}
}

// A document holding nothing but whitespace, comments or separators decodes to
// nothing, and applying nothing is the correct outcome for it.
func TestApplyManifestSkipsEmptyDocuments(t *testing.T) {
	for _, contents := range []string{"", "  \n\n", "# only a comment\n", "---\n---\n"} {
		if err := new(Client).ApplyManifest([]byte(contents), ApplyOptions{}); err != nil {
			t.Fatalf("ApplyManifest(%q) = %v, want nil for a document with nothing to apply", contents, err)
		}
	}
}

// newTestAPIClient returns a Client backed by a test API server that answers
// discovery and namespace creation, and reports each ConfigMap create to
// onConfigMapCreate. A real clientset is used because Client.KubeClient is
// concrete; the server keeps the calls off any real cluster.
func newTestAPIClient(t *testing.T, onConfigMapCreate func(method, path string)) *Client {
	t.Helper()

	discovery := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("writing fake discovery response: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			discovery(w, &metav1.APIGroupList{})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
					{Name: "namespaces", Kind: "Namespace"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/demo/configmaps":
			onConfigMapCreate(r.Method, r.URL.Path)

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","namespace":"demo"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		t.Fatalf("building the clientset: %v", err)
	}

	return &Client{KubeClient: kubeClient, RestConfig: restConfig}
}

// IgnoreErrors must skip only the document it cannot decode. A separator the
// stream reader gives up on would take the valid documents around it with it,
// so both of them have to reach the resource operations.
func TestApplyManifestIgnoreErrorsAppliesDocumentsAroundABadOne(t *testing.T) {
	var (
		mu      sync.Mutex
		applied []string
	)
	client := newTestAPIClient(t, func(method, path string) {
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, method+" "+path)
	})

	contents := strings.Replace(namedConfigMapDoc, "%s", "a", 1) +
		"---\n--- invalid\n---\n" +
		strings.Replace(namedConfigMapDoc, "%s", "b", 1)

	if err := client.ApplyManifest([]byte(contents), ApplyOptions{IgnoreErrors: true}); err != nil {
		t.Fatalf("ApplyManifest() = %v, want nil when IgnoreErrors is set", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(applied) != 2 {
		t.Fatalf("applied %d documents (%v), want both valid ConfigMaps", len(applied), applied)
	}
	for _, request := range applied {
		if request != "POST /api/v1/namespaces/demo/configmaps" {
			t.Fatalf("unexpected request %q", request)
		}
	}
}

func TestApplyManifestCachesDiscoveryAndNamespaceAcrossDocuments(t *testing.T) {
	var (
		apiCalls      atomic.Int64
		apisCalls     atomic.Int64
		apiV1Calls    atomic.Int64
		nsCreateCalls atomic.Int64
		cmCreateCalls atomic.Int64
	)

	discovery := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("writing fake discovery response: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			apiCalls.Add(1)
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			apisCalls.Add(1)
			discovery(w, &metav1.APIGroupList{})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			apiV1Calls.Add(1)
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
					{Name: "namespaces", Kind: "Namespace"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			nsCreateCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/demo/configmaps":
			cmCreateCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cm","namespace":"demo"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		t.Fatalf("building clientset: %v", err)
	}
	client := &Client{KubeClient: kubeClient, RestConfig: restConfig}

	const numDocs = 15
	var sb strings.Builder
	for i := 0; i < numDocs; i++ {
		if i > 0 {
			sb.WriteString("---\n")
		}
		sb.WriteString(fmt.Sprintf(namedConfigMapDoc, fmt.Sprintf("cm-%d", i)))
	}

	if err := client.ApplyManifest([]byte(sb.String()), ApplyOptions{}); err != nil {
		t.Fatalf("ApplyManifest() = %v, want nil", err)
	}

	if got := cmCreateCalls.Load(); got != numDocs {
		t.Fatalf("ConfigMap creates = %d, want %d", got, numDocs)
	}
	if got := apiCalls.Load(); got != 1 {
		t.Fatalf("GET /api = %d, want 1", got)
	}
	if got := apisCalls.Load(); got != 1 {
		t.Fatalf("GET /apis = %d, want 1", got)
	}
	if got := apiV1Calls.Load(); got != 1 {
		t.Fatalf("GET /api/v1 = %d, want 1", got)
	}
	if got := nsCreateCalls.Load(); got != 1 {
		t.Fatalf("POST /api/v1/namespaces = %d, want 1", got)
	}
}

func TestApplyManifestRefreshesDiscoveryAfterCRD(t *testing.T) {
	var (
		apisCalls     atomic.Int64
		crdCreated    atomic.Bool
		widgetCreated atomic.Bool
	)

	discovery := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("writing fake discovery response: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "namespaces", Kind: "Namespace"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			apisCalls.Add(1)
			groups := []metav1.APIGroup{
				{
					Name: "apiextensions.k8s.io",
					Versions: []metav1.GroupVersionForDiscovery{
						{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"},
					},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"},
				},
			}
			if crdCreated.Load() {
				groups = append(groups, metav1.APIGroup{
					Name: "example.com",
					Versions: []metav1.GroupVersionForDiscovery{
						{GroupVersion: "example.com/v1", Version: "v1"},
					},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v1", Version: "v1"},
				})
			}
			discovery(w, &metav1.APIGroupList{Groups: groups})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apiextensions.k8s.io/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "apiextensions.k8s.io/v1",
				APIResources: []metav1.APIResource{
					{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition", Namespaced: false},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/example.com/v1" && crdCreated.Load():
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "example.com/v1",
				APIResources: []metav1.APIResource{
					{Name: "widgets", Kind: "Widget", Namespaced: true},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			crdCreated.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/apis/example.com/v1/namespaces/demo/widgets":
			widgetCreated.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"my-widget","namespace":"demo"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		t.Fatalf("building clientset: %v", err)
	}
	client := &Client{KubeClient: kubeClient, RestConfig: restConfig}

	manifest := strings.Join([]string{
		"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  names:\n    kind: Widget\n  versions:\n  - name: v1\n    served: true\n    storage: true\n",
		"apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: my-widget\n  namespace: demo\n",
	}, "---\n")

	if err := client.ApplyManifest([]byte(manifest), ApplyOptions{}); err != nil {
		t.Fatalf("ApplyManifest() = %v, want nil", err)
	}
	if !crdCreated.Load() || !widgetCreated.Load() {
		t.Fatalf("expected both CRD (%v) and Widget CR (%v) to be created", crdCreated.Load(), widgetCreated.Load())
	}
	if got := apisCalls.Load(); got != 2 {
		t.Fatalf("GET /apis = %d, want 2 (initial + post-CRD refresh)", got)
	}
}

func TestApplyManifestRefreshesDiscoveryPerStaggeredCRD(t *testing.T) {
	var (
		apisCalls    atomic.Int64
		alphaCreated atomic.Bool
		betaCreated  atomic.Bool
	)

	discovery := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("writing fake discovery response: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{{Name: "namespaces", Kind: "Namespace"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			call := apisCalls.Add(1)
			groups := []metav1.APIGroup{{
				Name:             "apiextensions.k8s.io",
				Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"}},
				PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apiextensions.k8s.io/v1", Version: "v1"},
			}}
			// Call 2 (triggered by CR Alpha): Alpha is visible, Beta is still absent.
			if call >= 2 {
				groups = append(groups, metav1.APIGroup{
					Name:             "alpha.example.com",
					Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "alpha.example.com/v1", Version: "v1"}},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "alpha.example.com/v1", Version: "v1"},
				})
			}
			// Call 3 (triggered by CR Beta after Alpha was created): Beta becomes visible.
			if call >= 3 || alphaCreated.Load() {
				groups = append(groups, metav1.APIGroup{
					Name:             "beta.example.com",
					Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "beta.example.com/v1", Version: "v1"}},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "beta.example.com/v1", Version: "v1"},
				})
			}
			discovery(w, &metav1.APIGroupList{Groups: groups})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apiextensions.k8s.io/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "apiextensions.k8s.io/v1",
				APIResources: []metav1.APIResource{{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/alpha.example.com/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "alpha.example.com/v1",
				APIResources: []metav1.APIResource{{Name: "alphas", Kind: "Alpha", Namespaced: true}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/beta.example.com/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "beta.example.com/v1",
				APIResources: []metav1.APIResource{{Name: "betas", Kind: "Beta", Namespaced: true}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"crd"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/apis/alpha.example.com/v1/namespaces/demo/alphas":
			alphaCreated.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"alpha.example.com/v1","kind":"Alpha","metadata":{"name":"a","namespace":"demo"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/apis/beta.example.com/v1/namespaces/demo/betas":
			betaCreated.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"beta.example.com/v1","kind":"Beta","metadata":{"name":"b","namespace":"demo"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		t.Fatalf("building clientset: %v", err)
	}
	client := &Client{KubeClient: kubeClient, RestConfig: restConfig}

	manifest := strings.Join([]string{
		"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: alphas.alpha.example.com\nspec:\n  group: alpha.example.com\n  names:\n    kind: Alpha\n  versions:\n  - name: v1\n    served: true\n    storage: true\n",
		"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: betas.beta.example.com\nspec:\n  group: beta.example.com\n  names:\n    kind: Beta\n  versions:\n  - name: v1\n    served: true\n    storage: true\n",
		"apiVersion: alpha.example.com/v1\nkind: Alpha\nmetadata:\n  name: a\n  namespace: demo\n",
		"apiVersion: beta.example.com/v1\nkind: Beta\nmetadata:\n  name: b\n  namespace: demo\n",
	}, "---\n")

	if err := client.ApplyManifest([]byte(manifest), ApplyOptions{}); err != nil {
		t.Fatalf("ApplyManifest() = %v, want nil", err)
	}
	if !alphaCreated.Load() || !betaCreated.Load() {
		t.Fatalf("expected both Alpha (%v) and Beta (%v) CRs to be created", alphaCreated.Load(), betaCreated.Load())
	}
	if got := apisCalls.Load(); got != 3 {
		t.Fatalf("GET /apis = %d, want 3 (initial + Alpha refresh + Beta refresh)", got)
	}
}

func TestManifestHelperCacheReusesRestClientPerGroupVersion(t *testing.T) {
	client := newTestAPIClient(t, func(string, string) {})
	cache := newManifestHelperCache(client.KubeClient, client.RestConfig)

	cm1 := &unstructured.Unstructured{}
	cm1.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"})
	cm2 := &unstructured.Unstructured{}
	cm2.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"})

	h1, err := cache.helperForObject(cm1)
	if err != nil {
		t.Fatalf("helperForObject(cm1) = %v", err)
	}
	h2, err := cache.helperForObject(cm2)
	if err != nil {
		t.Fatalf("helperForObject(cm2) = %v", err)
	}
	if h1.RESTClient != h2.RESTClient {
		t.Fatalf("expected cached RESTClient to be reused for same GroupVersion")
	}
}

func TestApplyManifestUninitializedClientDoesNotPanic(t *testing.T) {
	var nilClient *Client

	for _, tc := range []struct {
		name    string
		client  *Client
		payload string
		opts    ApplyOptions
		wantErr bool
	}{
		{
			name:    "nil client with empty manifest",
			client:  nilClient,
			payload: "# comment only\n",
			wantErr: false,
		},
		{
			name:    "nil client with valid document",
			client:  nilClient,
			payload: configMapDoc,
			wantErr: true,
		},
		{
			name:    "nil KubeClient with valid document",
			client:  &Client{},
			payload: configMapDoc,
			wantErr: true,
		},
		{
			name:    "nil KubeClient with IgnoreErrors",
			client:  &Client{},
			payload: configMapDoc,
			opts:    ApplyOptions{IgnoreErrors: true},
			wantErr: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.client.ApplyManifest([]byte(tc.payload), tc.opts)
			if tc.wantErr && err == nil {
				t.Fatalf("ApplyManifest() = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ApplyManifest() = %v, want nil", err)
			}
		})
	}
}

func BenchmarkApplyManifest_20Documents(b *testing.B) {
	discovery := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			discovery(w, &metav1.APIVersions{Versions: []string{"v1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			discovery(w, &metav1.APIGroupList{})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			discovery(w, &metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
					{Name: "namespaces", Kind: "Namespace"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/demo/configmaps":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cm","namespace":"demo"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	b.Cleanup(server.Close)

	restConfig := rest.Config{Host: server.URL}
	kubeClient, err := kubernetes.NewForConfig(&restConfig)
	if err != nil {
		b.Fatal(err)
	}
	client := &Client{KubeClient: kubeClient, RestConfig: restConfig}

	var sb strings.Builder
	for i := 0; i < 20; i++ {
		if i > 0 {
			sb.WriteString("---\n")
		}
		sb.WriteString(fmt.Sprintf(namedConfigMapDoc, fmt.Sprintf("cm-%d", i)))
	}
	payload := []byte(sb.String())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := client.ApplyManifest(payload, ApplyOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}
