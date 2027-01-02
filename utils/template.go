package utils

import (
	"bytes"
	"text/template"
)

// MergeToTemplate merges data into the template tpl and returns the result.
//
// Values are rendered verbatim as plain text; MergeToTemplate does NOT
// HTML-escape them, so it is suitable for plain text only. Callers embedding
// the result in HTML must escape or sanitize untrusted values themselves to
// ensure HTML safety.
//
// With missingkey=zero, a missing key renders as the map element type's zero
// value: empty for map[string]string, "<no value>" for
// map[string]interface{} (whose zero value is a nil interface), and 0 for
// map[string]int. A present nil interface value also renders as "<no value>".
func MergeToTemplate(tpl []byte, data interface{}) ([]byte, error) {
	t, err := template.New("template").Option("missingkey=zero").Parse(bytes.NewBuffer(tpl).String())
	if err != nil {
		return nil, err
	}
	buf := bytes.NewBufferString("")
	err = t.Execute(buf, data)
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
