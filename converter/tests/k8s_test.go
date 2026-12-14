package converter_test

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/meshery/meshkit/converter"
	component "github.com/meshery/schemas/models/v1beta2/component"
	pattern "github.com/meshery/schemas/models/v1beta3/design"
	"gopkg.in/yaml.v3"
)

// Exporting a design as Kubernetes manifests (and through them as a Helm
// chart) must keep every configuration string as the design holds it.
// Published Meshery catalog designs carry ConfigMap data whose value starts
// with a newline; the exported manifest used to drop that newline.
func TestNewK8sManifestsFromPatternfile_KeepsLeadingNewline(t *testing.T) {
	data := map[string]interface{}{
		"config.yaml": "\nserver:\n  port: 8080\n",
		"banner":      "\n",
	}
	design := &pattern.PatternFile{
		Components: []*component.ComponentDefinition{{
			DisplayName: "app-config",
			Component:   component.Component{Version: "v1", Kind: "ConfigMap"},
			Configuration: map[string]interface{}{
				"metadata": map[string]interface{}{"namespace": "default"},
				"data":     data,
			},
		}},
	}

	manifests, err := converter.NewK8sManifestsFromPatternfile(design)
	if err != nil {
		t.Fatalf("NewK8sManifestsFromPatternfile() error = %v", err)
	}

	dec := yaml.NewDecoder(bytes.NewBufferString(manifests))
	var configMap map[string]interface{}
	if err := dec.Decode(&configMap); err != nil {
		t.Fatalf("decode exported manifest: %v\nmanifest:\n%s", err, manifests)
	}
	if err := dec.Decode(new(interface{})); !errors.Is(err, io.EOF) {
		t.Fatalf("exported manifests hold more than the one ConfigMap (err = %v)\nmanifest:\n%s", err, manifests)
	}
	if got := configMap["data"]; !reflect.DeepEqual(got, data) {
		t.Fatalf("exported ConfigMap data = %#v, want %#v\nmanifest:\n%s", got, data, manifests)
	}
}
