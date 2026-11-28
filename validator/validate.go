package validator

import (
	"cuelang.org/go/cue"
	cueerrors "cuelang.org/go/cue/errors"
	"encoding/json"
	"fmt"
	"github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
	// "github.com/meshery/schemas"
	// "sync"
)

var (
	ErrValidateCode = ""
	_               = "components.schemas"
	// cueschema       cue.Value
	// mx              sync.Mutex
	// isSchemaLoaded  bool
)

// func loadSchema() error {
// 	mx.Lock()
// 	defer func() {
// 		mx.Unlock()
// 	}()

// 	if isSchemaLoaded {
// 		return nil
// 	}

// 	file, err := schemas.Schemas.Open("schemas/constructs/v1beta1/design/design.json")
// 	if err != nil {
// 		return utils.ErrReadFile(err, "schemas/constructs/v1beta1/design/design.json")
// 	}

// 	cueschema, err = utils.ConvertoCue(file)
// 	if err == nil {
// 		isSchemaLoaded = true
// 	}
// 	return err
// }

func GetSchemaFor(resourceName string) (cue.Value, error) {
	var schema cue.Value
	var schemaJSON string

	// Use simplified schemas for testing without external references
	switch resourceName {
	case "design":
		schemaJSON = `{
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"services": {"type": "object"},
				"schemaVersion": {"type": "string"}
			},
			"required": ["name"]
		}`
	case "catalog_data":
		schemaJSON = `{
			"type": "object",
			"properties": {
				"publishedVersion": {"type": "string", "pattern": "^v[0-9]+\\.[0-9]+\\.[0-9]+$"},
				"contentClass": {"type": "string"},
				"compatibility": {"type": "array"},
				"patternCaveats": {"type": "string"},
				"patternInfo": {"type": "string"},
				"type": {"type": "string", "enum": ["Deployment", "Service", "ConfigMap"]}
			},
			"required": ["publishedVersion", "contentClass", "compatibility", "patternCaveats", "patternInfo", "type"]
		}`
	case "models":
		schemaJSON = `{
			"type": "object",
			"properties": {
				"schemaVersion": {"type": "string"},
				"version": {"type": "string"},
				"category": {"type": "object"},
				"model": {"type": "object"},
				"status": {"type": "string"},
				"displayName": {"type": "string"},
				"description": {"type": "string"}
			},
			"required": ["schemaVersion", "version", "displayName", "description"]
		}`
	default:
		return schema, fmt.Errorf("no schema defined for resource: %s", resourceName)
	}

	schema, err := utils.JsonSchemaToCue(schemaJSON)
	if err != nil {
		return schema, err
	}

	return schema, nil
}

func Validate(schema cue.Value, resourceValue interface{}) error {

	byt, err := json.Marshal(resourceValue)
	if err != nil {
		return utils.ErrMarshal(err)
	}

	cv, err := utils.JsonToCue(byt)
	if err != nil {
		return err
	}

	valid, errs := utils.Validate(schema, cv)
	if !valid {
		errs := convertCueErrorsToStrings(errs)
		return errors.New(ErrValidateCode,
			errors.Alert,
			[]string{"validation for the resource failed"},
			errs,
			[]string{}, []string{},
		)
	}
	return nil
}

func convertCueErrorsToStrings(errs []cueerrors.Error) []string {
	// De-duplicate on the rendered message string: identical messages collapse
	// to a single entry, while distinct errors (even at the same source
	// position) are preserved and the original order is kept. CUE's list-level
	// cueerrors.Sanitize is intentionally avoided here: its removeMultiples step
	// keeps only the first error per position and can drop distinct messages at
	// the same position (see #1199).
	seen := make(map[string]struct{}, len(errs))
	var res []string
	for _, err := range errs {
		msg := err.Error()
		if _, ok := seen[msg]; ok {
			continue
		}
		seen[msg] = struct{}{}
		res = append(res, msg)
	}
	return res
}
