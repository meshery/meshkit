package v1beta1

import "testing"

func TestModelFilterCreate(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{name: "valid name", input: map[string]interface{}{"name": "kubernetes"}, want: "kubernetes"},
		{name: "missing name", input: map[string]interface{}{}, want: ""},
		{name: "non-string name", input: map[string]interface{}{"name": 42}, want: ""},
		{name: "nil map", input: nil, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := &ModelFilter{}
			filter.Create(tt.input)
			if filter.Name != tt.want {
				t.Errorf("Name = %q, want %q", filter.Name, tt.want)
			}
		})
	}
}

func TestComponentFilterCreate(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{name: "valid name", input: map[string]interface{}{"name": "pod"}, want: "pod"},
		{name: "missing name", input: map[string]interface{}{}, want: ""},
		{name: "non-string name", input: map[string]interface{}{"name": 42}, want: ""},
		{name: "nil map", input: nil, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := &ComponentFilter{}
			filter.Create(tt.input)
			if filter.Name != tt.want {
				t.Errorf("Name = %q, want %q", filter.Name, tt.want)
			}
		})
	}
}
