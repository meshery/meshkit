package controllers

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/meshery/meshkit/utils"
	mesherykube "github.com/meshery/meshkit/utils/kubernetes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// An external address that does not answer must not stop the other candidate
// addresses from being tried.
func TestGetEndpointForPortFallsBackFromUnreachableExternalAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	port := int32(listener.Addr().(*net.TCPAddr).Port)

	service := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{Name: "meshery-nats", Namespace: "meshery"},
		Spec: corev1.ServiceSpec{
			ClusterIP: "127.0.0.1",
			Ports:     []corev1.ServicePort{{Name: "monitor", Port: port}},
		},
		Status: corev1.ServiceStatus{
			LoadBalancer: corev1.LoadBalancerStatus{
				// TEST-NET-1: nothing answers here.
				Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.1"}},
			},
		},
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/services/"+service.Name) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(service)
	}))
	defer api.Close()

	config := rest.Config{Host: api.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatal(err)
	}
	broker := NewMesheryBrokerHandler(&mesherykube.Client{RestConfig: config, KubeClient: clientset})

	got, err := broker.(*mesheryBroker).GetEndpointForPort("monitor")
	if err != nil {
		t.Fatalf("GetEndpointForPort() error = %v", err)
	}
	if want := listener.Addr().String(); got != want {
		t.Fatalf("GetEndpointForPort() = %q, want %q", got, want)
	}
}

func TestGetEndpointForPortTriesBothServiceNames(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	port := int32(listener.Addr().(*net.TCPAddr).Port)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := int32(closed.Addr().(*net.TCPAddr).Port)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/meshery/services/")
		if name != "meshery-broker" && name != "meshery-nats" {
			http.NotFound(w, r)
			return
		}
		servicePort := closedPort
		if name == "meshery-nats" {
			servicePort = port
		}
		service := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "meshery"},
			Spec:       corev1.ServiceSpec{ClusterIP: "127.0.0.1", Ports: []corev1.ServicePort{{Name: "monitor", Port: servicePort}}},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(service)
	}))
	defer api.Close()
	// Released only now, so that the API server cannot be given this port.
	_ = closed.Close()
	// The host may run something on this port, outside the test's control.
	if utils.TcpCheck(&utils.HostPort{Address: "host.docker.internal", Port: closedPort}, nil) {
		t.Skip("host.docker.internal answers on the port that should be closed")
	}

	config := rest.Config{Host: api.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatal(err)
	}
	broker := NewMesheryBrokerHandler(&mesherykube.Client{RestConfig: config, KubeClient: clientset})
	got, err := broker.(*mesheryBroker).GetEndpointForPort("monitor")
	if err != nil {
		t.Fatalf("GetEndpointForPort() error = %v", err)
	}
	if want := listener.Addr().String(); got != want {
		t.Fatalf("GetEndpointForPort() = %q, want %q", got, want)
	}
}

func TestGetEndpointForPortReportsLookupErrors(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := int32(closed.Addr().(*net.TCPAddr).Port)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/services/meshery-broker") {
			http.Error(w, "access denied by test", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "meshery-broker", Namespace: "meshery"},
			Spec:       corev1.ServiceSpec{ClusterIP: "127.0.0.1", Ports: []corev1.ServicePort{{Name: "monitor", Port: closedPort}}},
		})
	}))
	defer api.Close()
	_ = closed.Close()
	if utils.TcpCheck(&utils.HostPort{Address: "host.docker.internal", Port: closedPort}, nil) {
		t.Skip("host.docker.internal answers on the port that should be closed")
	}

	config := rest.Config{Host: api.URL}
	clientset, err := kubernetes.NewForConfig(&config)
	if err != nil {
		t.Fatal(err)
	}
	broker := NewMesheryBrokerHandler(&mesherykube.Client{RestConfig: config, KubeClient: clientset})

	_, err = broker.(*mesheryBroker).GetEndpointForPort("monitor")
	if err == nil {
		t.Fatal("GetEndpointForPort() error = nil")
	}
	for _, want := range []string{"meshery-nats", "no reachable endpoint"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("GetEndpointForPort() error = %v, want it to mention %q", err, want)
		}
	}
}
