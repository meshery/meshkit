package encoding

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/meshery/meshkit/internal/yamlwrite"
	// gopkg.in/yaml.v3 drops a line break at the start of a text.
	"go.yaml.in/yaml/v3"
)

// ToYaml converts input JSON (or YAML) data into YAML while preserving key order.
// It unmarshals data into yaml.Node instead of map[string]interface{} because
// maps do not preserve field order. Multi-document input is converted document
// by document so that no document is dropped.
func ToYaml(data []byte) ([]byte, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)

	documents := 0
	for {
		var out yaml.Node
		err := decoder.Decode(&out)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrDecodeYaml(err)
		}
		if len(out.Content) == 0 {
			continue
		}

		// Recursively set the style of nodes to block style for readable formatting.
		if out.Content[0].Tag == "!!null" {
			// Preserve an empty document as an explicit null instead of a blank line.
			out.Content[0].Value = "null"
		}
		setBlockStyle(out.Content[0])

		if err := enc.Encode(out.Content[0]); err != nil {
			return nil, err
		}
		documents++
	}

	if documents == 0 {
		return nil, fmt.Errorf("no content found in the yaml file")
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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
