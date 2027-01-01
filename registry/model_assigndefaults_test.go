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
	AssignDefaultsForCompDefs(&component.ComponentDefinition{}, &_model.ModelDefinition{})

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
			},
		},
	}
	AssignDefaultsForCompDefs(comp, model)
}
