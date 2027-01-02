// Package errors provides types and function used to implement MeshKit compatible errors across the Meshery code base.
//
// Uniform definition of errors using these types and functions facilitates extracting error information directly from the code
// and generating and publishing error code reference documentation automatically.
// The error utility tool in this module, /cmd/errorutil, is part of this toolchain.
//
// It depends on a few conventions in order to work:
//
// 1) An error code defined as a constant or variable (preferably constant), of type string.
// The naming convention for these variables is the regex "^Err[A-Z].+Code$", e.g. ErrApplyManifestCode.
// The initial value of the code is a placeholder string, e.g. "replace_me", set by the developer.
// The final value of the code is an integer, set by the errorutil tool, as part of a CI workflow.
//
// 2) Error details defined using the function New(...), NewV2(...) or NewV3(...) in this package, see below for details.
// NewV3 nests each probable cause with the remediations that answer it, and each remediation can carry an
// action and an ActionPolicy; the flat probable cause and remediation lists are derived from it.
//
// Additionally, the following conventions apply:
//
// Errors are defined in each package, in a file named error.go.
// Errors are namespaced to Meshery components, i.e. they need to be unique within a component.
// (Often, a specific component corresponds to one git repository.)
// There are no predefined error code ranges for components. Every component is free to use its own range.
// Codes carry no meaning, as e.g. HTTP status codes do.
//
// See also the doc command of errorutil, and https://docs.meshery.io/project/contributing/contributing-error.
//
// Example:
//
//	 const  ErrConnectCode        = "11000"
//	 func ErrConnect(err error) error {
//		  return errors.New(ErrConnectCode,
//		                    errors.Alert,
//		                    []string{"Connection to broker failed"},
//		                    []string{err.Error()},
//		                    []string{"Endpoint might not be reachable"},
//		                    []string{"Make sure the NATS endpoint is reachable"})
//	 }
package errors

import (
	stderrors "errors"
	"fmt"
	"strings"
)

// Deprecated: NewDefault is deprecated, use New(...) instead.
func NewDefault(code string, ldescription ...string) *Error {
	return &Error{
		Code:                 code,
		Severity:             None,
		ShortDescription:     NoneString,
		LongDescription:      ldescription,
		ProbableCause:        NoneString,
		SuggestedRemediation: NoneString,
	}
}

// New returns a MeshKit error using the provided parameters.
//
// In order to create MeshKit compatible errors that can be handled by the errorutil tool, consider the following points:
//
// The first parameter, 'code', has to be passed as the error code constant (or variable), not a string literal.
//
// The second parameter, 'severity', has its own type; consult its Go-doc for further details.
//
// The remaining parameters are string arrays for short and long description, probable cause, and suggested remediation.
// Use string literals in these string arrays, not constants or variables, for any static texts or format strings.
// Capitalize the first letter of each statement.
// Call expressions can be used but will be ignored by the tool when exporting error details for the documentation.
// Do not concatenate strings using the '+' operator, just add multiple elements to the string array.
//
// Example:
//
//	errors.New(ErrConnectCode,
//	           errors.Alert,
//	           []string{"Connection to broker failed"},
//	           []string{err.Error()},
//	           []string{"Endpoint might not be reachable"},
//	           []string{"Make sure the NATS endpoint is reachable"})
func New(code string, severity Severity, sdescription []string, ldescription []string, probablecause []string, remedy []string) *Error {
	return &Error{
		Code:                 code,
		Severity:             severity,
		ShortDescription:     sdescription,
		LongDescription:      ldescription,
		ProbableCause:        probablecause,
		SuggestedRemediation: remedy,
	}
}

func NewV2(code string, severity Severity, sdescription []string, ldescription []string, probablecause []string, remedy []string, additionalInfo interface{}) *ErrorV2 {
	return &ErrorV2{
		Code:                 code,
		Severity:             severity,
		ShortDescription:     sdescription,
		LongDescription:      ldescription,
		ProbableCause:        probablecause,
		SuggestedRemediation: remedy,
		AdditionalInfo:       additionalInfo,
	}
}

func (e *Error) Error() string {
	if e == nil {
		return "Unknown error"
	}
	var parts []string

	// Add long description as the primary message
	if len(e.LongDescription) > 0 && strings.Join(e.LongDescription, "") != noneText {
		parts = append(parts, strings.Join(e.LongDescription, "."))
	}

	// Add short description if different from long description
	shortDesc := strings.Join(e.ShortDescription, ".")
	longDesc := strings.Join(e.LongDescription, ".")
	if len(e.ShortDescription) > 0 && shortDesc != noneText && shortDesc != longDesc {
		parts = append(parts, "Short Description: "+shortDesc)
	}

	// Add probable cause
	if len(e.ProbableCause) > 0 && strings.Join(e.ProbableCause, "") != noneText {
		parts = append(parts, "Probable Cause: "+strings.Join(e.ProbableCause, "."))
	}

	// Add suggested remediation
	if len(e.SuggestedRemediation) > 0 && strings.Join(e.SuggestedRemediation, "") != noneText {
		parts = append(parts, "Suggested Remediation: "+strings.Join(e.SuggestedRemediation, "."))
	}

	if len(parts) == 0 {
		return "Unknown error"
	}

	return strings.Join(parts, " | ")
}

func (e *ErrorV2) Error() string {
	if e == nil {
		return "Unknown error"
	}
	var parts []string

	// Add long description as the primary message
	if len(e.LongDescription) > 0 && strings.Join(e.LongDescription, "") != noneText {
		parts = append(parts, strings.Join(e.LongDescription, "."))
	}

	// Add short description if different from long description
	shortDesc := strings.Join(e.ShortDescription, ".")
	longDesc := strings.Join(e.LongDescription, ".")
	if len(e.ShortDescription) > 0 && shortDesc != noneText && shortDesc != longDesc {
		parts = append(parts, "Short Description: "+shortDesc)
	}

	// Add probable cause
	if len(e.ProbableCause) > 0 && strings.Join(e.ProbableCause, "") != noneText {
		parts = append(parts, "Probable Cause: "+strings.Join(e.ProbableCause, "."))
	}

	// Add suggested remediation
	if len(e.SuggestedRemediation) > 0 && strings.Join(e.SuggestedRemediation, "") != noneText {
		parts = append(parts, "Suggested Remediation: "+strings.Join(e.SuggestedRemediation, "."))
	}

	// Add additional info if present
	if e.AdditionalInfo != nil {
		parts = append(parts, "Additional Info: "+fmt.Sprintf("%v", e.AdditionalInfo))
	}

	if len(parts) == 0 {
		return "Unknown error"
	}

	return strings.Join(parts, " | ")
}

// WithCause returns a copy of e that wraps cause, so callers can inspect the
// underlying error with the standard library's errors.Is and errors.As.
func (e *Error) WithCause(cause error) *Error {
	if e == nil {
		return nil
	}
	c := *e
	c.cause = cause
	return &c
}

// Unwrap returns the underlying error, or nil if there is none.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func (e *Error) ErrorV2(additionalInfo interface{}) ErrorV2 {
	if e == nil {
		return ErrorV2{AdditionalInfo: additionalInfo}
	}
	return ErrorV2{Code: e.Code, Severity: e.Severity, ShortDescription: e.ShortDescription, LongDescription: e.LongDescription, ProbableCause: e.ProbableCause, SuggestedRemediation: e.SuggestedRemediation, AdditionalInfo: additionalInfo}
}

func GetCode(err error) string {
	var errV2 *ErrorV2
	if stderrors.As(err, &errV2) && errV2 != nil && errV2.Code != " " {
		return errV2.Code
	}

	var errV1 *Error
	if stderrors.As(err, &errV1) && errV1 != nil && errV1.Code != " " {
		return errV1.Code
	}
	return strings.Join(NoneString[:], "")
}

// GetSeverity returns the MeshKit severity or None for other errors.
func GetSeverity(err error) Severity {
	severity, _ := LookupSeverity(err)
	return severity
}

// LookupSeverity returns the severity and whether err contains a MeshKit error.
// It returns (None, true) for a MeshKit error graded None and (None, false)
// when no MeshKit error is present.
func LookupSeverity(err error) (Severity, bool) {
	var errV2 *ErrorV2
	if stderrors.As(err, &errV2) && errV2 != nil {
		return errV2.Severity, true
	}

	var errV1 *Error
	if stderrors.As(err, &errV1) && errV1 != nil {
		return errV1.Severity, true
	}
	return None, false
}

func GetSDescription(err error) string {
	var errV2 *ErrorV2
	if stderrors.As(err, &errV2) && errV2 != nil {
		return strings.Join(errV2.ShortDescription[:], ".")
	}

	var errV1 *Error
	if stderrors.As(err, &errV1) && errV1 != nil {
		return strings.Join(errV1.ShortDescription[:], ".")
	}
	return strings.Join(NoneString[:], "")
}

func GetCause(err error) string {
	var errV2 *ErrorV2
	if stderrors.As(err, &errV2) && errV2 != nil {
		return strings.Join(errV2.ProbableCause[:], ".")
	}

	var errV1 *Error
	if stderrors.As(err, &errV1) && errV1 != nil {
		return strings.Join(errV1.ProbableCause[:], ".")
	}
	return strings.Join(NoneString[:], "")
}

func GetRemedy(err error) string {
	var errV2 *ErrorV2
	if stderrors.As(err, &errV2) && errV2 != nil {
		return strings.Join(errV2.SuggestedRemediation[:], ".")
	}

	var errV1 *Error
	if stderrors.As(err, &errV1) && errV1 != nil {
		return strings.Join(errV1.SuggestedRemediation[:], ".")
	}
	return strings.Join(NoneString[:], "")
}

func GetLDescription(err error) string {
	var errV2 *ErrorV2
	if stderrors.As(err, &errV2) && errV2 != nil {
		return strings.Join(errV2.LongDescription, ".")
	}

	var errV1 *Error
	if stderrors.As(err, &errV1) && errV1 != nil {
		return strings.Join(errV1.LongDescription, ".")
	}
	return strings.Join(NoneString, "")
}

// Is reports whether err is a non-nil *Error and returns it.
// Typed-nil *Error values return (nil, false).
func Is(err error) (*Error, bool) {
	if er, ok := err.(*Error); ok && er != nil {
		return er, true
	}
	return nil, false
}
