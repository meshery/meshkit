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
	if err := encoding.Unmarshal(content, design); err != nil {
		return err
	}
	if !json.Valid(content) {
		// yaml.v3 decodes integers as integers.
		return nil
	}
	return restoreConfigurationIntegers(content, design)
}

// restoreConfigurationIntegers replaces the component configurations decoded by
// encoding/json, which stores untyped numbers as float64 and rounds integers
// above 2^53, with configurations decoded using json.Number. A whole number
// written with a fraction or an exponent is restored too when it fits 64 bits.
func restoreConfigurationIntegers(content []byte, design *pattern.PatternFile) error {
	var exact struct {
		Components []*struct {
			Configuration map[string]interface{} `json:"configuration"`
		} `json:"components"`
	}
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()
	if err := dec.Decode(&exact); err != nil {
		return err
	}
	for i, component := range exact.Components {
		if component == nil || i >= len(design.Components) || design.Components[i] == nil {
			continue
		}
		for key, value := range component.Configuration {
			typed, err := typedJSONNumbers(value)
			if err != nil {
				return err
			}
			component.Configuration[key] = typed
		}
		design.Components[i].Configuration = component.Configuration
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
