package v1alpha3

import "testing"

func TestRelationshipFilterCreate(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{name: "valid kind", input: map[string]interface{}{"kind": "edge"}, want: "edge"},
		{name: "missing kind", input: map[string]interface{}{}, want: ""},
		{name: "non-string kind", input: map[string]interface{}{"kind": 42}, want: ""},
		{name: "nil map", input: nil, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := &RelationshipFilter{}
			filter.Create(tt.input)
			if filter.Kind != tt.want {
				t.Errorf("Kind = %q, want %q", filter.Kind, tt.want)
			}
		})
	}
}
