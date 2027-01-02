package controllers

import (
	"testing"

	v1 "k8s.io/api/core/v1"
)

func TestGetImageVersionOfContainer(t *testing.T) {
	const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tests := []struct {
		name  string
		image string
		want  string
	}{
		{"tag", "meshery/meshery-operator:stable-latest", "stable-latest"},
		{"no repository path", "nats:2.10.14-alpine", "2.10.14-alpine"},
		{"registry with a port", "registry.example.com:5000/meshery/meshery-operator:v1.0.2", "v1.0.2"},
		{"registry with a port and no tag", "localhost:5000/nats", ""},
		{"tag and digest", "nats:2.10.14-alpine" + digest, "2.10.14-alpine"},
		{"registry with a port, tag and digest", "localhost:5000/nats:2.10.14" + digest, "2.10.14"},
		{"digest only", "nats" + digest, ""},
		{"no tag", "meshery/meshery-operator", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			template := v1.PodTemplateSpec{Spec: v1.PodSpec{Containers: []v1.Container{
				{Name: "sidecar", Image: "example.com/sidecar:v9"},
				{Name: "nats", Image: tt.image},
				{Name: "reloader", Image: "example.com/reloader:v8"},
			}}}
			if got := getImageVersionOfContainer(template, "nats"); got != tt.want {
				t.Errorf("getImageVersionOfContainer(%q) = %q, want %q", tt.image, got, tt.want)
			}
		})
	}
}
