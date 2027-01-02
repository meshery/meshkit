package kubernetes

import (
	"context"
	"reflect"
	"testing"

	"github.com/meshery/meshkit/utils"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestGetServiceEndpoint(t *testing.T) {
	type args struct {
		ctx    context.Context
		client kubernetes.Interface
		opts   *ServiceOptions
	}

	svc := &v1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test_service",
			Namespace:   "default",
			Annotations: map[string]string{},
		},
		Spec: v1.ServiceSpec{
			ClusterIP: "1.1.1.1",
			Ports: []v1.ServicePort{
				{
					Name:     "test_port_1",
					Port:     1000,
					NodePort: 2000,
				},
				{
					Name:     "test_port_2",
					Port:     1001,
					NodePort: 2001,
				},
			},
			Type: v1.ServiceTypeLoadBalancer,
		},
		Status: v1.ServiceStatus{
			LoadBalancer: v1.LoadBalancerStatus{
				Ingress: []v1.LoadBalancerIngress{
					{
						IP:       "10.10.10.10",
						Hostname: "test_name.com",
					},
				},
			},
		},
	}

	tests := []struct {
		name    string
		args    args
		want    *utils.Endpoint
		wantErr bool
	}{
		{
			name: "service with desired namespace",
			args: args{
				ctx:    context.TODO(),
				client: fake.NewSimpleClientset(svc),
				opts: &ServiceOptions{
					Name:         "test_service",
					Namespace:    "default",
					PortSelector: "test_port_2",
					APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "10.10.10.10:1001",
					},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "10.10.10.10",
					Port:    1001,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1001,
				},
			},
			wantErr: false,
		},
		{
			name: "service with undesired name",
			args: args{
				ctx:    context.TODO(),
				client: fake.NewSimpleClientset(svc),
				opts: &ServiceOptions{
					Name:         "non_test_service",
					Namespace:    "default",
					PortSelector: "test_port_2",
					APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "10.10.10.10:1001",
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "service with undesired namespace",
			args: args{
				ctx:    context.TODO(),
				client: fake.NewSimpleClientset(svc),
				opts: &ServiceOptions{
					Name:         "non_test_service",
					Namespace:    "non_default",
					PortSelector: "test_port_2",
					APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "10.10.10.10:1001",
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		// TODO: Add test cases.
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetServiceEndpoint(tt.args.ctx, tt.args.client, tt.args.opts)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetServiceEndpoint() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetServiceEndpoint() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetEndpoint(t *testing.T) {
	type args struct {
		ctx  context.Context
		opts *ServiceOptions
		obj  *v1.Service
	}

	tests := []struct {
		name    string
		args    args
		want    *utils.Endpoint
		wantErr bool
	}{
		// TODO: Add test cases.
		{
			name: "with PortSelector",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "test_port_1",
					APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "10.10.10.10:1000",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name:     "test_port_1",
								Port:     1000,
								NodePort: 2000,
							},
							{
								Name:     "test_port_2",
								Port:     1001,
								NodePort: 2001,
							},
						},
						Type: v1.ServiceTypeLoadBalancer,
					},
					Status: v1.ServiceStatus{
						LoadBalancer: v1.LoadBalancerStatus{
							Ingress: []v1.LoadBalancerIngress{
								{
									IP:       "10.10.10.10",
									Hostname: "test_name.com",
								},
							},
						},
					},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "10.10.10.10",
					Port:    1000,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1000,
				},
			},
			wantErr: false,
		},
		{
			name: "without PortSelector",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "10.10.10.10:1001",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name:     "test_port_1",
								Port:     1000,
								NodePort: 2000,
							},
							{
								Name:     "test_port_2",
								Port:     1001,
								NodePort: 2001,
							},
						},
						Type: v1.ServiceTypeLoadBalancer,
					},
					Status: v1.ServiceStatus{
						LoadBalancer: v1.LoadBalancerStatus{
							Ingress: []v1.LoadBalancerIngress{
								{
									IP:       "10.10.10.10",
									Hostname: "test_name.com",
								},
							},
						},
					},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "10.10.10.10",
					Port:    1001,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1001,
				},
			},
			wantErr: false,
		},
		{
			name: "minikube with Invalid APIServer URL",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "test_port_1",
					//APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "20.20.20.20:2000",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name:     "test_port_1",
								Port:     1000,
								NodePort: 2000,
							},
							{
								Name:     "test_port_2",
								Port:     1001,
								NodePort: 2001,
							},
						},
						Type: v1.ServiceTypeLoadBalancer,
					},
					Status: v1.ServiceStatus{
						LoadBalancer: v1.LoadBalancerStatus{
							Ingress: []v1.LoadBalancerIngress{
								{
									IP:       "10.10.10.10",
									Hostname: "test_name.com",
								},
							},
						},
					},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "10.10.10.10",
					Port:    1000,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1000,
				},
			},
			wantErr: true,
		},
		{
			name: "minikube with valid APIServer URL",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "test_port_1",
					APIServerURL: "https://20.20.20.20:8443",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "20.20.20.20:2000",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name:     "test_port_1",
								Port:     1000,
								NodePort: 2000,
							},
							{
								Name:     "test_port_2",
								Port:     1001,
								NodePort: 2001,
							},
						},
						Type: v1.ServiceTypeLoadBalancer,
					},
					Status: v1.ServiceStatus{
						LoadBalancer: v1.LoadBalancerStatus{
							Ingress: []v1.LoadBalancerIngress{
								{
									IP:       "10.10.10.10",
									Hostname: "test_name.com",
								},
							},
						},
					},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "20.20.20.20",
					Port:    2000,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1000,
				},
			},
			wantErr: false,
		},
		{
			name: "service type NodePort",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "test_port_2",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "localhost:2001",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name:     "test_port_1",
								Port:     1000,
								NodePort: 2000,
							},
							{
								Name:     "test_port_2",
								Port:     1001,
								NodePort: 2001,
							},
						},
						Type: v1.ServiceTypeLoadBalancer,
					},
					Status: v1.ServiceStatus{},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "localhost",
					Port:    2001,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1001,
				},
			},
			wantErr: false,
		},
		{
			name: "service type LoadBalancer with host instead of IP Address",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "test_port_2",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "test_name.com:1001",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name:     "test_port_1",
								Port:     1000,
								NodePort: 2000,
							},
							{
								Name:     "test_port_2",
								Port:     1001,
								NodePort: 2001,
							},
						},
						Type: v1.ServiceTypeLoadBalancer,
					},
					Status: v1.ServiceStatus{
						LoadBalancer: v1.LoadBalancerStatus{
							Ingress: []v1.LoadBalancerIngress{
								{
									Hostname: "test_name.com",
								},
							},
						},
					},
				},
			},
			want: &utils.Endpoint{
				External: &utils.HostPort{
					Address: "test_name.com",
					Port:    1001,
				},
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1001,
				},
			},
			wantErr: false,
		},
		{
			name: "service type ClusterIP",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "test_port_2",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "1.1.1.1:1001",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{
								Name: "test_port_1",
								Port: 1000,
							},
							{
								Name: "test_port_2",
								Port: 1001,
							},
						},
						Type: v1.ServiceTypeClusterIP,
					},
				},
			},
			want: &utils.Endpoint{
				Internal: &utils.HostPort{
					Address: "1.1.1.1",
					Port:    1001,
				},
			},
			wantErr: false,
		},
		{
			name: "PortSelector matching no port returns ErrEndpointNotFound",
			args: args{
				ctx: context.TODO(),
				opts: &ServiceOptions{
					PortSelector: "does-not-exist",
					Mock: &utils.MockOptions{
						DesiredEndpoint: "1.1.1.1:1001",
					},
				},
				obj: &v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test_service",
						Namespace:   "default",
						Annotations: map[string]string{},
					},
					Spec: v1.ServiceSpec{
						ClusterIP: "1.1.1.1",
						Ports: []v1.ServicePort{
							{Name: "test_port_1", Port: 1000},
							{Name: "test_port_2", Port: 1001},
						},
						Type: v1.ServiceTypeClusterIP,
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetEndpoint(tt.args.ctx, tt.args.opts, tt.args.obj)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetEndpoint() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetEndpoint() = %v, want %v", got, tt.want)
				t.Error(got.External)
				t.Error(got.Internal)
			}
		})
	}
}

func TestGetEndpointAPIServerURL(t *testing.T) {
	// A LoadBalancer whose external address does not answer.
	svc := &v1.Service{
		Spec: v1.ServiceSpec{
			ClusterIP: "1.1.1.1",
			Ports:     []v1.ServicePort{{Port: 1000, NodePort: 2000}},
		},
		Status: v1.ServiceStatus{
			LoadBalancer: v1.LoadBalancerStatus{
				Ingress: []v1.LoadBalancerIngress{{IP: "10.10.10.10"}},
			},
		},
	}
	// The same, but reporting the ClusterIP as its ingress address.
	clusterIPIngress := svc.DeepCopy()
	clusterIPIngress.Status.LoadBalancer.Ingress[0].IP = "1.1.1.1"

	tests := []struct {
		name         string
		apiServerURL string
		service      *v1.Service
		reachable    string
		wantExternal utils.HostPort
		wantErr      error
	}{
		{"URL without a port", "https://20.20.20.20", svc, "20.20.20.20:2000", utils.HostPort{Address: "20.20.20.20", Port: 2000}, nil},
		{"URL with a path and no port", "https://example.com/k8s/clusters/c-1", svc, "example.com:2000", utils.HostPort{Address: "example.com", Port: 2000}, nil},
		{"IPv6 URL without a port", "https://[fd00::1]", svc, "[fd00::1]:2000", utils.HostPort{Address: "fd00::1", Port: 2000}, nil},
		{"ClusterIP ingress and URL without a port", "https://20.20.20.20", clusterIPIngress, "20.20.20.20:2000", utils.HostPort{Address: "20.20.20.20", Port: 2000}, nil},
		{"no URL", "", svc, "1.1.1.1:1000", utils.HostPort{Address: "10.10.10.10", Port: 1000}, ErrEndpointNotFound},
		{"URL without a host", "20.20.20.20", svc, "1.1.1.1:1000", utils.HostPort{Address: "10.10.10.10", Port: 1000}, ErrInvalidAPIServer},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetEndpoint(context.TODO(), &ServiceOptions{
				APIServerURL: tt.apiServerURL,
				Mock:         &utils.MockOptions{DesiredEndpoint: tt.reachable},
			}, tt.service)
			if err != tt.wantErr {
				t.Fatalf("GetEndpoint() error = %v, want %v", err, tt.wantErr)
			}
			if got == nil || got.External == nil || *got.External != tt.wantExternal {
				t.Fatalf("GetEndpoint() = %+v, want external %+v", got, tt.wantExternal)
			}
		})
	}
}
