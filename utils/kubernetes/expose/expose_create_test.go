package expose

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/logger"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Expose only creates core/v1 Services, so it must not run API discovery
// for each resource it exposes.
func TestExposeCreatesServicesWithoutDiscovery(t *testing.T) {
	var discoveryCalls, serviceCreates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api" || r.URL.Path == "/apis" || r.URL.Path == "/api/v1":
			discoveryCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/default/pods/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/default/pods/")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"` + name + `","namespace":"default","labels":{"app":"` + name + `"}},"spec":{"containers":[{"name":"app","ports":[{"containerPort":8080}]}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/default/services":
			serviceCreates.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"svc","namespace":"default"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := rest.Config{Host: server.URL}
	client, err := kubernetes.NewForConfig(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := logger.New("test", logger.Options{})

	services, err := Expose(client, cfg, Config{Name: "svc", Log: log}, []Resource{
		{Namespace: "default", Type: "Pod", Name: "a"},
		{Namespace: "default", Type: "Pod", Name: "b"},
	})
	if err != nil {
		t.Fatalf("Expose() error = %v", err)
	}
	if len(services) != 2 || serviceCreates.Load() != 2 {
		t.Fatalf("Expose() returned %d services, server saw %d creates; want 2 and 2", len(services), serviceCreates.Load())
	}
	if n := discoveryCalls.Load(); n != 0 {
		t.Fatalf("Expose() made %d discovery requests, want 0", n)
	}
}

// With no Namespace in the Config, each Service is created in the namespace of
// the resource it exposes, not in the namespace of the first resource.
func TestExposeUsesEachResourceNamespace(t *testing.T) {
	tests := []struct {
		name            string
		configNamespace string
		want            []string
	}{
		{name: "from each resource", want: []string{"team-a", "team-b"}},
		{name: "from the config", configNamespace: "shared", want: []string{"shared", "shared"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var created []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				// /api/v1/namespaces/<namespace>/<resource>[/<name>]
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				switch {
				case r.Method == http.MethodGet && len(parts) == 6 && parts[4] == "pods":
					_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"` + parts[5] + `","namespace":"` + parts[3] + `","labels":{"app":"` + parts[5] + `"}},"spec":{"containers":[{"name":"app","ports":[{"containerPort":8080}]}]}}`))
				case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "services":
					created = append(created, parts[3])
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			cfg := rest.Config{Host: server.URL}
			client, err := kubernetes.NewForConfig(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			log, _ := logger.New("test", logger.Options{})

			services, err := Expose(client, cfg, Config{Name: "svc", Namespace: tt.configNamespace, Log: log}, []Resource{
				{Namespace: "team-a", Type: "Pod", Name: "a"},
				{Namespace: "team-b", Type: "Pod", Name: "b"},
			})
			if err != nil {
				t.Fatalf("Expose() error = %v", err)
			}
			if !slices.Equal(created, tt.want) {
				t.Errorf("Services created in namespaces %v, want %v", created, tt.want)
			}
			var returned []string
			for _, svc := range services {
				returned = append(returned, svc.Namespace)
			}
			if !slices.Equal(returned, tt.want) {
				t.Errorf("returned Services have namespaces %v, want %v", returned, tt.want)
			}
		})
	}
}
