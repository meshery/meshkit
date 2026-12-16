package helm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

// A manifest that is not part of a Helm chart is read and written back as
// YAML; a text that starts with a line break keeps it (meshery/meshkit
// issue 1320), and one that starts with a tab still reads back.
func TestConvertToK8sManifest_KeepsLeadingNewline(t *testing.T) {
	const manifest = `apiVersion: v1
kind: ConfigMap
metadata:
  name: scripts
  labels:
    app: demo
data:
  start.sh: "\n#!/bin/sh\necho ready\n"
  banner: |2

    Welcome
  empty-first-line: "\n"
  recipe: "\tgo build ./...\n\tgo test ./...\n"
`
	path := filepath.Join(t.TempDir(), "configmap.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var out bytes.Buffer
	if err := ConvertToK8sManifest(path, "", &out); err != nil {
		t.Fatalf("ConvertToK8sManifest: %v", err)
	}

	type configMap struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name   string            `yaml:"name"`
			Labels map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
		Data map[string]string `yaml:"data"`
	}
	var docs []configMap
	dec := yaml.NewDecoder(&out)
	for {
		var doc configMap
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("output is not valid YAML: %v\n%s", err, out.String())
		}
		if doc.Kind != "" {
			docs = append(docs, doc)
		}
	}
	if len(docs) != 1 {
		t.Fatalf("got %d manifests, want 1", len(docs))
	}
	got := docs[0]
	if got.Kind != "ConfigMap" || got.Metadata.Name != "scripts" || got.Metadata.Labels["app"] != "demo" {
		t.Errorf("manifest = %+v, want the ConfigMap scripts labelled app: demo", got)
	}
	want := map[string]string{
		"start.sh":         "\n#!/bin/sh\necho ready\n",
		"banner":           "\nWelcome\n",
		"empty-first-line": "\n",
		"recipe":           "\tgo build ./...\n\tgo test ./...\n",
	}
	for key, text := range want {
		if got.Data[key] != text {
			t.Errorf("data[%s] = %q, want %q", key, got.Data[key], text)
		}
	}
}

// A text in a list that spans lines and starts with a line break or a space
// reads back as written. At yaml.Marshal's indent of 4 the emitter gives such
// a list item an indentation indicator its lines do not follow, so the
// manifest came out unreadable.
func TestConvertToK8sManifest_KeepsListTexts(t *testing.T) {
	const manifest = `apiVersion: v1
kind: Pod
metadata:
  name: worker
spec:
  containers:
  - name: worker
    image: busybox
    command: ["/bin/sh", "-c", "\nset -e\nexec worker\n"]
    args: ["  --verbose\n--once\n"]
    env:
    - name: BANNER
      value: "\nWelcome\n"
`
	path := filepath.Join(t.TempDir(), "pod.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var out bytes.Buffer
	if err := ConvertToK8sManifest(path, "", &out); err != nil {
		t.Fatalf("ConvertToK8sManifest: %v", err)
	}

	type pod struct {
		Kind string `yaml:"kind"`
		Spec struct {
			Containers []struct {
				Command []string `yaml:"command"`
				Args    []string `yaml:"args"`
				Env     []struct {
					Name  string `yaml:"name"`
					Value string `yaml:"value"`
				} `yaml:"env"`
			} `yaml:"containers"`
		} `yaml:"spec"`
	}
	var docs []pod
	dec := yaml.NewDecoder(&out)
	for {
		var doc pod
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("output is not valid YAML: %v\n%s", err, out.String())
		}
		if doc.Kind != "" {
			docs = append(docs, doc)
		}
	}
	if len(docs) != 1 || len(docs[0].Spec.Containers) != 1 {
		t.Fatalf("got %d manifests, want 1 Pod with 1 container; output:\n%s", len(docs), out.String())
	}
	c := docs[0].Spec.Containers[0]
	if want := []string{"/bin/sh", "-c", "\nset -e\nexec worker\n"}; !slices.Equal(c.Command, want) {
		t.Errorf("command = %q, want %q", c.Command, want)
	}
	if want := []string{"  --verbose\n--once\n"}; !slices.Equal(c.Args, want) {
		t.Errorf("args = %q, want %q", c.Args, want)
	}
	if len(c.Env) != 1 || c.Env[0].Value != "\nWelcome\n" {
		t.Errorf("env = %+v, want BANNER = %q", c.Env, "\nWelcome\n")
	}
}
