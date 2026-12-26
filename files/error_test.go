package files

import (
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/schemas/models/core"
)

func TestErrFailedToIdentifyFileInterpolatesFileName(t *testing.T) {
	err := ErrFailedToIdentifyFile("design.yaml", ".yaml", map[core.IaCFileTypes]error{})

	want := "The file 'design.yaml' could not be identified as a supported type"
	if got := meshkiterrors.GetSDescription(err); got != want {
		t.Fatalf("short description = %q, want %q", got, want)
	}
}
