package utils

import (
	"reflect"
	"strings"
	"testing"
)

var testMap1 = map[string]interface{}{
	"group Priority Minimum": "sdff",
	"minimum Priority":       34,
}

var testMap2 = map[string]interface{}{
	"group Priority Minimum": map[string]interface{}{
		"spaced Word": "lorem epsum",
	},
	"minimum Priority": 34,
}

var testMap3 = map[string]interface{}{
	"properties": map[string]interface{}{
		"spec": map[string]interface{}{
			"description": "lorem epsum",
			"properties": map[string]interface{}{
				"ca Bundle": "lorem epsum",
				"group":     "lorem epsum",
				"group Priority Minimum": map[string]interface{}{
					"Need Some Space": "lorem epsum",
				},
				"insecure Skip TLS Verify": "lorem epsum",
				"required":                 []string{"groupPriorityMinimum"},
			},
		},
	},
}

var testMap3ExpectedOutput = map[string]interface{}{
	"properties": map[string]interface{}{
		"spec": map[string]interface{}{
			"description": "lorem epsum",
			"properties": map[string]interface{}{
				"caBundle": "lorem epsum",
				"group":    "lorem epsum",
				"groupPriorityMinimum": map[string]interface{}{
					"NeedSomeSpace": "lorem epsum",
				},
				"insecureSkipTLSVerify": "lorem epsum",
				"required":              []string{"groupPriorityMinimum"},
			},
		},
	},
}

func TestTransformMapKeys(t *testing.T) {
	var tests = []struct {
		input  map[string]interface{}
		trFunc func(string) string
		want   map[string]interface{}
	}{
		{testMap1, func(s string) string { return strings.ReplaceAll(s, " ", "") }, map[string]interface{}{
			"groupPriorityMinimum": "sdff",
			"minimumPriority":      34,
		}},
		{testMap2, func(s string) string { return strings.ReplaceAll(s, " ", "") }, map[string]interface{}{
			"groupPriorityMinimum": map[string]interface{}{"spacedWord": "lorem epsum"},
			"minimumPriority":      34,
		}},
		{testMap3, func(s string) string { return strings.ReplaceAll(s, " ", "") }, testMap3ExpectedOutput},
	}

	for _, tt := range tests {
		t.Run("transformMapKeys", func(t *testing.T) {
			ans := TransformMapKeys(tt.input, tt.trFunc)
			if !reflect.DeepEqual(ans, tt.want) {
				t.Errorf("got %v, want %v", ans, tt.want)
			}
		})
	}
}

func TestTransformMapKeysInsideLists(t *testing.T) {
	newInput := func() map[string]interface{} {
		return map[string]interface{}{
			"top key": []interface{}{
				map[string]interface{}{"inner key": 1},
				"plain value",
				[]interface{}{map[string]interface{}{"deep key": 2}},
			},
		}
	}
	input := newInput()
	want := map[string]interface{}{
		"topkey": []interface{}{
			map[string]interface{}{"innerkey": 1},
			"plain value",
			[]interface{}{map[string]interface{}{"deepkey": 2}},
		},
	}
	got := TransformMapKeys(input, func(s string) string { return strings.ReplaceAll(s, " ", "") })
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// the input must not be modified, at any depth
	if !reflect.DeepEqual(input, newInput()) {
		t.Errorf("input was modified: %v", input)
	}
}

func TestTransformMapKeysNilMapBelowListItem(t *testing.T) {
	input := map[string]interface{}{
		"my items":  []interface{}{map[string]interface{}{"nil child": map[string]interface{}(nil)}},
		"nil child": map[string]interface{}(nil),
	}
	want := map[string]interface{}{
		"myitems": []interface{}{map[string]interface{}{"nilchild": map[string]interface{}(nil)}},
		// a nil map reached only through maps still becomes an empty map
		"nilchild": map[string]interface{}{},
	}
	got := TransformMapKeys(input, func(s string) string { return strings.ReplaceAll(s, " ", "") })
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestTransformMapKeysNilAndEmptyLists(t *testing.T) {
	input := map[string]interface{}{
		"nil list":   []interface{}(nil),
		"empty list": []interface{}{},
		"nil map":    []interface{}{map[string]interface{}(nil)},
	}
	got := TransformMapKeys(input, func(s string) string { return strings.ReplaceAll(s, " ", "") })

	nilList, ok := got["nillist"].([]interface{})
	if !ok || nilList != nil {
		t.Errorf("nil list: got %#v, want []interface{}(nil)", got["nillist"])
	}
	emptyList, ok := got["emptylist"].([]interface{})
	if !ok || emptyList == nil || len(emptyList) != 0 {
		t.Errorf("empty list: got %#v, want []interface{}{}", got["emptylist"])
	}
	nilMapList, ok := got["nilmap"].([]interface{})
	if !ok || len(nilMapList) != 1 {
		t.Fatalf("nil map: got %#v, want a list with one element", got["nilmap"])
	}
	if m, ok := nilMapList[0].(map[string]interface{}); !ok || m != nil {
		t.Errorf("nil map in list: got %#v, want map[string]interface{}(nil)", nilMapList[0])
	}
}
