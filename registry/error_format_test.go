package registry

import (
	stderrors "errors"
	"regexp"
	"strings"
	"testing"
)

// formatVerb matches a leftover printf-style verb (e.g. %s, %d, %v) that was
// never passed through fmt.Sprintf and would be rendered to the user literally.
var formatVerb = regexp.MustCompile(`%[sdvqtf]`)

// TestErrGenerateComponentInterpolatesNames guards against the short
// description carrying printf verbs without routing them through fmt.Sprintf.
// meshkit's errors.New joins each []string with strings.Join and never calls
// fmt.Sprintf, so such verbs reach the user verbatim instead of the names.
func TestErrGenerateComponentInterpolatesNames(t *testing.T) {
	got := ErrGenerateComponent(stderrors.New("boom"), "myModel", "myComp").Error()

	if formatVerb.MatchString(got) {
		t.Errorf("rendered error contains a literal format verb: %q", got)
	}
	for _, want := range []string{"myModel", "myComp"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered error %q does not contain %q", got, want)
		}
	}
}
