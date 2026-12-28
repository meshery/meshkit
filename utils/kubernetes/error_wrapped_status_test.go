package kubernetes

import (
	"fmt"
	"testing"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestErrApplyManifestHandlesWrappedStatusError(t *testing.T) {
	statusErr := &kubeerror.StatusError{
		ErrStatus: v1.Status{
			Status:  v1.StatusFailure,
			Message: "pod is invalid",
			Reason:  v1.StatusReasonBadRequest,
			Code:    400,
			Details: &v1.StatusDetails{Kind: "Pod"},
		},
	}

	direct := ErrApplyManifest(statusErr).Error()
	wrapped := ErrApplyManifest(fmt.Errorf("apply failed: %w", statusErr)).Error()

	if direct != wrapped {
		t.Fatalf("wrapped StatusError lost its details:\n direct:  %s\n wrapped: %s", direct, wrapped)
	}
}
