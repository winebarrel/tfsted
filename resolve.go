package tfsted

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// target is a place in the state selected by a path.
type target struct {
	path string
	// wild is what each wildcard of the path matched.
	wild []string

	// The place is either parent[key] or list[index]. Both are nil for a
	// whole resource, which can only be read.
	parent *object
	key    string
	list   *array
	index  int

	// missing are the maps to create below the place.
	missing []string

	// topLevel is set for an attribute of a resource.
	topLevel bool

	// sensitive is set below an attribute that the state marks as sensitive.
	sensitive bool

	// whole is the value of a whole resource.
	whole any
}

func (t *target) get() (any, bool) {
	switch {
	case len(t.missing) > 0:
		return nil, false
	case t.parent != nil:
		return t.parent.get(t.key)
	case t.list != nil:
		return t.list.elems[t.index], true
	}
	return t.whole, true
}

func (t *target) set(v any) {
	for _, key := range slices.Backward(t.missing) {
		v = &object{members: []member{{key, v}}}
	}

	if t.parent != nil {
		t.parent.set(t.key, v)
	} else {
		t.list.elems[t.index] = v
	}
}

func (t *target) delete() {
	switch {
	case t.topLevel:
		t.parent.set(t.key, nil)
	case t.parent != nil:
		t.parent.delete(t.key)
	default:
		t.list.elems = slices.Delete(t.list.elems, t.index, t.index+1)
	}
}

// resolver collects the targets of a path.
type resolver struct {
	// edit rejects whole resources.
	edit bool
	// create accepts places whose parent maps do not exist yet.
	create bool
	// skip ignores places that do not exist inside an instance.
	skip bool

	// reached is set when the path matches an instance.
	reached bool

	targets []*target
	errs    []error
}

func (r *resolver) fail(path, format string, args ...any) {
	r.errs = append(r.errs, fmt.Errorf("%s: %w", path, fmt.Errorf(format, args...)))
}

func (s *State) resolve(src string, edit, create, skip bool) ([]*target, error) {
	steps, err := parsePath(src)
	if err != nil {
		return nil, err
	}

	resources, err := s.resources()
	if err != nil {
		return nil, err
	}

	r := &resolver{edit: edit, create: create, skip: skip}
	for _, res := range resources {
		r.resource(res, steps)
	}

	if len(r.errs) > 0 {
		return nil, errors.Join(r.errs...)
	}

	if len(r.targets) == 0 && (!skip || !r.reached) {
		return nil, fmt.Errorf("%s: no match in the state", src)
	}

	return r.targets, nil
}

type instance struct {
	key   *step // nil without count and for_each
	attrs *object

	// sensitive are the attributes that are sensitive, at least in part.
	// With allSensitive, all of them are.
	sensitive    []string
	allSensitive bool
}

// sensitiveAttrs reads the first step of every path in sensitive_attributes,
// such as [[{"type": "get_attr", "value": "password"}]]. An empty path stands
// for the whole resource, and a path that cannot be read is treated like one,
// so that no secret is shown by mistake.
func sensitiveAttrs(inst *object) (names []string, all bool) {
	v, _ := inst.get("sensitive_attributes")
	paths, ok := v.(*array)
	if !ok {
		return nil, false
	}

	for _, e := range paths.elems {
		path, ok := e.(*array)
		if !ok || len(path.elems) == 0 {
			return nil, true
		}

		st, ok := path.elems[0].(*object)
		if !ok {
			return nil, true
		}

		v, _ := st.get("value")
		name, ok := v.(string)
		if !ok {
			return nil, true
		}
		names = append(names, name)
	}

	return names, false
}

type resource struct {
	path string
	// addr is the address split into steps: "module" and "data" are
	// stepKeyword, names are stepBare, and the keys of modules are stepKey
	// or stepIndex.
	addr      []step
	instances []instance
}

func (s *State) resources() ([]*resource, error) {
	v, _ := s.root.get("resources")
	list, ok := v.(*array)
	if !ok {
		return nil, errors.New("the state has no resources")
	}

	resources := make([]*resource, 0, len(list.elems))
	for i, e := range list.elems {
		res, err := newResource(e)
		if err != nil {
			return nil, fmt.Errorf("malformed state: resources[%d]: %w", i, err)
		}
		resources = append(resources, res)
	}

	return resources, nil
}

func newResource(v any) (*resource, error) {
	obj, ok := v.(*object)
	if !ok {
		return nil, errors.New("not an object")
	}

	str := func(key string) string {
		v, _ := obj.get(key)
		s, _ := v.(string)
		return s
	}

	res := &resource{}
	if module := str("module"); module != "" {
		addr, err := parseModule(module)
		if err != nil {
			return nil, err
		}
		res.addr = addr
		res.path = module + "."
	}

	if str("mode") == "data" {
		res.addr = append(res.addr, step{kind: stepKeyword, text: "data"})
		res.path += "data."
	}

	typ, name := str("type"), str("name")
	if typ == "" || name == "" {
		return nil, errors.New("no type or name")
	}
	res.addr = append(res.addr, step{text: typ}, step{text: name})
	res.path += typ + "." + name

	v, _ = obj.get("instances")
	instances, _ := v.(*array)
	if instances == nil {
		return nil, errors.New("no instances")
	}

	for _, e := range instances.elems {
		inst, ok := e.(*object)
		if !ok {
			return nil, errors.New("an instance is not an object")
		}

		// A deposed object is waiting to be destroyed. It is not what the
		// address refers to.
		if _, ok := inst.get("deposed"); ok {
			continue
		}

		v, _ := inst.get("attributes")
		attrs, _ := v.(*object)

		var key *step
		switch k, _ := inst.get("index_key"); k := k.(type) {
		case json.Number:
			key = &step{kind: stepIndex, text: k.String()}
		case string:
			key = &step{kind: stepKey, text: k}
		}

		sensitive, all := sensitiveAttrs(inst)
		res.instances = append(res.instances, instance{key: key, attrs: attrs, sensitive: sensitive, allSensitive: all})
	}

	return res, nil
}

// parseModule parses a module address such as `module.a["key"].module.b`.
func parseModule(src string) ([]step, error) {
	addr, err := parsePath(src)
	if err != nil {
		return nil, err
	}

	for i := 0; i < len(addr); i += 2 {
		if addr[i] != (step{text: "module"}) || i+1 == len(addr) || addr[i+1].kind != stepBare {
			return nil, fmt.Errorf("invalid module address %q", src)
		}
		addr[i].kind = stepKeyword

		if i+2 < len(addr) && addr[i+2].kind != stepBare {
			i++
		}
	}

	return addr, nil
}

// matchAddr matches the leading steps with the address of a resource. It
// returns the steps that are left and what the wildcards matched.
//
// omitted is set when the steps match except that they lack a module key.
func matchAddr(addr, steps []step) (rest []step, wild []string, omitted, ok bool) {
	for _, a := range addr {
		isKey := a.kind == stepKey || a.kind == stepIndex

		if len(steps) == 0 {
			return nil, nil, false, false
		}

		st := steps[0]

		switch {
		case isKey && st.matchKey(a):
		case isKey:
			omitted = true
			continue
		case a.kind == stepKeyword && st.kind != stepBare, !st.matchName(a.text):
			return nil, nil, false, false
		}

		if st.kind == stepWild {
			wild = append(wild, a.text)
		}
		steps = steps[1:]
	}

	return steps, wild, omitted, true
}

func (r *resolver) resource(res *resource, steps []step) {
	rest, wild, omitted, ok := matchAddr(res.addr, steps)
	if !ok || len(res.instances) == 0 {
		return
	}

	if omitted {
		r.fail(res.path, "the path must include the module instance key")
		return
	}

	if res.instances[0].key == nil {
		r.instance(res.instances[0], res.path, rest, wild)
		return
	}

	if len(rest) == 0 {
		if r.edit {
			r.fail(res.path, "the path must point to an attribute")
			return
		}

		all := &object{}
		for _, inst := range res.instances {
			if inst.attrs == nil {
				r.fail(res.path+inst.key.String(), "no attributes")
				return
			}
			all.members = append(all.members, member{inst.key.text, inst.attrs})
		}
		r.targets = append(r.targets, &target{path: res.path, wild: wild, whole: all})
		return
	}

	st, found := rest[0], false
	for _, inst := range res.instances {
		if inst.key == nil || !st.matchKey(*inst.key) {
			continue
		}

		found = true
		w := wild
		if st.kind == stepWild {
			w = with(wild, inst.key.text)
		}
		r.instance(inst, res.path+inst.key.String(), rest[1:], w)
	}

	if !found {
		r.fail(res.path, "no instance with the key %q (the resource uses count or for_each, so the path must include a key)", st.text)
	}
}

func (r *resolver) instance(inst instance, path string, steps []step, wild []string) {
	if inst.attrs == nil {
		r.fail(path, "no attributes")
		return
	}

	if len(steps) == 0 {
		if r.edit {
			r.fail(path, "the path must point to an attribute")
			return
		}
		r.targets = append(r.targets, &target{path: path, wild: wild, whole: inst.attrs})
		return
	}

	r.reached = true
	first := len(r.targets)
	r.value(inst.attrs, path, steps, wild, true)

	for _, t := range r.targets[first:] {
		attr := steps[0].text
		if steps[0].kind == stepWild {
			attr = t.wild[len(wild)]
		}
		t.sensitive = inst.allSensitive || slices.Contains(inst.sensitive, attr)
	}
}

// value selects steps, of which there is at least one, inside v.
func (r *resolver) value(v any, path string, steps []step, wild []string, topLevel bool) {
	st := steps[0]

	switch v := v.(type) {
	case *object:
		if st.kind == stepWild {
			for _, m := range v.members {
				t := &target{path: joinKey(path, m.key), wild: with(wild, m.key), parent: v, key: m.key, topLevel: topLevel}
				r.place(t, steps[1:])
			}
			return
		}

		if st.kind == stepIndex {
			r.fail(path, "not a list, but the path has %s", st)
			return
		}

		r.place(&target{path: joinKey(path, st.text), wild: wild, parent: v, key: st.text, topLevel: topLevel}, steps[1:])
	case *array:
		if st.kind == stepWild {
			for i := range v.elems {
				n := strconv.Itoa(i)
				r.place(&target{path: path + "[" + n + "]", wild: with(wild, n), list: v, index: i}, steps[1:])
			}
			return
		}

		if st.kind == stepKey || !indexPattern.MatchString(st.text) {
			r.fail(path, "a list needs an index, but the path has %q", st.text)
			return
		}

		i, err := strconv.Atoi(st.text)
		if err != nil || i >= len(v.elems) {
			if r.skip {
				return
			}
			r.fail(path, "no element %s (the list has %d)", st.text, len(v.elems))
			return
		}

		r.place(&target{path: path + "[" + st.text + "]", wild: wild, list: v, index: i}, steps[1:])
	default:
		r.fail(path, "not a map or a list")
	}
}

// place selects the steps that are left below t.
func (r *resolver) place(t *target, rest []step) {
	if len(rest) == 0 {
		r.targets = append(r.targets, t)
		return
	}

	v, ok := t.get()
	if v != nil {
		r.value(v, t.path, rest, t.wild, false)
		return
	}

	if r.skip {
		return
	}

	if !r.create {
		// Like an empty list, null has nothing for a wildcard to match.
		if ok && rest[0].kind == stepWild {
			return
		}
		r.fail(t.path, "no value")
		return
	}

	parent := t.path
	for _, st := range rest {
		if st.kind == stepWild {
			return
		}

		// The state does not tell whether a list or a map belongs here.
		if st.kind == stepIndex || (st.kind == stepBare && indexPattern.MatchString(st.text)) {
			r.fail(parent, "no value, so there is no element %s (write [%q] for a map key)", st.text, st.text)
			return
		}

		t.missing = append(t.missing, st.text)
		t.path = joinKey(t.path, st.text)
	}
	t.topLevel = false
	r.targets = append(r.targets, t)
}

// with returns a copy of wild with s added, as wild is shared by siblings.
func with(wild []string, s string) []string {
	return append(slices.Clone(wild), s)
}
