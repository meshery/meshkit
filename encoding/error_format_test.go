package encoding

import (
	"errors"
	"strings"
	"testing"
)

func TestErrUnmarshalTypeInterpolatesValues(t *testing.T) {
	got := ErrUnmarshalType(errors.New("boom"), "myField").Error()
	if strings.Contains(got, "%s") {
		t.Errorf("rendered a literal printf verb: %q", got)
	}
	if !strings.Contains(got, "myField") {
		t.Errorf("got %q, want it to contain the key", got)
	}
}
