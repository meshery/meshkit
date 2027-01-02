package kubernetes

import (
	"errors"
	"strings"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestStatusErrorKeepsDefaultShortDescription(t *testing.T) {
	statusErr := kubeerror.NewForbidden(schema.GroupResource{Resource: "pods"}, "nginx", errors.New("access denied"))
	_, long, cause, remedy := utils.ParseKubeStatusErr(statusErr)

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
			err := tt.ctor(statusErr)
			if got := meshkiterrors.GetSDescription(err); got != tt.short {
				t.Errorf("short description for a Kubernetes status error = %q, want %q", got, tt.short)
			}
			if got, want := meshkiterrors.GetLDescription(err), strings.Join(long, "."); got != want {
				t.Errorf("long description = %q, want %q", got, want)
			}
			if got, want := meshkiterrors.GetCause(err), strings.Join(cause, "."); got != want {
				t.Errorf("probable cause = %q, want %q", got, want)
			}
			if got, want := meshkiterrors.GetRemedy(err), strings.Join(remedy, "."); got != want {
				t.Errorf("remedy = %q, want %q", got, want)
			}
			if got := meshkiterrors.GetSDescription(tt.ctor(errors.New("plain error"))); got != tt.short {
				t.Errorf("short description for a plain error = %q, want %q", got, tt.short)
			}
		})
	}
}
