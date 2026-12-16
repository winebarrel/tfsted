package tfsted

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// Get returns the value at path as indented JSON.
//
// With wildcards, the result is a map keyed by what the wildcard matched,
// nested once per wildcard.
func (s *State) Get(path string) ([]byte, error) {
	targets, err := s.resolve(path, false, false)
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

// Set sets the value at path and returns the paths that changed. Unless
// override is set, a value other than null is an error.
func (s *State) Set(path, text string, typ Type, override bool) ([]string, error) {
	return s.edit(path, true, (*target).set, func(cur any) (any, error) {
		if cur != nil && !override {
			return nil, errors.New("already has a value (use --override)")
		}
		return parseValue(text, typ, cur)
	})
}

// Append adds an element to the list at path and returns the paths that
// changed. The list is created when there is no value.
func (s *State) Append(path, text string, typ Type) ([]string, error) {
	return s.edit(path, true, (*target).set, func(cur any) (any, error) {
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

// Del deletes the value at path and returns the paths that changed. An
// attribute of a resource becomes null, as Terraform always writes all of
// them. Anything below is removed.
func (s *State) Del(path string) ([]string, error) {
	del := func(t *target, _ any) { t.del() }
	return s.edit(path, false, del, func(cur any) (any, error) {
		if cur == nil {
			return nil, errors.New("no value")
		}
		return nil, nil
	})
}

// edit computes the new value of every target of path with plan, and then
// writes them with apply. Nothing is written if any of them fails.
func (s *State) edit(path string, create bool, apply func(*target, any), plan func(cur any) (any, error)) ([]string, error) {
	targets, err := s.resolve(path, true, create)
	if err != nil {
		return nil, err
	}

	type change struct {
		target *target
		value  any
	}

	var (
		changes []change
		errs    []error
	)

	for _, t := range targets {
		cur, exists := t.get()

		v, err := plan(cur)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.path, err))
			continue
		}

		if !exists || !reflect.DeepEqual(cur, v) {
			changes = append(changes, change{t, v})
		}
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	// Go backwards, as deleting an element moves the ones after it.
	for _, c := range slices.Backward(changes) {
		apply(c.target, c.value)
	}

	changed := make([]string, len(changes))
	for i, c := range changes {
		changed[i] = c.target.path
	}

	return changed, nil
}
