package utils

import (
	"errors"
	"strings"
	"testing"
)

// Short descriptions are joined verbatim, so printf verbs must be resolved
// by the constructor and never reach the rendered error.
func TestErrorConstructorsInterpolateValues(t *testing.T) {
	cause := errors.New("boom")
	cases := map[string]error{
		"ErrUnmarshalType":                 ErrUnmarshalType(cause, "myField"),
		"ErrMarshal":                       ErrMarshal(cause),
		"ErrGetBool":                       ErrGetBool("myKey", cause),
		"ErrInvalidConstructSchemaVersion": ErrInvalidConstructSchemaVersion("design", "v0", "v1"),
	}
	want := map[string]string{
		"ErrUnmarshalType":                 "myField",
		"ErrMarshal":                       "boom",
		"ErrGetBool":                       "myKey",
		"ErrInvalidConstructSchemaVersion": "'v1'",
	}
	for name, err := range cases {
		got := err.Error()
		if strings.Contains(got, "%s") || strings.Contains(got, "%v") {
			t.Errorf("%s rendered a literal printf verb: %q", name, got)
		}
		if !strings.Contains(got, want[name]) {
			t.Errorf("%s = %q, want it to contain %q", name, got, want[name])
		}
	}
}
