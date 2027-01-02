package kompose

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestVersionCheck(t *testing.T) {
	tests := []struct {
		name    string
		input   DockerComposeFile
		format  bool
		wantErr bool
	}{
		{name: "supported version", input: DockerComposeFile("version: \"3.9\"\nservices: {}"), wantErr: false},
		{name: "unsupported version", input: DockerComposeFile("version: \"4.0\"\nservices: {}"), wantErr: true},
		{name: "missing version", input: DockerComposeFile("services: {}"), wantErr: false},
		{name: "invalid version", input: DockerComposeFile("version: invalid\nservices: {}"), wantErr: true},
		{name: "no version", input: DockerComposeFile("services:\n  web:\n    image: nginx\n"), format: true, wantErr: false},
		{name: "number", input: DockerComposeFile("version: 3.3\n"), format: true, wantErr: false},
		{name: "quoted", input: DockerComposeFile("version: \"3.9\"\n"), format: true, wantErr: false},
		{name: "too new", input: DockerComposeFile("version: \"4.0\"\n"), format: true, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc := tt.input
			if tt.format {
				formatComposeFile(&dc)
			}
			if err := versionCheck(dc); (err != nil) != tt.wantErr {
				t.Errorf("versionCheck() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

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

func TestConvertValidComposeFile(t *testing.T) {
	setIsolatedHome(t)
	compose := DockerComposeFile("version: \"3.8\"\nservices:\n  web:\n    image: nginx\n    ports:\n      - \"8080:80\"\n")
	result, err := Convert(compose)
	if err != nil {
		t.Fatalf("Convert() error = %v", err)
	}
	var foundService, foundDeployment bool
	dec := yaml.NewDecoder(strings.NewReader(result))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				Ports []struct {
					Port       int `yaml:"port"`
					TargetPort any `yaml:"targetPort"`
				} `yaml:"ports"`
				Template struct {
					Spec struct {
						Containers []struct {
							Image string `yaml:"image"`
							Ports []struct {
								ContainerPort int `yaml:"containerPort"`
							} `yaml:"ports"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode Convert() YAML output: %v\n%s", err, result)
		}
		switch doc.Kind {
		case "Service":
			if doc.Metadata.Name == "web" {
				for _, p := range doc.Spec.Ports {
					if p.Port == 8080 && p.TargetPort == 80 {
						foundService = true
					}
				}
			}
		case "Deployment":
			if doc.Metadata.Name == "web" {
				for _, c := range doc.Spec.Template.Spec.Containers {
					if c.Image != "nginx" {
						continue
					}
					for _, p := range c.Ports {
						if p.ContainerPort == 80 {
							foundDeployment = true
						}
					}
				}
			}
		}
	}
	if !foundService {
		t.Errorf("Convert() output missing Service web with port 8080 -> targetPort 80:\n%s", result)
	}
	if !foundDeployment {
		t.Errorf("Convert() output missing Deployment web with nginx container port 80:\n%s", result)
	}
}

func setIsolatedHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".meshery"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}
