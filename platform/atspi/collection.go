package atspi

import (
	"strings"

	"browser/a11y"
	"browser/platform/internal/dbus"
)

// org.a11y.atspi.Collection: Orca's structural navigation (next heading,
// link, landmark...) queries it on the document.

const ifCollection = "org.a11y.atspi.Collection"

// match types
const (
	matchInvalid = iota
	matchAll
	matchAny
	matchNone
	matchEmpty
)

// sort orders (canonical and its reverse are supported; the others
// fall back to them)
const (
	sortCanonical        = 1
	sortReverseCanonical = 4
	sortReverseFlow      = 5
	sortReverseTab       = 6
)

// tree types for GetMatchesFrom/To
const (
	treeRestrictChildren = 0
	treeRestrictSibling  = 1
	treeInorder          = 2
)

const (
	maxCollectionVisit = 200000 // objects visited per query
	maxCollectionReply = 10000  // objects returned per query
)

type matchRule struct {
	states     [2]uint32
	stateMatch int
	attrs      map[string][]string
	attrMatch  int
	roles      [8]uint32 // up to 256 roles
	roleMatch  int
	ifaces     []string
	ifaceMatch int
	invert     bool
}

// parseRule decodes "(aiia{ss}iaiiasib)"; ok false on malformed input.
func parseRule(v any) (*matchRule, bool) {
	s, ok := v.(dbus.Struct)
	if !ok || len(s) != 9 {
		return nil, false
	}
	r := &matchRule{attrs: map[string][]string{}}
	words := func(x any, out []uint32) bool {
		arr, ok := x.([]any)
		if !ok {
			return false
		}
		for i, w := range arr {
			if i >= len(out) {
				break
			}
			iv, ok := w.(int32)
			if !ok {
				return false
			}
			out[i] = uint32(iv)
		}
		return true
	}
	intOf := func(x any) (int, bool) {
		iv, ok := x.(int32)
		return int(iv), ok
	}
	if !words(s[0], r.states[:]) {
		return nil, false
	}
	if r.stateMatch, ok = intOf(s[1]); !ok {
		return nil, false
	}
	if d, ok := s[2].([]dbus.DictEntry); ok {
		for i, e := range d {
			if i >= 64 {
				break
			}
			k, ok1 := e.Key.(string)
			val, ok2 := e.Value.(string)
			if !ok1 || !ok2 || len(k) > 256 || len(val) > 1024 {
				continue
			}
			// values may list alternatives separated by ':'
			r.attrs[k] = strings.Split(val, ":")
		}
	}
	if r.attrMatch, ok = intOf(s[3]); !ok {
		return nil, false
	}
	if !words(s[4], r.roles[:]) {
		return nil, false
	}
	if r.roleMatch, ok = intOf(s[5]); !ok {
		return nil, false
	}
	if arr, ok := s[6].([]any); ok {
		for i, x := range arr {
			if i >= 32 {
				break
			}
			if str, ok := x.(string); ok && len(str) < 256 {
				r.ifaces = append(r.ifaces, str)
			}
		}
	}
	if r.ifaceMatch, ok = intOf(s[7]); !ok {
		return nil, false
	}
	r.invert, _ = s[8].(bool)
	return r, true
}

func bitsEmpty(w []uint32) bool {
	for _, x := range w {
		if x != 0 {
			return false
		}
	}
	return true
}

// matchBits applies a match type to a rule bit set and an object bit set.
func matchBits(mt int, rule, have []uint32) bool {
	switch mt {
	case matchAll:
		for i := range rule {
			if rule[i]&have[i] != rule[i] {
				return false
			}
		}
		return true
	case matchAny:
		if bitsEmpty(rule) {
			return true
		}
		for i := range rule {
			if rule[i]&have[i] != 0 {
				return true
			}
		}
		return false
	case matchNone:
		for i := range rule {
			if rule[i]&have[i] != 0 {
				return false
			}
		}
		return true
	case matchEmpty:
		return bitsEmpty(have)
	}
	return true
}

func (r *matchRule) matches(x *ctxObj) bool {
	ok := r.match(x)
	if r.invert {
		return !ok
	}
	return ok
}

func (r *matchRule) match(x *ctxObj) bool {
	// roles
	if r.roleMatch != matchInvalid && !(r.roleMatch == matchAny && bitsEmpty(r.roles[:])) {
		var have [8]uint32
		role := atspiRole(x.n)
		if role < 256 {
			have[role/32] |= 1 << (role % 32)
		}
		if r.roleMatch == matchAll {
			// "all" of the given roles: only meaningful for one role
			if r.roles != have {
				return false
			}
		} else if !matchBits(r.roleMatch, r.roles[:], have[:]) {
			return false
		}
	}
	// states
	if r.stateMatch != matchInvalid && !bitsEmpty(r.states[:]) {
		st := x.states()
		if !matchBits(r.stateMatch, r.states[:], st) {
			return false
		}
	}
	// interfaces
	if r.ifaceMatch != matchInvalid && len(r.ifaces) > 0 {
		have := map[string]bool{}
		for _, i := range x.interfaces() {
			have[i] = true
			have[strings.TrimPrefix(i, "org.a11y.atspi.")] = true
		}
		n := 0
		for _, i := range r.ifaces {
			if have[i] {
				n++
			}
		}
		switch r.ifaceMatch {
		case matchAll:
			if n != len(r.ifaces) {
				return false
			}
		case matchAny:
			if n == 0 {
				return false
			}
		case matchNone:
			if n != 0 {
				return false
			}
		}
	}
	// attributes
	if r.attrMatch != matchInvalid && len(r.attrs) > 0 {
		attrs := x.attributes()
		n := 0
		for k, alts := range r.attrs {
			v, ok := attrs[k]
			if !ok {
				continue
			}
			for _, a := range alts {
				if a == v {
					n++
					break
				}
			}
		}
		switch r.attrMatch {
		case matchAll:
			if n != len(r.attrs) {
				return false
			}
		case matchAny:
			if n == 0 {
				return false
			}
		case matchNone:
			if n != 0 {
				return false
			}
		case matchEmpty:
			if len(attrs) != 0 {
				return false
			}
		}
	}
	return true
}

// collector walks objects in canonical (pre-order) order.
type collector struct {
	b       *Bridge
	rule    *matchRule
	visited int
	limit   int
	out     []obj
	// from/to filtering on the in-order walk
	after   obj  // collect only after this object (GetMatchesFrom)
	before  obj  // stop at this object (GetMatchesTo)
	started bool // after seen (or no after)
	stopped bool
	locked  map[a11y.TreeID]bool // mirrors read-locked by the walk
}

// walk visits the descendants of o (not o itself) in tree order; x is
// o's context (its mirror locked).
func (c *collector) walk(x *ctxObj, depth int) {
	if depth > 512 || c.stopped {
		return
	}
	for _, k := range exposedChildren(x.b, x.v, x.o.tree, x.n) {
		if c.stopped {
			return
		}
		c.visit(x, k, depth+1)
	}
}

func (c *collector) visit(parent *ctxObj, k obj, depth int) {
	c.visited++
	if c.visited > maxCollectionVisit {
		c.stopped = true
		return
	}
	if c.before != (obj{}) && k == c.before {
		c.stopped = true
		return
	}
	run := func(v a11y.View, n *a11y.Node, m *a11y.Mirror) {
		x := &ctxObj{b: c.b, m: m, v: v, o: k, n: n}
		if c.started && c.rule.matches(x) {
			c.out = append(c.out, k)
			if c.limit > 0 && len(c.out) >= c.limit || len(c.out) >= maxCollectionReply {
				c.stopped = true
				return
			}
		}
		if k == c.after {
			c.started = true
		}
		c.walk(x, depth)
	}
	if k.tree == parent.o.tree {
		if n := parent.v.Node(k.node); n != nil {
			run(parent.v, n, parent.m)
		}
		return
	}
	m := c.b.hub.Tree(k.tree)
	if m == nil || c.locked[k.tree] {
		return // (a graft cycle would lock a mirror twice)
	}
	if c.locked == nil {
		c.locked = map[a11y.TreeID]bool{}
	}
	c.locked[k.tree] = true
	defer delete(c.locked, k.tree)
	m.Read(func(v a11y.View) {
		if n := v.Node(k.node); n != nil {
			run(v, n, m)
		}
	})
}

func refs(b *Bridge, objs []obj) []any {
	out := make([]any, 0, len(objs))
	for _, o := range objs {
		out = append(out, b.ref(o))
	}
	return out
}

func reverse(objs []obj) {
	for i, j := 0, len(objs)-1; i < j; i, j = i+1, j-1 {
		objs[i], objs[j] = objs[j], objs[i]
	}
}

func reversed(sort int) bool {
	return sort == sortReverseCanonical || sort == sortReverseFlow || sort == sortReverseTab
}

// collection serves the Collection interface (inside the read lock).
func (x *ctxObj) collection(m *dbus.Message) (dbus.Signature, []any, error) {
	switch m.Member {
	case "GetMatches":
		// (rule, sortby u, count i, traverse b)
		if len(m.Body) < 3 {
			return "", nil, errInvalidArgs()
		}
		rule, ok := parseRule(m.Body[0])
		if !ok {
			return "", nil, errInvalidArgs()
		}
		sortby, _ := argInt(m, 1)
		count, _ := argInt(m, 2)
		c := &collector{b: x.b, rule: rule, started: true, locked: map[a11y.TreeID]bool{x.o.tree: true}}
		if !reversed(sortby) {
			c.limit = count
		}
		c.walk(x, 0)
		if reversed(sortby) {
			reverse(c.out)
			if count > 0 && len(c.out) > count {
				c.out = c.out[:count]
			}
		}
		return "a(so)", []any{refs(x.b, c.out)}, nil
	case "GetMatchesFrom", "GetMatchesTo":
		// From: (current o, rule, sortby u, tree u, count i, traverse b)
		// To:   (current o, rule, sortby u, tree u, limit_scope b, count i, traverse b)
		if len(m.Body) < 5 {
			return "", nil, errInvalidArgs()
		}
		cp, ok := m.Body[0].(dbus.ObjectPath)
		if !ok {
			return "", nil, errInvalidArgs()
		}
		cur, ok := parsePath(cp)
		if !ok || cur.root {
			return "a(so)", []any{[]any{}}, nil
		}
		rule, ok := parseRule(m.Body[1])
		if !ok {
			return "", nil, errInvalidArgs()
		}
		sortby, _ := argInt(m, 2)
		tree, _ := argInt(m, 3)
		ci := 4
		if m.Member == "GetMatchesTo" {
			ci = 5
		}
		count, _ := argInt(m, ci)
		c := &collector{b: x.b, rule: rule, locked: map[a11y.TreeID]bool{x.o.tree: true}} // (x.o.tree is locked by the caller)
		scope := x
		if tree != treeInorder {
			// restrict to the current object's siblings or children
			p, ok := parentOf(x.b, cur.tree, &a11y.Node{ID: cur.node})
			if cn := x.v.Node(cur.node); cn != nil && cur.tree == x.o.tree {
				p, ok = parentOf(x.b, cur.tree, cn)
			}
			if tree == treeRestrictChildren {
				p, ok = cur, true
			}
			if !ok || p.root || p.tree != x.o.tree {
				return "a(so)", []any{[]any{}}, nil
			}
			pn := x.v.Node(p.node)
			if pn == nil {
				return "a(so)", []any{[]any{}}, nil
			}
			scope = &ctxObj{b: x.b, m: x.m, v: x.v, o: p, n: pn}
		}
		if m.Member == "GetMatchesFrom" {
			c.after = cur
			if tree == treeRestrictChildren {
				c.started = true
				c.after = obj{}
			}
			if !reversed(sortby) {
				c.limit = count
			}
		} else {
			c.started = true
			c.before = cur
		}
		c.walk(scope, 0)
		if m.Member == "GetMatchesTo" || reversed(sortby) {
			// To: nearest first when reversed (callers ask for the previous match)
			if reversed(sortby) {
				reverse(c.out)
			}
		}
		if count > 0 && len(c.out) > count {
			c.out = c.out[:count]
		}
		return "a(so)", []any{refs(x.b, c.out)}, nil
	case "GetActiveDescendant":
		return "(so)", []any{x.b.nullRef()}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}
