package utils

import (
	"testing"
	"unsafe"
)

func TestIsInterfaceNilZeroValues(t *testing.T) {
	var typedNilPointer *int
	var typedNilMap map[string]int
	var typedNilSlice []int
	var typedNilChannel chan int
	var typedNilFunc func()
	var typedNilUnsafePointer unsafe.Pointer
	nonNil := 42

	tests := []struct {
		name  string
		value interface{}
		want  bool
	}{
		{
			name:  "untyped nil",
			value: nil,
			want:  true,
		},
		{
			name:  "typed nil pointer",
			value: typedNilPointer,
			want:  true,
		},
		{
			name:  "typed nil map",
			value: typedNilMap,
			want:  true,
		},
		{
			name:  "typed nil slice",
			value: typedNilSlice,
			want:  true,
		},
		{
			name:  "typed nil channel",
			value: typedNilChannel,
			want:  true,
		},
		{
			name:  "typed nil func",
			value: typedNilFunc,
			want:  true,
		},
		{
			name:  "typed nil unsafe pointer",
			value: typedNilUnsafePointer,
			want:  true,
		},
		{
			name:  "non-nil pointer",
			value: &nonNil,
			want:  false,
		},
		{
			name:  "empty string",
			value: "",
			want:  false,
		},
		{
			name:  "zero int",
			value: 0,
			want:  false,
		},
		{
			name:  "false",
			value: false,
			want:  false,
		},
		{
			name:  "zero struct",
			value: struct{ Name string }{},
			want:  false,
		},
		{
			name:  "empty slice",
			value: []int{},
			want:  false,
		},
		{
			name:  "empty map",
			value: map[string]int{},
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsInterfaceNil(tt.value); got != tt.want {
				t.Errorf("IsInterfaceNil(%#v) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestCastZeroValues(t *testing.T) {
	if got, err := Cast[string](""); err != nil || got != "" {
		t.Errorf("Cast[string](\"\") = %q, %v; want empty string and no error", got, err)
	}
	if got, err := Cast[int](0); err != nil || got != 0 {
		t.Errorf("Cast[int](0) = %d, %v; want 0 and no error", got, err)
	}
	if got, err := Cast[bool](false); err != nil || got {
		t.Errorf("Cast[bool](false) = %v, %v; want false and no error", got, err)
	}
	var typedNil *string
	if got, err := Cast[*string](typedNil); err != nil || got != nil {
		t.Errorf("Cast[*string](typed nil) = %v, %v; want nil and no error", got, err)
	}
	if _, err := Cast[string](nil); err == nil {
		t.Error("Cast[string](nil) returned no error, want an error")
	}
}
