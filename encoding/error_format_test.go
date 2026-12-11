package encoding

import (
	stderrors "errors"
	"regexp"
	"strings"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

// formatVerb matches a leftover printf-style verb (e.g. %s, %d, %v) that was
// never passed through fmt.Sprintf and would be rendered to the user literally.
var formatVerb = regexp.MustCompile(`%[sdvqtf]`)

// TestErrUnmarshalTypeInterpolatesKey guards against the short description
// carrying a printf verb without routing it through fmt.Sprintf. meshkit's
// errors.New joins each []string with strings.Join and never calls fmt.Sprintf,
// so such a verb reaches the user verbatim instead of the key.
func TestErrUnmarshalTypeInterpolatesKey(t *testing.T) {
	err := ErrUnmarshalType(stderrors.New("boom"), "myField")

	// Exact short-description assertion: catches a stray join separator
	// (e.g. "...key: .myField") that the Contains check below would miss.
	if got, want := meshkiterrors.GetSDescription(err), "Unmarshal type error at key: myField"; got != want {
		t.Errorf("short description = %q, want %q", got, want)
	}

	got := err.Error()
	if formatVerb.MatchString(got) {
		t.Errorf("rendered error contains a literal format verb: %q", got)
	}
	if !strings.Contains(got, "myField") {
		t.Errorf("rendered error %q does not contain interpolated key %q", got, "myField")
	}
}
