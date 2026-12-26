package cel

import (
	meshkiterrors "github.com/meshery/meshkit/errors"
)

var (
	ErrCELSchemaCode = "meshkit-11375"
	ErrCELConfigCode = "meshkit-11376"
)

// ErrCELSchema is returned when a schema cannot be converted to the
// Kubernetes structural schema the CEL validator works on, so its rules
// cannot be evaluated.
func ErrCELSchema(err error) error {
	return meshkiterrors.New(
		ErrCELSchemaCode,
		meshkiterrors.Alert,
		[]string{"Unable to evaluate the schema's CEL rules"},
		[]string{err.Error()},
		[]string{"The schema is not valid JSON, or it is not a structural schema as Kubernetes requires for CRDs with CEL rules"},
		[]string{"Check that the component schema was generated from a valid CRD openAPIV3Schema"},
	)
}

// ErrCELConfig is returned when a configuration cannot be converted to the
// JSON form the CEL validator works on, so the schema's rules cannot be
// evaluated against it.
func ErrCELConfig(err error) error {
	return meshkiterrors.New(
		ErrCELConfigCode,
		meshkiterrors.Alert,
		[]string{"Unable to evaluate CEL rules against the configuration"},
		[]string{err.Error()},
		[]string{"The configuration holds a value that JSON cannot represent, such as a map with non-string keys"},
		[]string{"Check that the configuration holds only JSON-compatible values, and that YAML maps are decoded with string keys"},
	)
}
