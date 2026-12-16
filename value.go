package tfsted

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Type is how a value given as text is interpreted.
type Type string

const (
	// TypeAuto follows the type of the existing value. Without one, the
	// type is guessed from the text.
	TypeAuto   Type = "auto"
	TypeString Type = "string"
	TypeNumber Type = "number"
	TypeBool   Type = "bool"
	// TypeJSON is any JSON value, such as a list or a map.
	TypeJSON Type = "json"
)

var numberPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// parseValue converts text to a JSON value. like is the existing value, or
// nil when there is none.
func parseValue(text string, typ Type, like any) (any, error) {
	switch typ {
	case TypeString:
		return text, nil
	case TypeNumber:
		return parseNumber(text)
	case TypeBool:
		return parseBool(text)
	case TypeJSON:
		return parseJSON(text)
	case TypeAuto, "":
	default:
		return nil, fmt.Errorf("unknown type %q", typ)
	}

	if text == "null" {
		return nil, nil
	}

	switch like.(type) {
	case string:
		if strings.HasPrefix(text, `"`) {
			return parseJSON(text)
		}
		return text, nil
	case json.Number:
		return parseNumber(text)
	case bool:
		return parseBool(text)
	case *array:
		v, err := parseJSON(text)
		if _, ok := v.(*array); err != nil || !ok {
			return nil, errors.New("the existing value is a list, but the new value is not a JSON list")
		}
		return v, nil
	case *object:
		v, err := parseJSON(text)
		if _, ok := v.(*object); err != nil || !ok {
			return nil, errors.New("the existing value is a map, but the new value is not a JSON object")
		}
		return v, nil
	}

	switch {
	case text == "true" || text == "false":
		return text == "true", nil
	case numberPattern.MatchString(text):
		return json.Number(text), nil
	case text != "" && strings.ContainsRune(`[{"`, rune(text[0])):
		return parseJSON(text)
	}

	return text, nil
}

func parseNumber(text string) (any, error) {
	if !numberPattern.MatchString(text) {
		return nil, errors.New("the value is not a number")
	}
	return json.Number(text), nil
}

func parseBool(text string) (any, error) {
	if text != "true" && text != "false" {
		return nil, errors.New("the value is not true or false")
	}
	return text == "true", nil
}

func parseJSON(text string) (any, error) {
	v, err := decodeJSON([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("the value is not valid JSON: %w (use --type string for a plain string)", err)
	}
	return v, nil
}

// equal reports whether Terraform would read a and b as the same value.
// Terraform converts scalars to the type in the schema, so "80" equals 80.
func equal(a, b any) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case *array:
		b, ok := b.(*array)
		if !ok || len(a.elems) != len(b.elems) {
			return false
		}
		for i := range a.elems {
			if !equal(a.elems[i], b.elems[i]) {
				return false
			}
		}
		return true
	case *object:
		b, ok := b.(*object)
		if !ok || len(a.members) != len(b.members) {
			return false
		}
		for _, m := range a.members {
			if v, ok := b.get(m.key); !ok || !equal(m.value, v) {
				return false
			}
		}
		return true
	}

	switch b.(type) {
	case nil, *array, *object:
		return false
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}
