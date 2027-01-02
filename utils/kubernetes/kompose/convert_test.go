package kompose

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// formatComposeFile rewrites the compose version as text so that 3.3 and
// "3.3" read the same; the text it writes reads back as the text it read,
// including a leading line break (meshery/meshkit issue 1320) or a leading
// tab before a line break.
func TestFormatComposeFile_KeepsVersionText(t *testing.T) {
	tests := []struct {
		name    string
		compose string
		want    string
	}{
		{"number", "version: 3.3\nservices:\n  web:\n    image: nginx\n", "3.3"},
		{"quoted", "version: \"3.8\"\nservices:\n  web:\n    image: nginx\n", "3.8"},
		{"leading line break", "version: \"\\n3\"\n", "\n3"},
		{"leading tab", "version: \"\\t\\n3\"\n", "\t\n3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc := DockerComposeFile(tt.compose)
			formatComposeFile(&dc)
			var got map[string]any
			if err := yaml.Unmarshal(dc, &got); err != nil {
				t.Fatalf("output is not valid YAML: %v\n%s", err, dc)
			}
			if got["version"] != tt.want {
				t.Errorf("version = %#v, want %q; output:\n%s", got["version"], tt.want, dc)
			}
		})
	}
}

func TestVersionCheck(t *testing.T) {
	tests := []struct {
		name    string
		compose string
		wantErr bool
	}{
		{"no version", "services:\n  web:\n    image: nginx\n", false},
		{"number", "version: 3.3\n", false},
		{"quoted", "version: \"3.9\"\n", false},
		{"too new", "version: \"4.0\"\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc := DockerComposeFile(tt.compose)
			formatComposeFile(&dc)
			if err := versionCheck(dc); (err != nil) != tt.wantErr {
				t.Errorf("versionCheck error = %v, want error %v", err, tt.wantErr)
			}
		})
	}
}

// A NetworkPolicy from Kompose admits only the app's own pods, so it would
// block the ports that the Compose file publishes.
func TestConvertAddsNoNetworkPolicy(t *testing.T) {
	emptyHome(t)
	result, err := Convert(DockerComposeFile(webCompose))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result, "kind: NetworkPolicy") || strings.Contains(result, "io.kompose.network/") {
		t.Errorf("Convert restricted the network of the app:\n%s", result)
	}
}
