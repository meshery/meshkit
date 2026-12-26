package helm

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
	"helm.sh/helm/v3/pkg/chart"
)

// configMapTemplate returns a ConfigMap template, marked as a hook if hook is not empty.
func configMapTemplate(name, hook string) *chart.File {
	data := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n"
	if hook != "" {
		data += "  annotations:\n    helm.sh/hook: " + hook + "\n"
	}
	return &chart.File{Name: "templates/" + name + ".yaml", Data: []byte(data)}
}

// renderedNames renders a chart and returns the name of every resource in the output, in order.
func renderedNames(t *testing.T, templates ...*chart.File) []string {
	t.Helper()
	out, err := DryRunHelmChart(&chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "0.1.0"},
		Templates: templates,
	}, "")
	if err != nil {
		t.Fatalf("DryRunHelmChart() error = %v", err)
	}

	names := []string{}
	decoder := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var resource struct {
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		err := decoder.Decode(&resource)
		if errors.Is(err, io.EOF) {
			return names
		}
		if err != nil {
			t.Fatalf("output is not valid YAML: %v\n%s", err, out)
		}
		names = append(names, resource.Metadata.Name)
	}
}

func TestDryRunHelmChartHooks(t *testing.T) {
	tests := []struct {
		hook string
		kept bool
	}{
		{"pre-install", true},
		{"post-install", true},
		{"pre-install,pre-upgrade", true},
		{"post-upgrade,post-install", true},
		{"pre-upgrade", false},
		{"post-upgrade", false},
		{"pre-rollback", false},
		{"post-rollback", false},
		{"pre-delete", false},
		{"post-delete", false},
		{"test", false},
	}
	for _, tt := range tests {
		t.Run(tt.hook, func(t *testing.T) {
			want := []string{"plain"}
			if tt.kept {
				want = append(want, "hook")
			}
			got := renderedNames(t, configMapTemplate("hook", tt.hook), configMapTemplate("plain", ""))
			if !slices.Equal(got, want) {
				t.Errorf("rendered resources = %v, want %v", got, want)
			}
		})
	}
}

// Hooks come after the regular resources, whether they run before or after them
// on install. Helm sorts hooks of the same kind by template path.
func TestDryRunHelmChartHookOrder(t *testing.T) {
	got := renderedNames(t,
		configMapTemplate("a-post", "post-install"),
		configMapTemplate("b-pre", "pre-install"),
		configMapTemplate("plain", ""),
	)
	if want := []string{"plain", "a-post", "b-pre"}; !slices.Equal(got, want) {
		t.Errorf("rendered resources = %v, want %v", got, want)
	}
}

func TestDryRunHelmChartOnlyHooks(t *testing.T) {
	got := renderedNames(t, configMapTemplate("first", "pre-install"), configMapTemplate("second", "post-install"))
	if want := []string{"first", "second"}; !slices.Equal(got, want) {
		t.Errorf("rendered resources = %v, want %v", got, want)
	}
}
