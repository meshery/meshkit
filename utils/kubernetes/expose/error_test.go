package expose

import (
	stderrors "errors"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

func TestErrResourceCannotBeExposedInterpolatesKind(t *testing.T) {
	err := ErrResourceCannotBeExposed(stderrors.New("boom"), "ConfigMap")

	if got := meshkiterrors.GetSDescription(err); got != "resource type ConfigMap cannot be exposed" {
		t.Fatalf("unexpected short description: %q", got)
	}
	if got := meshkiterrors.GetLDescription(err); got != "boom" {
		t.Fatalf("unexpected long description: %q", got)
	}
}
