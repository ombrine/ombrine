package css

import "sort"

// CustomProps is an immutable, persistent set of computed custom property
// values (--x). Children share their parent's set until they change it;
// a change creates a small overlay over a shared flat base (two levels, as
// Blink's StyleInheritedVariables), so an element that sets a handful of
// variables under a :root with thousands of them costs O(changes), not a
// copy of every variable. The nil *CustomProps is the empty set.
type CustomProps struct {
	base *CustomProps         // flat layer (base.base == nil), or nil
	own  map[string]customVal // entries over base; del marks a removal
	n    int                  // live entries
}

type customVal struct {
	v   []ComponentValue
	del bool
}

// Get returns the value of custom property name.
func (c *CustomProps) Get(name string) ([]ComponentValue, bool) {
	if c == nil {
		return nil, false
	}
	if e, ok := c.own[name]; ok {
		if e.del {
			return nil, false
		}
		return e.v, true
	}
	if c.base != nil {
		return c.base.Get(name)
	}
	return nil, false
}

// Len is the number of custom properties.
func (c *CustomProps) Len() int {
	if c == nil {
		return 0
	}
	return c.n
}

// Range calls fn for every property (unspecified order) until fn returns
// false.
func (c *CustomProps) Range(fn func(name string, v []ComponentValue) bool) {
	if c == nil {
		return
	}
	for k, e := range c.own {
		if !e.del && !fn(k, e.v) {
			return
		}
	}
	if c.base != nil {
		for k, e := range c.base.own {
			if _, shadowed := c.own[k]; shadowed || e.del {
				continue
			}
			if !fn(k, e.v) {
				return
			}
		}
	}
}

// Names returns the property names in code-point order.
func (c *CustomProps) Names() []string {
	out := make([]string, 0, c.Len())
	c.Range(func(k string, _ []ComponentValue) bool {
		out = append(out, k)
		return true
	})
	sort.Strings(out)
	return out
}

// Map returns a fresh map with every property (for tests and debugging).
func (c *CustomProps) Map() map[string][]ComponentValue {
	m := make(map[string][]ComponentValue, c.Len())
	c.Range(func(k string, v []ComponentValue) bool {
		m[k] = v
		return true
	})
	return m
}

// NewCustomProps builds a set from a map (nil/empty map: nil set).
func NewCustomProps(m map[string][]ComponentValue) *CustomProps {
	if len(m) == 0 {
		return nil
	}
	own := make(map[string]customVal, len(m))
	for k, v := range m {
		own[k] = customVal{v: v}
	}
	return &CustomProps{own: own, n: len(own)}
}

// sameCV reports whether a and b are the same slice (identity, not
// contents): values are immutable once stored, so identity is a cheap and
// safe "unchanged" test.
func sameCV(a, b []ComponentValue) bool {
	if len(a) != len(b) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0]
}

// customEdit records changes against an immutable source set.
type customEdit struct {
	src   *CustomProps
	delta map[string]customVal
}

func (b *customEdit) get(name string) ([]ComponentValue, bool) {
	if e, ok := b.delta[name]; ok {
		if e.del {
			return nil, false
		}
		return e.v, true
	}
	return b.src.Get(name)
}

func (b *customEdit) set(name string, v []ComponentValue) {
	if _, inDelta := b.delta[name]; !inDelta {
		if old, ok := b.src.Get(name); ok && sameCV(old, v) {
			return
		}
	}
	if b.delta == nil {
		b.delta = make(map[string]customVal, 4)
	}
	b.delta[name] = customVal{v: v}
}

func (b *customEdit) del(name string) {
	if _, inDelta := b.delta[name]; !inDelta {
		if _, ok := b.src.Get(name); !ok {
			return
		}
	}
	if b.delta == nil {
		b.delta = make(map[string]customVal, 4)
	}
	b.delta[name] = customVal{del: true}
}

// result returns the edited set; the source itself when nothing changed.
func (b *customEdit) result() *CustomProps {
	if len(b.delta) == 0 {
		return b.src
	}
	src := b.src
	n := src.Len()
	for k, e := range b.delta {
		_, had := src.Get(k)
		switch {
		case e.del && had:
			n--
		case !e.del && !had:
			n++
		}
	}
	if n == 0 {
		return nil
	}
	var base *CustomProps
	var carry map[string]customVal
	if src != nil {
		if src.base == nil {
			base = src
		} else {
			base, carry = src.base, src.own
		}
	}
	ownLen := len(carry) + len(b.delta)
	if base == nil || (ownLen > 16 && ownLen*4 > base.n) {
		// flatten: no base, or the overlay grew too large relative to it
		own := make(map[string]customVal, n)
		src.Range(func(k string, v []ComponentValue) bool {
			own[k] = customVal{v: v}
			return true
		})
		for k, e := range b.delta {
			if e.del {
				delete(own, k)
			} else {
				own[k] = e
			}
		}
		return &CustomProps{own: own, n: len(own)}
	}
	own := make(map[string]customVal, ownLen)
	for k, e := range carry {
		own[k] = e
	}
	for k, e := range b.delta {
		if e.del {
			if _, inBase := base.Get(k); !inBase {
				delete(own, k)
				continue
			}
		}
		own[k] = e
	}
	return &CustomProps{base: base, own: own, n: n}
}
