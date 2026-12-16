package tfsted

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// JSON values are decoded into nil, bool, string, json.Number, *array and
// *object. Unlike map[string]any, *object keeps the order of its keys, so
// that the parts of a state that are not edited are written back unchanged.

type member struct {
	key   string
	value any
}

type object struct {
	members []member
}

type array struct {
	elems []any
}

func (o *object) index(key string) int {
	return slices.IndexFunc(o.members, func(m member) bool { return m.key == key })
}

func (o *object) get(key string) (any, bool) {
	if i := o.index(key); i >= 0 {
		return o.members[i].value, true
	}
	return nil, false
}

// set replaces the value of key. Terraform writes attributes sorted by name,
// so a new key goes before the first key that is greater.
func (o *object) set(key string, value any) {
	if i := o.index(key); i >= 0 {
		o.members[i].value = value
		return
	}

	i := slices.IndexFunc(o.members, func(m member) bool { return m.key > key })
	if i < 0 {
		i = len(o.members)
	}
	o.members = slices.Insert(o.members, i, member{key, value})
}

func (o *object) delete(key string) {
	o.members = slices.DeleteFunc(o.members, func(m member) bool { return m.key == key })
}

func decodeJSON(src []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(src))
	dec.UseNumber()

	v, err := decodeValue(dec)
	if errors.Is(err, io.EOF) {
		return nil, io.ErrUnexpectedEOF
	} else if err != nil {
		return nil, err
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}

	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}

	switch tok {
	case json.Delim('{'):
		obj := &object{}
		seen := map[string]bool{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}

			key := k.(string) // the decoder rejects any other key
			if seen[key] {
				return nil, fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = true

			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			obj.members = append(obj.members, member{key, v})
		}
		_, err := dec.Token()
		return obj, err
	case json.Delim('['):
		arr := &array{}
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			arr.elems = append(arr.elems, v)
		}
		_, err := dec.Token()
		return arr, err
	}

	return tok, nil
}

// encodeJSON formats v like Terraform does: indented by two spaces, with a
// trailing newline. Terraform also escapes <, > and & in a state.
func encodeJSON(v any, escapeHTML bool) ([]byte, error) {
	var compact bytes.Buffer
	enc := json.NewEncoder(&compact)
	enc.SetEscapeHTML(escapeHTML)
	if err := encodeValue(&compact, enc, v); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	if err := json.Indent(&out, compact.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')

	return out.Bytes(), nil
}

// compactJSON formats v in one line, to be shown to a person.
func compactJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := encodeValue(&buf, enc, v)
	return buf.String(), err
}

func encodeValue(buf *bytes.Buffer, enc *json.Encoder, v any) error {
	switch v := v.(type) {
	case *object:
		buf.WriteByte('{')
		for i, m := range v.members {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := enc.Encode(m.key); err != nil {
				return err
			}
			buf.Truncate(buf.Len() - 1) // newline added by Encode
			buf.WriteByte(':')
			if err := encodeValue(buf, enc, m.value); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	case *array:
		buf.WriteByte('[')
		for i, e := range v.elems {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := encodeValue(buf, enc, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	}

	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Truncate(buf.Len() - 1)
	return nil
}
