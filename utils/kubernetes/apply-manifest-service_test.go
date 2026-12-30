package kubernetes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	v1 "k8s.io/api/core/v1"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestUpdateServiceWithStaticClusterIP(t *testing.T) {
	const manifest = `apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: demo
spec:
  clusterIP: 10.0.0.9
  ports:
  - port: 8080
`
	const dualStack = manifest + "  clusterIPs: [10.0.0.9, 'fd00::9']\n"
	stale := strings.Replace(manifest, "metadata:", "metadata:\n  resourceVersion: '3'", 1)
	pluralOnly := strings.Replace(dualStack, "  clusterIP: 10.0.0.9\n", "", 1)
	const services = "/api/v1/namespaces/demo/services"
	allocated := field.Invalid(field.NewPath("spec", "clusterIPs"), []string{"10.0.0.9"}, "failed to allocate IP 10.0.0.9: provided IP is already allocated")
	singular := field.Invalid(field.NewPath("spec", "clusterIP"), "10.0.0.9", "provided IP is already allocated")
	badList := field.Invalid(field.NewPath("spec", "clusterIPs"), []string{"10.0.0.10"}, "first value must match clusterIP")
	badPort := field.Invalid(field.NewPath("spec", "ports"), 0, "invalid port")
	for _, tc := range []struct {
		name, manifest, liveIP           string
		liveIPs                          []string
		causes                           field.ErrorList
		createOnly, wantGet, wantReplace bool
	}{
		{name: "same service owns the IP", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{allocated}, wantGet: true, wantReplace: true},
		{name: "singular clusterIP field", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{singular}, wantGet: true, wantReplace: true},
		{name: "stale manifest version", manifest: stale, liveIP: "10.0.0.9", causes: field.ErrorList{allocated}, wantGet: true, wantReplace: true},
		{name: "matching dual-stack IPs", manifest: dualStack, liveIP: "10.0.0.9", liveIPs: []string{"10.0.0.9", "fd00::9"}, causes: field.ErrorList{allocated}, wantGet: true, wantReplace: true},
		{name: "different secondary IP", manifest: dualStack, liveIP: "10.0.0.9", liveIPs: []string{"10.0.0.9", "fd00::8"}, causes: field.ErrorList{allocated}, wantGet: true},
		{name: "missing live IP list", manifest: dualStack, liveIP: "10.0.0.9", causes: field.ErrorList{allocated}, wantGet: true},
		{name: "no singular clusterIP", manifest: pluralOnly, liveIP: "10.0.0.9", liveIPs: []string{"10.0.0.9", "fd00::9"}, causes: field.ErrorList{allocated}, wantGet: true},
		{name: "different IP", manifest: manifest, liveIP: "10.0.0.8", causes: field.ErrorList{allocated}, wantGet: true},
		{name: "no service at this name", manifest: manifest, liveIP: "", causes: field.ErrorList{allocated}, wantGet: true},
		{name: "unrelated validation error", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{badPort}},
		{name: "malformed IP list", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{badList}},
		{name: "allocation error first", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{allocated, badPort}},
		{name: "allocation error last", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{badPort, allocated}},
		{name: "create only", manifest: manifest, liveIP: "10.0.0.9", causes: field.ErrorList{allocated}, createOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := kubeerror.NewInvalid(v1.SchemeGroupVersion.WithKind("Service").GroupKind(), "web", tc.causes)
			invalid.ErrStatus.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}
			var gets, puts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/api/v1":
					_, _ = w.Write([]byte(`{"groupVersion":"v1","resources":[{"name":"services","kind":"Service","namespaced":true}]}`))
				case serveSSADiscovery(w, r):
					return
				case r.URL.Path == "/api/v1/namespaces":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"demo"}}`))
				case r.Method == http.MethodPost && r.URL.Path == services:
					var svc v1.Service
					if err := json.NewDecoder(r.Body).Decode(&svc); err != nil {
						t.Error(err)
						return
					}
					if !tc.createOnly && svc.ResourceVersion != "" {
						t.Errorf("create sent resourceVersion %q", svc.ResourceVersion)
					}
					w.WriteHeader(http.StatusUnprocessableEntity)
					_ = json.NewEncoder(w).Encode(invalid.Status())
				case r.Method == http.MethodGet && r.URL.Path == services+"/web":
					gets.Add(1)
					if tc.liveIP == "" {
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(kubeerror.NewNotFound(v1.Resource("services"), "web").Status())
						return
					}
					_ = json.NewEncoder(w).Encode(v1.Service{
						TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "demo", ResourceVersion: "7"},
						Spec:       v1.ServiceSpec{ClusterIP: tc.liveIP, ClusterIPs: tc.liveIPs, Ports: []v1.ServicePort{{Port: 80}}},
					})
				case r.Method == http.MethodPut && r.URL.Path == services+"/web":
					puts.Add(1)
					var svc v1.Service
					if err := json.NewDecoder(r.Body).Decode(&svc); err != nil {
						t.Error(err)
						return
					}
					if svc.ResourceVersion != "7" || svc.Spec.ClusterIP != tc.liveIP || !slices.Equal(svc.Spec.ClusterIPs, tc.liveIPs) || len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 8080 {
						t.Errorf("unexpected replacement: %+v", svc)
					}
					_ = json.NewEncoder(w).Encode(svc)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			err := ssaTestClient(t, server.URL).ApplyManifest([]byte(tc.manifest), ApplyOptions{Update: !tc.createOnly})
			if got := gets.Load(); got > 1 || (got == 1) != tc.wantGet {
				t.Fatalf("got %d reads, want lookup: %t", got, tc.wantGet)
			}
			if tc.wantReplace {
				if err != nil || puts.Load() != 1 {
					t.Fatalf("got %d reads, %d writes, error %v; want one read and one successful update", gets.Load(), puts.Load(), err)
				}
			} else if !kubeerror.IsInvalid(err) || err.Error() != invalid.Error() || puts.Load() != 0 {
				t.Fatalf("got %d writes, error %v; want original create error and no update", puts.Load(), err)
			}
		})
	}
}
