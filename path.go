package tfsted

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type stepKind int

const (
	stepBare  stepKind = iota // .name or .0: a name, a key or an index
	stepKey                   // ["key"]
	stepIndex                 // [0]
	stepWild                  // .* or [*]

	// stepKeyword is "module" or "data" in the address of a resource. A
	// wildcard does not match it.
	stepKeyword
)

type step struct {
	kind stepKind
	text string
}

func (st step) String() string {
	switch st.kind {
	case stepKey:
		return "[" + quoteKey(st.text) + "]"
	case stepIndex:
		return "[" + st.text + "]"
	}
	return st.text
}

// matchName reports whether st selects a module name, a resource type or a
// resource name.
func (st step) matchName(name string) bool {
	return st.kind == stepWild || (st.kind == stepBare && st.text == name)
}

// matchKey reports whether st selects an instance key or a list index, where
// key is either a stepKey or a stepIndex.
func (st step) matchKey(key step) bool {
	switch st.kind {
	case stepWild:
		return true
	case stepBare:
		return st.text == key.text
	}
	return st == key
}

func parsePath(src string) ([]step, error) {
	steps, err := parseSteps(src)
	if err != nil {
		return nil, fmt.Errorf("invalid path %q: %w", src, err)
	}
	return steps, nil
}

func parseSteps(src string) ([]step, error) {
	var steps []step
	rest := src

	for first := true; first || rest != ""; first = false {
		if !first && rest[0] == '[' {
			st, r, err := parseBracket(rest)
			if err != nil {
				return nil, err
			}
			steps, rest = append(steps, st), r
			continue
		}

		if !first {
			if rest[0] != '.' {
				return nil, fmt.Errorf("expected '.' or '[' before %q", rest)
			}
			rest = rest[1:]
		}

		end := strings.IndexAny(rest, ".[]\"")
		if end < 0 {
			end = len(rest)
		}

		name := rest[:end]
		rest = rest[end:]

		switch {
		case name == "":
			return nil, errors.New("empty name")
		case name == "*":
			steps = append(steps, step{kind: stepWild, text: name})
		case strings.Contains(name, "*"):
			return nil, fmt.Errorf("%q: '*' matches only a whole name (use [\"...\"] for a literal '*')", name)
		default:
			steps = append(steps, step{kind: stepBare, text: name})
		}
	}

	return steps, nil
}

var indexPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// parseBracket parses a leading [0], ["key"] or [*].
func parseBracket(src string) (step, string, error) {
	if strings.HasPrefix(src, `["`) {
		quoted, err := strconv.QuotedPrefix(src[1:])
		if err != nil {
			return step{}, "", fmt.Errorf("invalid key %s", src)
		}

		rest, ok := strings.CutPrefix(src[1+len(quoted):], "]")
		if !ok {
			return step{}, "", fmt.Errorf("missing ']' after %s", quoted)
		}

		key, err := strconv.Unquote(quoted)
		if err != nil {
			return step{}, "", fmt.Errorf("invalid key %s", quoted)
		}
		return step{kind: stepKey, text: keyUnescaper.Replace(key)}, rest, nil
	}

	inner, rest, ok := strings.Cut(src[1:], "]")

	switch {
	case !ok:
		return step{}, "", errors.New("missing ']'")
	case inner == "*":
		return step{kind: stepWild, text: inner}, rest, nil
	case indexPattern.MatchString(inner):
		return step{kind: stepIndex, text: inner}, rest, nil
	}

	return step{}, "", fmt.Errorf("invalid key [%s]: a key that is not a number must be quoted", inner)
}

// Terraform addresses quote keys like HCL strings, where the template
// markers are escaped too.
var (
	keyEscaper   = strings.NewReplacer("${", "$${", "%{", "%%{")
	keyUnescaper = strings.NewReplacer("$${", "${", "%%{", "%{")
)

func quoteKey(key string) string {
	return keyEscaper.Replace(strconv.Quote(key))
}

var identPattern = regexp.MustCompile(`^[\pL_][\pL\pN_-]*$`)

func joinKey(path, key string) string {
	if identPattern.MatchString(key) {
		return path + "." + key
	}
	return path + "[" + quoteKey(key) + "]"
}
