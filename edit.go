package tfsted

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Get returns the value at path as indented JSON.
//
// With wildcards, the result is a map keyed by what the wildcard matched,
// nested once per wildcard.
func (s *State) Get(path string) ([]byte, error) {
	targets, err := s.resolve(path, false, false, false)
	if err != nil {
		return nil, err
	}

	var errs []error
	out := &object{}

	for _, t := range targets {
		v, ok := t.get()
		if !ok {
			errs = append(errs, fmt.Errorf("%s: no such key", t.path))
			continue
		}

		if len(t.wild) == 0 {
			return encodeJSON(v, false)
		}
		insert(out, t.wild, v)
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	return encodeJSON(out, false)
}

// insert keeps the order of the state instead of sorting the keys, so that
// "10" comes after "9".
func insert(obj *object, keys []string, v any) {
	for _, key := range keys[:len(keys)-1] {
		child, ok := obj.get(key)
		if !ok {
			child = &object{}
			obj.members = append(obj.members, member{key, child})
		}
		obj = child.(*object)
	}
	obj.members = append(obj.members, member{keys[len(keys)-1], v})
}

// Change is an edit of one value, or a renamed key.
type Change struct {
	// Path is the concrete path of the value, without wildcards.
	Path string

	// NewPath is the path after a rename, and empty for any other edit. Old
	// and New are then the values at NewPath, so Old is what is overwritten.
	NewPath string

	// Old and New are the values as compact JSON, or a word in parentheses
	// where there is no value to show: "(none)" without the key,
	// "(deleted)" for a removed map key or list element, and "(sensitive)"
	// below an attribute that the state marks as sensitive.
	Old string
	New string
}

func newChange(t *target, v any, del bool) (Change, error) {
	old, exists := t.get()
	c := Change{Path: t.path, Old: "(none)", New: "(deleted)"}

	show := func(v any) (string, error) {
		if t.sensitive && v != nil {
			return "(sensitive)", nil
		}
		return compactJSON(v)
	}

	var err error
	if exists {
		if c.Old, err = show(old); err != nil {
			return c, err
		}
	}

	if !del || t.topLevel {
		if c.New, err = show(v); err != nil {
			return c, err
		}
	}

	return c, nil
}

// Set sets the value at path and returns the changes. Unless
// overwrite is set, a value other than null is an error.
func (s *State) Set(path, text string, typ Type, overwrite bool) ([]Change, error) {
	return s.edit(path, true, false, false, func(cur any) (any, error) {
		if cur != nil && !overwrite {
			return nil, errors.New("already has a value (use --overwrite)")
		}
		return parseValue(text, typ, cur)
	})
}

// Append adds an element to the list at path and returns the changes. The
// list is created when there is no value.
func (s *State) Append(path, text string, typ Type) ([]Change, error) {
	return s.edit(path, true, false, false, func(cur any) (any, error) {
		if cur == nil {
			cur = &array{}
		}

		list, ok := cur.(*array)
		if !ok {
			return nil, errors.New("not a list")
		}

		var like any
		if i := slices.IndexFunc(list.elems, func(e any) bool { return e != nil }); i >= 0 {
			like = list.elems[i]
		}

		v, err := parseValue(text, typ, like)
		if err != nil {
			return nil, err
		}

		if slices.ContainsFunc(list.elems, func(e any) bool { return equal(e, v) }) {
			return nil, errors.New("already has the same element")
		}

		return &array{elems: append(slices.Clone(list.elems), v)}, nil
	})
}

// Delete deletes the value at path and returns the changes. An attribute of a
// resource becomes null, as Terraform always writes all of them. Anything
// below is removed.
//
// No value at path is an error. With force, it is skipped instead, and a map
// key or list element that is null is removed. A resource that is not in the
// state is still an error.
func (s *State) Delete(path string, force bool) ([]Change, error) {
	return s.edit(path, false, true, force, func(cur any) (any, error) {
		if cur == nil && !force {
			return nil, errors.New("no value")
		}
		return nil, nil
	})
}

// Rename changes the map key at path to key, which is taken literally, and
// returns the changes. Unless overwrite is set, a value other than null at the
// new key is an error.
//
// No key at path is an error. With force, it is skipped instead. A resource
// that is not in the state is still an error.
//
// The attributes of a resource cannot be renamed, as the schema of the
// provider decides their names.
func (s *State) Rename(path, key string, overwrite, force bool) ([]Change, error) {
	if key == "" {
		return nil, errors.New("the new key is empty")
	}

	targets, err := s.resolve(path, true, false, force)
	if err != nil {
		return nil, err
	}

	var (
		applies []func()
		changes []Change
		errs    []error
	)

	seen := map[*object]bool{}

	for _, t := range targets {
		v, c, err := t.planRename(key, overwrite, force)
		if err == nil && seen[t.parent] {
			err = fmt.Errorf("another key of the same map is renamed to %q too", key)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.path, err))
			continue
		}
		seen[t.parent] = true

		if c == nil {
			continue
		}
		changes = append(changes, *c)

		applies = append(applies, func() {
			t.parent.delete(t.key)
			t.parent.set(key, v)
		})
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	for _, apply := range applies {
		apply()
	}

	return changes, nil
}

// planRename returns the value to move to key and the change, which is nil
// if t already has that key, or if t does not exist and force is set.
func (t *target) planRename(key string, overwrite, force bool) (any, *Change, error) {
	switch {
	case t.parent == nil:
		return nil, nil, errors.New("a list element has no key to rename")
	case t.topLevel:
		return nil, nil, errors.New("an attribute of a resource cannot be renamed")
	}

	v, ok := t.get()
	if !ok {
		if force {
			return nil, nil, nil
		}
		return nil, nil, errors.New("no such key")
	}

	if key == t.key {
		return v, nil, nil
	}

	dst := *t
	dst.key = key
	dst.path = joinKey(strings.TrimSuffix(t.path, joinKey("", t.key)), key)

	if cur, _ := dst.get(); cur != nil && !overwrite {
		return nil, nil, fmt.Errorf("%s already has a value (use --overwrite)", dst.path)
	}

	c, err := newChange(&dst, v, false)
	if err != nil {
		return nil, nil, err
	}
	c.Path, c.NewPath = t.path, dst.path

	return v, &c, nil
}

// edit computes the new value of every target of path with plan, and then
// sets or deletes them. Nothing is written if any of them fails. With force,
// places that do not exist are skipped.
func (s *State) edit(path string, create, del, force bool, plan func(cur any) (any, error)) ([]Change, error) {
	targets, err := s.resolve(path, true, create, force)
	if err != nil {
		return nil, err
	}

	var (
		applies []func()
		changes []Change
		errs    []error
	)

	for _, t := range targets {
		cur, exists := t.get()

		v, err := plan(cur)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.path, err))
			continue
		}

		unchanged := exists && reflect.DeepEqual(cur, v)
		if del {
			// Deleting a null map key or list element is a change.
			unchanged = !exists || (t.topLevel && cur == nil)
		}
		if unchanged {
			continue
		}

		c, err := newChange(t, v, del)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c)

		if del {
			applies = append(applies, t.delete)
		} else {
			applies = append(applies, func() { t.set(v) })
		}
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	// Go backwards, as deleting an element moves the ones after it.
	for _, apply := range slices.Backward(applies) {
		apply()
	}

	return changes, nil
}
