package registry

import (
	stderrors "errors"
	"regexp"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

// formatVerb matches a leftover printf-style verb (e.g. %s, %d, %v) that was
// never passed through fmt.Sprintf and would be rendered to the user literally.
var formatVerb = regexp.MustCompile(`%[sdvqtf]`)

// TestErrGenerateComponentInterpolatesNames guards against the short
// description carrying printf verbs without routing them through fmt.Sprintf.
// meshkit's errors.New joins each []string with strings.Join and never calls
// fmt.Sprintf, so such verbs reach the user verbatim instead of the names.
func TestErrGenerateComponentInterpolatesNames(t *testing.T) {
	err := ErrGenerateComponent(stderrors.New("boom"), "myModel", "myComp")

	if got := err.Error(); formatVerb.MatchString(got) {
		t.Errorf("rendered error contains a literal format verb: %q", got)
	}
	if got, want := meshkiterrors.GetSDescription(err), "error generating comp myComp of model myModel"; got != want {
		t.Errorf("short description = %q, want %q", got, want)
	}
}
