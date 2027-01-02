package kubernetes

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type apiRequestRecorder struct {
	mu       sync.Mutex
	requests []string
}

func (r *apiRequestRecorder) record(req string) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
}

func (r *apiRequestRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.requests))
	copy(out, r.requests)
	return out
}

func newKubernetesAPIServer(t *testing.T, recorder ...*apiRequestRecorder) *httptest.Server {
	t.Helper()
	return newKubernetesAPIServerWithConfigMapCreateStatus(t, http.StatusCreated, recorder...)
}

func newKubernetesAPIServerWithConfigMapCreateStatus(t *testing.T, createStatus int, recorder ...*apiRequestRecorder) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(recorder) > 0 && recorder[0] != nil {
			recorder[0].record(r.Method + " " + r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.0","gitCommit":"test","gitTreeState":"clean","buildDate":"test","goVersion":"go1.26","compiler":"gc","platform":"linux/amd64"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","singularName":"configmap","namespaced":true,"kind":"ConfigMap","verbs":["get","list","create","update","patch","delete"]},{"name":"namespaces","singularName":"namespace","namespaced":false,"kind":"Namespace","verbs":["get","list","create","update","patch","delete"]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"default"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/default/configmaps":
			w.WriteHeader(createStatus)
			if createStatus == http.StatusConflict {
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"AlreadyExists","code":409}`))
				return
			}
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"default"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/namespaces/default/configmaps/settings":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"default"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/default/configmaps/settings":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","status":"Success","code":200}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
}
