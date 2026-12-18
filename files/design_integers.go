package files

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/meshery/meshkit/encoding"
	pattern "github.com/meshery/schemas/models/v1beta3/design"
)

// unmarshalDesignContent decodes a JSON or YAML design file and keeps every
// integer in a component's configuration exact.
func unmarshalDesignContent(content []byte, design *pattern.PatternFile) error {
	if !json.Valid(content) {
		// yaml.v3 decodes integers as integers.
		return encoding.Unmarshal(content, design)
	}

	var decoded pattern.PatternFile
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err == nil {
		if err := restoreConfigurationIntegers(&decoded); err != nil {
			return err
		}
		*design = decoded
		return nil
	}

	// Preserve the existing fallback for JSON-shaped YAML documents that
	// encoding/json rejects but encoding.Unmarshal can decode as YAML.
	return encoding.Unmarshal(content, design)
}

// restoreConfigurationIntegers replaces the json.Number values produced by the
// UseNumber decode of design with exact integers, so component configurations
// keep the identity assigned by that same decode instead of being matched back
// to components from a separate decode. A whole number written with a fraction
// or an exponent is restored too when it fits 64 bits.
func restoreConfigurationIntegers(design *pattern.PatternFile) error {
	for _, component := range design.Components {
		if component == nil {
			continue
		}
		for key, value := range component.Configuration {
			typed, err := typedJSONNumbers(value)
			if err != nil {
				return err
			}
			component.Configuration[key] = typed
		}
	}
	return nil
}

func typedJSONNumbers(value interface{}) (interface{}, error) {
	switch v := value.(type) {
	case json.Number:
		if i, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return i, nil
		}
		if u, err := strconv.ParseUint(v.String(), 10, 64); err == nil {
			return u, nil
		}
		if whole, ok := wholeJSONNumber(v.String()); ok {
			return whole, nil
		}
		if f, err := v.Float64(); err == nil {
			return f, nil
		}
		return v.String(), nil
	case map[string]interface{}:
		for key, nested := range v {
			typed, err := typedJSONNumbers(nested)
			if err != nil {
				return nil, err
			}
			v[key] = typed
		}
	case []interface{}:
		for i, nested := range v {
			typed, err := typedJSONNumbers(nested)
			if err != nil {
				return nil, err
			}
			v[i] = typed
		}
	}
	return value, nil
}

func wholeJSONNumber(literal string) (interface{}, bool) {
	s := literal
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")

	exp := 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil {
			return nil, false
		}
		exp = e
		s = s[:i]
	}
	intPart, fracPart, _ := strings.Cut(s, ".")

	digits := intPart + fracPart
	point := len(intPart) + exp
	trimmed := strings.TrimLeft(digits, "0")
	point -= len(digits) - len(trimmed)
	digits = trimmed
	if digits == "" {
		return int64(0), true
	}
	if point < 0 || point > 20 {
		return nil, false
	}
	if len(digits) > point {
		if strings.Trim(digits[point:], "0") != "" {
			return nil, false
		}
		digits = digits[:point]
	} else {
		digits += strings.Repeat("0", point-len(digits))
	}

	if neg {
		if i, err := strconv.ParseInt("-"+digits, 10, 64); err == nil {
			return i, true
		}
		return nil, false
	}
	if i, err := strconv.ParseInt(digits, 10, 64); err == nil {
		return i, true
	}
	if u, err := strconv.ParseUint(digits, 10, 64); err == nil {
		return u, true
	}
	return nil, false
}
