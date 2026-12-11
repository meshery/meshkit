package registry

import (
	"errors"
	"strings"
	"testing"
)

func TestErrGenerateComponentInterpolatesValues(t *testing.T) {
	got := ErrGenerateComponent(errors.New("boom"), "mymodel", "mycomp").Error()
	if strings.Contains(got, "%s") {
		t.Errorf("rendered a literal printf verb: %q", got)
	}
	if !strings.Contains(got, "mycomp") || !strings.Contains(got, "mymodel") {
		t.Errorf("got %q, want it to contain component and model names", got)
	}
}
