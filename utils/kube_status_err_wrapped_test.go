package utils

import (
	"fmt"
	"testing"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func newBadRequestStatusError() *kubeerror.StatusError {
	return &kubeerror.StatusError{
		ErrStatus: v1.Status{
			Status:  v1.StatusFailure,
			Message: "pod is invalid",
			Reason:  v1.StatusReasonBadRequest,
			Code:    400,
			Details: &v1.StatusDetails{Kind: "Pod"},
		},
	}
}

func TestAsKubeStatusErrUnwrapsWrappedErrors(t *testing.T) {
	statusErr := newBadRequestStatusError()
	wrapped := fmt.Errorf("applying manifest: %w", statusErr)

	got, ok := AsKubeStatusErr(wrapped)
	if !ok || got != statusErr {
		t.Fatalf("expected wrapped StatusError to be unwrapped, got ok=%v err=%v", ok, got)
	}
	if _, ok := AsKubeStatusErr(fmt.Errorf("plain: %w", fmt.Errorf("not a status error"))); ok {
		t.Fatal("expected a non-StatusError chain to return false")
	}
}

func TestIsErrKubeStatusErrDetectsWrappedErrors(t *testing.T) {
	wrapped := fmt.Errorf("applying manifest: %w", newBadRequestStatusError())
	if !IsErrKubeStatusErr(wrapped) {
		t.Fatal("expected IsErrKubeStatusErr to detect a wrapped StatusError")
	}
}
