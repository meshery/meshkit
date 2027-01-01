package registry

import (
	"testing"

	"github.com/meshery/schemas/models/v1beta3/component"
	_model "github.com/meshery/schemas/models/v1beta1/model"
)

func TestAssignDefaultsForCompDefsDoesNotPanic(t *testing.T) {
	AssignDefaultsForCompDefs(nil, nil)
	AssignDefaultsForCompDefs(&component.ComponentDefinition{}, nil)
	AssignDefaultsForCompDefs(nil, &_model.ModelDefinition{})

	compWithoutMetadata := &component.ComponentDefinition{}
	AssignDefaultsForCompDefs(compWithoutMetadata, &_model.ModelDefinition{Status: _model.ModelDefinitionStatus("enabled")})
	if compWithoutMetadata.Status == nil || *compWithoutMetadata.Status != component.ComponentDefinitionStatus("enabled") {
		t.Fatalf("expected status to be assigned when model metadata is nil, got %v", compWithoutMetadata.Status)
	}

	comp := &component.ComponentDefinition{}
	comp.Metadata.AdditionalProperties = map[string]interface{}{
		"displayName": 123,
		"isAnnotation": "yes",
	}
	model := &_model.ModelDefinition{
		Metadata: &_model.ModelDefinition_Metadata{
			AdditionalProperties: map[string]interface{}{
				"svgWhite": 42,
				"primaryColor": true,
				"secondaryColor": 123,
			},
		},
	}
	AssignDefaultsForCompDefs(comp, model)
	if comp.Styles == nil {
		t.Fatal("expected styles to be initialized")
	}
	if comp.Styles.SecondaryColor != nil {
		t.Fatalf("expected mismatched secondaryColor to leave pointer nil, got %q", *comp.Styles.SecondaryColor)
	}

	validComp := &component.ComponentDefinition{}
	validModel := &_model.ModelDefinition{
		Metadata: &_model.ModelDefinition_Metadata{
			AdditionalProperties: map[string]interface{}{
				"secondaryColor": "#123456",
			},
		},
	}
	AssignDefaultsForCompDefs(validComp, validModel)
	if validComp.Styles == nil || validComp.Styles.SecondaryColor == nil || *validComp.Styles.SecondaryColor != "#123456" {
		t.Fatalf("expected valid secondaryColor to be assigned, got %+v", validComp.Styles)
	}
}
