package cel

import (
	meshkiterrors "github.com/meshery/meshkit/errors"
)

var ErrCELSchemaCode = "meshkit-11375"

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
