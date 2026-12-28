package schema

import (
	"errors"
	"fmt"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidationDetailsFromError(t *testing.T) {
	expected := ValidationDetails{
		Ref: Ref{
			SchemaVersion: RelationshipSchemaVersionV1Beta2,
			Type:          TypeRelationship,
		},
		SchemaLocation: "schemas/constructs/v1beta2/relationship/relationship.json",
		Violations: []Violation{
			{
				InstancePath: "/kind",
				Keyword:      "enum",
				Message:      "value must be one of ...",
			},
		},
	}

	validErr := ErrValidateDocument(expected)
	var typedNilErr *meshkiterrors.ErrorV2
	var typedNilDetails *ValidationDetails

	tests := []struct {
		name     string
		err      error
		want     ValidationDetails
		wantBool bool
	}{
		{
			name:     "direct ErrorV2 with ValidationDetails",
			err:      validErr,
			want:     expected,
			wantBool: true,
		},
		{
			name:     "wrapped ErrorV2 with ValidationDetails",
			err:      fmt.Errorf("outer context: %w", validErr),
			want:     expected,
			wantBool: true,
		},
		{
			name:     "multi-error unwrap containing ErrorV2 with ValidationDetails",
			err:      errors.Join(errors.New("first"), validErr),
			want:     expected,
			wantBool: true,
		},
		{
			name:     "multi-error unwrap with typed-nil ErrorV2 before valid ErrorV2",
			err:      errors.Join(typedNilErr, validErr),
			want:     expected,
			wantBool: true,
		},
		{
			name:     "multi-error unwrap with wrapped typed-nil ErrorV2 before valid ErrorV2",
			err:      errors.Join(fmt.Errorf("outer: %w", typedNilErr), validErr),
			want:     expected,
			wantBool: true,
		},
		{
			name:     "multi-error unwrap with valid ErrorV2 before typed-nil ErrorV2",
			err:      errors.Join(validErr, typedNilErr),
			want:     expected,
			wantBool: true,
		},
		{
			name:     "ErrorV2 with pointer to ValidationDetails",
			err:      meshkiterrors.NewV2(ErrValidateDocumentCode, meshkiterrors.Alert, []string{"s"}, []string{"l"}, []string{"p"}, []string{"r"}, &expected),
			want:     expected,
			wantBool: true,
		},
		{
			name:     "ErrorV2 with typed-nil pointer to ValidationDetails",
			err:      meshkiterrors.NewV2(ErrValidateDocumentCode, meshkiterrors.Alert, []string{"s"}, []string{"l"}, []string{"p"}, []string{"r"}, typedNilDetails),
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "ErrorV2 with nil AdditionalInfo",
			err:      meshkiterrors.NewV2(ErrValidateDocumentCode, meshkiterrors.Alert, []string{"s"}, []string{"l"}, []string{"p"}, []string{"r"}, nil),
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "ErrorV2 with non-ValidationDetails AdditionalInfo",
			err:      meshkiterrors.NewV2(ErrValidateDocumentCode, meshkiterrors.Alert, []string{"s"}, []string{"l"}, []string{"p"}, []string{"r"}, "not-details"),
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "v1 Error does not match ErrorV2",
			err:      ErrDetectSchemaVersion(),
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "nil error",
			err:      nil,
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "direct typed-nil ErrorV2",
			err:      typedNilErr,
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "wrapped typed-nil ErrorV2",
			err:      fmt.Errorf("wrapped typed nil: %w", typedNilErr),
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "multi-error unwrap containing only typed-nil ErrorV2",
			err:      errors.Join(errors.New("first"), typedNilErr),
			want:     ValidationDetails{},
			wantBool: false,
		},
		{
			name:     "non-matching standard error",
			err:      errors.New("unrelated failure"),
			want:     ValidationDetails{},
			wantBool: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var (
				got ValidationDetails
				ok  bool
			)
			require.NotPanics(t, func() {
				got, ok = ValidationDetailsFromError(tc.err)
			})
			require.Equal(t, tc.wantBool, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
