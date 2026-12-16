package encoding

import (
	"bytes"
	"fmt"
	"strings"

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
	if n.Kind == yaml.ScalarNode && strings.HasPrefix(n.Value, "\t") && strings.Contains(n.Value, "\n") {
		// The encoder writes a text with a line break as a literal block, and
		// that block's header gives no indentation indicator when the text
		// starts with a tab. gopkg.in/yaml.v2 and both yaml.v3 modules then
		// meet the tab while still working out the block's indentation and
		// reject the whole document ("found a tab character where an
		// indentation space is expected"). A double-quoted scalar reads back
		// exactly; tabs later in a text keep the literal block.
		n.Style = yaml.DoubleQuotedStyle
	}
	for _, child := range n.Content {
		setBlockStyle(child)
	}
}
