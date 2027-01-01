package kubernetes

import (
	"errors"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestStatusErrorKeepsDefaultShortDescription(t *testing.T) {
	statusErr := kubeerror.NewForbidden(schema.GroupResource{Resource: "pods"}, "nginx", errors.New("access denied"))

	tests := []struct {
		name  string
		ctor  func(error) error
		short string
	}{
		{"ErrApplyManifest", ErrApplyManifest, "Error Applying manifest"},
		{"ErrServiceDiscovery", ErrServiceDiscovery, "Error discovering service"},
		{"ErrApplyHelmChart", ErrApplyHelmChart, "Error applying helm chart"},
		{"ErrNewKubeClient", ErrNewKubeClient, "Error creating kubernetes clientset"},
		{"ErrNewDynClient", ErrNewDynClient, "Error creating dynamic client"},
		{"ErrNewDiscovery", ErrNewDiscovery, "Error creating discovery client"},
		{"ErrNewInformer", ErrNewInformer, "Error creating informer client"},
		{"ErrLoadConfig", ErrLoadConfig, "Error loading kubernetes config"},
		{"ErrValidateConfig", ErrValidateConfig, "Validation failed in the kubernetes config"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := meshkiterrors.GetSDescription(tt.ctor(statusErr)); got != tt.short {
				t.Errorf("short description for a Kubernetes status error = %q, want %q", got, tt.short)
			}
			if got := meshkiterrors.GetSDescription(tt.ctor(errors.New("plain error"))); got != tt.short {
				t.Errorf("short description for a plain error = %q, want %q", got, tt.short)
			}
		})
	}
}
