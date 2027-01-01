package component

import (
	"encoding/json"
	"errors"
	"slices"

	"cuelang.org/go/cue"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/kubernetes"
	"github.com/meshery/meshkit/utils/manifests"
)

// Remove the fields which is either not required by end user (like status) or is prefilled by system (like apiVersion, kind and metadata)
var fieldsToDelete = [4]string{"apiVersion", "kind", "status", "metadata"}

// extracts the JSONSCHEMA of the CRD and outputs the json encoded string of the schema
func getSchema(parsedCrd cue.Value, pathConf CuePathConfig) (string, error) {
	schema := map[string]interface{}{}
	specCueVal, err := utils.Lookup(parsedCrd, pathConf.SpecPath)
	if err != nil {
		return "", err
	}
	marshalledJson, err := specCueVal.MarshalJSON()
	if err != nil {
		return "", ErrGetSchema(err)
	}
	err = json.Unmarshal(marshalledJson, &schema)
	if err != nil {
		return "", ErrGetSchema(err)
	}
	if schema == nil {
		return "", ErrGetSchema(errors.New("openAPIV3Schema is null"))
	}
	resourceId, err := extractCueValueFromPath(parsedCrd, pathConf.IdentifierPath)
	if err != nil {
		return "", ErrGetSchema(err)
	}

	updatedProps, err := UpdateProperties(specCueVal, cue.ParsePath(pathConf.PropertiesPath), resourceId)

	if err != nil {
		return "", err
	}

	schema = updatedProps
	DeleteFields(schema)

	(schema)["title"] = manifests.FormatToReadableString(resourceId)
	var output []byte
	output, err = json.MarshalIndent(schema, "", " ")
	if err != nil {
		return "", ErrGetSchema(err)
	}
	return string(output), nil
}

func extractCueValueFromPath(crd cue.Value, pathConf string) (string, error) {
	cueRes, err := utils.Lookup(crd, pathConf)
	if err != nil {
		return "", err
	}
	res, err := cueRes.String()
	if err != nil {
		return "", err
	}
	return res, nil
}

// DeleteFields removes the fields that are not required or prefilled from the
// top level of a schema: from its properties, and from its required list, so
// that the schema does not require a field it no longer describes. Nested
// schemas are left alone, as a field with the same name there is the user's own.
func DeleteFields(m map[string]interface{}) {
	if prop, ok := m["properties"].(map[string]interface{}); ok {
		for _, f := range fieldsToDelete {
			delete(prop, f)
		}
	}

	required, ok := m["required"].([]interface{})
	if !ok {
		return
	}
	kept := make([]interface{}, 0, len(required))
	for _, field := range required {
		if name, ok := field.(string); ok && slices.Contains(fieldsToDelete[:], name) {
			continue
		}
		kept = append(kept, field)
	}
	if len(kept) == 0 {
		// Some JSON Schema drafts do not allow an empty required list.
		delete(m, "required")
		return
	}
	m["required"] = kept
}

func FilterCRDs(manifests [][]byte) ([]string, []error) {
	var errs []error
	var filteredManifests []string
	for _, m := range manifests {
		isCrd := kubernetes.IsCRD(string(m))
		if isCrd {
			filteredManifests = append(filteredManifests, string(m))
		}
	}
	return filteredManifests, errs
}
