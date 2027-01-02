package errors

import (
	stderrors "errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLookupSeverity(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want Severity
		ok   bool
	}{
		{"graded None", &Error{Severity: None}, None, true},
		{"wrapped V2", fmt.Errorf("wrapped: %w", &ErrorV2{Severity: Alert}), Alert, true},
		{"joined V1 None and V2 Critical", stderrors.Join(&Error{Severity: None}, &ErrorV2{Severity: Critical}), Critical, true},
		{"joined V1 Alert and V2 None", stderrors.Join(&Error{Severity: Alert}, &ErrorV2{Severity: None}), None, true},
		{"zero value", &Error{}, Emergency, true},
		{"plain", stderrors.New("plain"), None, false},
		{"nil", nil, None, false},
		{"typed nil", (*ErrorV2)(nil), None, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			severity, ok := LookupSeverity(tt.err)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, severity)
			assert.Equal(t, tt.want, GetSeverity(tt.err))
		})
	}
}

func TestGettersSupportErrorV2(t *testing.T) {
	err := NewV2(
		"meshkit-99999",
		Alert,
		[]string{"short"},
		[]string{"long"},
		[]string{"cause"},
		[]string{"remedy"},
		map[string]string{"field": "value"},
	)

	assert.Equal(t, "meshkit-99999", GetCode(err))
	assert.Equal(t, Severity(Alert), GetSeverity(err))
	assert.Equal(t, "short", GetSDescription(err))
	assert.Equal(t, "long", GetLDescription(err))
	assert.Equal(t, "cause", GetCause(err))
	assert.Equal(t, "remedy", GetRemedy(err))
}

func TestGettersSupportWrappedErrorV2(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", NewV2(
		"meshkit-99998",
		Critical,
		[]string{"wrapped short"},
		[]string{"wrapped long"},
		[]string{"wrapped cause"},
		[]string{"wrapped remedy"},
		nil,
	))

	var errV2 *ErrorV2
	assert.True(t, stderrors.As(err, &errV2))
	assert.Equal(t, "meshkit-99998", GetCode(err))
	assert.Equal(t, Severity(Critical), GetSeverity(err))
	assert.Equal(t, "wrapped short", GetSDescription(err))
	assert.Equal(t, "wrapped long", GetLDescription(err))
	assert.Equal(t, "wrapped cause", GetCause(err))
	assert.Equal(t, "wrapped remedy", GetRemedy(err))
}

type wrappedErrorV2 struct {
	v1 *Error
	v2 *ErrorV2
}

func (e wrappedErrorV2) Error() string {
	return "wrapped error"
}

func (e wrappedErrorV2) As(target any) bool {
	switch t := target.(type) {
	case **ErrorV2:
		*t = e.v2
		return true
	case **Error:
		*t = e.v1
		return true
	default:
		return false
	}
}

func TestGettersPreferErrorV2WhenBothMatch(t *testing.T) {
	err := wrappedErrorV2{
		v1: New(
			"meshkit-00001",
			Alert,
			[]string{"v1 short"},
			[]string{"v1 long"},
			[]string{"v1 cause"},
			[]string{"v1 remedy"},
		),
		v2: NewV2(
			"meshkit-00002",
			Critical,
			[]string{"v2 short"},
			[]string{"v2 long"},
			[]string{"v2 cause"},
			[]string{"v2 remedy"},
			map[string]string{"field": "value"},
		),
	}

	assert.Equal(t, "meshkit-00002", GetCode(err))
	assert.Equal(t, Severity(Critical), GetSeverity(err))
	assert.Equal(t, "v2 short", GetSDescription(err))
	assert.Equal(t, "v2 long", GetLDescription(err))
	assert.Equal(t, "v2 cause", GetCause(err))
	assert.Equal(t, "v2 remedy", GetRemedy(err))
}

func TestNilReceiversDoNotPanic(t *testing.T) {
	var nilErr *Error
	var nilErrV2 *ErrorV2

	assert.Equal(t, "Unknown error", nilErr.Error())
	assert.Equal(t, "Unknown error", nilErrV2.Error())

	var asErr error = nilErr
	var asErrV2 error = nilErrV2
	assert.Equal(t, "Unknown error", asErr.Error())
	assert.Equal(t, "Unknown error", asErrV2.Error())

	v2 := nilErr.ErrorV2(map[string]string{"key": "val"})
	assert.Equal(t, ErrorV2{AdditionalInfo: map[string]string{"key": "val"}}, v2)
}

func TestIsRejectsTypedNilError(t *testing.T) {
	got, ok := Is(nil)
	assert.False(t, ok)
	assert.Nil(t, got)

	var typedNil *Error
	got, ok = Is(typedNil)
	assert.False(t, ok)
	assert.Nil(t, got)

	got, ok = Is(stderrors.New("plain error"))
	assert.False(t, ok)
	assert.Nil(t, got)

	valid := New("meshkit-00003", Alert, []string{"short"}, []string{"long"}, []string{"cause"}, []string{"remedy"})
	got, ok = Is(valid)
	assert.True(t, ok)
	assert.Equal(t, valid, got)
}
