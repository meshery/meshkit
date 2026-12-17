package encoding

import (
	"bytes"
	"fmt"

	"github.com/meshery/meshkit/internal/yamlwrite"
	// gopkg.in/yaml.v3 drops a line break at the start of a text.
	"go.yaml.in/yaml/v3"
)

// ToYaml converts input JSON (or YAML) data into YAML while preserving key order.
// It unmarshalls data into yaml.Node instead of map[string]interface{} because
// maps do not preserve field order.
func ToYaml(data []byte) ([]byte, error) {
	var out yaml.Node
	err := yaml.Unmarshal(data, &out)
	if err != nil {
		return nil, ErrDecodeYaml(err)
	}

	if len(out.Content) == 0 {
		return nil, fmt.Errorf("no content found in the yaml file")
	}

	// Recursively set the style of nodes to block style for readable formatting.
	setBlockStyle(out.Content[0])

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err = enc.Encode(out.Content[0])
	return buf.Bytes(), err
}

// setBlockStyle changes the node and all its children to block style.
// In simple terms, it makes the output print on multiple indented lines
// instead of one single inline line that looks like JSON.
func setBlockStyle(n *yaml.Node) {
	n.Style = 0 // Reset style to default (block style).
	// A text that starts with a tab and spans lines would become a literal
	// block that cannot be read back.
	yamlwrite.QuoteTabLedBlock(n)
	for _, child := range n.Content {
		setBlockStyle(child)
	}
}
