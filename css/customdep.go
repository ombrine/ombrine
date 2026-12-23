package css

// Custom-property dependencies for inherited-only restyles.
//
// When an element's style changes only in its custom properties (a
// script sets `--total-size` on a virtualized list's wrapper on every
// scroll step, or `--scroll-y` on the root), its descendants inherit the
// new set, but only those whose declarations read a changed property
// (var(), or an inherit-like keyword on a custom property) can compute
// anything else differently. Each computed style records a bloom filter
// of the custom property names its matched declarations reference
// (varRefs), so the style resolver can recompute just those and give the
// others the new inherited set (RebaseCustom).

// NameBloom is a 256-bit bloom filter of custom property names.
type NameBloom [4]uint64

func nameBit(name string) (int, uint64) {
	// FNV-1a
	h := uint32(2166136261)
	for i := 0; i < len(name); i++ {
		h ^= uint32(name[i])
		h *= 16777619
	}
	h ^= h >> 15
	return int(h>>6) & 3, 1 << (h & 63)
}

// Add adds name.
func (b *NameBloom) Add(name string) {
	i, m := nameBit(name)
	b[i] |= m
}

func (b *NameBloom) or(o *NameBloom) {
	b[0] |= o[0]
	b[1] |= o[1]
	b[2] |= o[2]
	b[3] |= o[3]
}

// Intersects reports whether b and o may share a name.
func (b *NameBloom) Intersects(o *NameBloom) bool {
	return b[0]&o[0] != 0 || b[1]&o[1] != 0 || b[2]&o[2] != 0 || b[3]&o[3] != 0
}

// IsZero reports whether b is empty.
func (b *NameBloom) IsZero() bool { return b[0]|b[1]|b[2]|b[3] == 0 }

// declRefs returns the bloom of the custom properties a compiled
// declaration reads: the var() references of its pending value and, for
// a custom property set to a CSS-wide keyword (inherit, unset, revert,
// ...), the property itself (it can take the inherited value).
func declRefs(custom string, pending []ComponentValue, global globalKW) (b NameBloom) {
	for _, n := range varRefs(pending, nil, 0) {
		b.Add(n)
	}
	if custom != "" && global != gNone {
		b.Add(custom)
	}
	return b
}

// maxCustomDiff bounds the custom properties CustomOnlyChange compares.
const maxCustomDiff = 1 << 14

// CustomOnlyChange reports whether a and b differ only in their custom
// properties (every other computed value, and the 'inherit' use on reset
// properties, is equal) and returns the bloom of the names whose values
// differ. ok is false when anything else differs, or when the sets are
// too large to compare.
func CustomOnlyChange(a, b *ComputedStyle) (names NameBloom, ok bool) {
	if a == nil || b == nil || a == b || a.Custom == b.Custom {
		return names, false
	}
	if (a.RareResetStyle == nil) != (b.RareResetStyle == nil) || a.inheritsReset != b.inheritsReset ||
		a.attrDep != b.attrDep || !styleDiffUseGen() || diffStylesGen(a, b) != 0 {
		return names, false
	}
	return customDiff(a.Custom, b.Custom)
}

// customDiff returns the bloom of the names whose values differ between
// x and y.
func customDiff(x, y *CustomProps) (names NameBloom, ok bool) {
	if x != nil && y != nil && x.base == y.base {
		// the same flat layer below: only the own entries can differ
		if len(x.own)+len(y.own) > maxCustomDiff {
			return names, false
		}
		for k, e := range x.own {
			if f, found := y.own[k]; !found || f.del != e.del || !e.del && !sameCV(e.v, f.v) && !tokensEqual(e.v, f.v, 0) {
				names.Add(k)
			}
		}
		for k := range y.own {
			if _, found := x.own[k]; !found {
				names.Add(k)
			}
		}
		return names, true
	}
	if x.Len()+y.Len() > maxCustomDiff {
		return names, false
	}
	x.Range(func(k string, v []ComponentValue) bool {
		if w, found := y.Get(k); !found || !sameCV(v, w) && !tokensEqual(v, w, 0) {
			names.Add(k)
		}
		return true
	})
	y.Range(func(k string, _ []ComponentValue) bool {
		if _, found := x.Get(k); !found {
			names.Add(k)
		}
		return true
	})
	return names, true
}

// ReadsCustom reports whether the declarations cs was computed from may
// read a custom property of names (see CustomOnlyChange).
func (cs *ComputedStyle) ReadsCustom(names *NameBloom) bool {
	return cs.varRefs.Intersects(names)
}

// RebaseCustom gives cs, which inherits its whole custom-property set
// from its parent (cs.Custom == old: it declares none of its own), the
// parent's new set, in place. It is only for the style resolver's
// inherited-only restyle: the caller has checked (ReadsCustom) that no
// other computed value of cs depends on the change. Styles are otherwise
// immutable; layout and painting never read Custom. Returns false (and
// changes nothing) when cs.Custom is not old, or when cs has animations
// or transitions (their keyframes and before-change styles can read
// custom properties).
func (cs *ComputedStyle) RebaseCustom(old, new *CustomProps) bool {
	if cs == nil || cs.Custom != old || cs.animates() {
		return false
	}
	cs.Custom = new
	return true
}

// animates reports whether cs declares an animation or a transition with
// a non-zero duration or delay.
func (cs *ComputedStyle) animates() bool {
	for _, n := range cs.AnimationName {
		if n != "none" {
			return true
		}
	}
	for _, d := range cs.TransitionDuration {
		if d != 0 {
			return true
		}
	}
	for _, d := range cs.TransitionDelay {
		if d != 0 {
			return true
		}
	}
	return false
}

// CustomRebaseSafe reports whether inherited-only custom-property
// restyles (RebaseCustom) are valid for a change of the custom properties
// names with this engine's sheets: a changed registered custom property
// (@property: typed values, inherits: false) and container style()
// queries make other computed values depend on custom properties in ways
// varRefs does not record.
func (e *Engine) CustomRebaseSafe(names *NameBloom) bool {
	if e.styleQueries {
		return false
	}
	for name := range e.registered {
		if names.Has(name) {
			return false
		}
	}
	return true
}

// Has reports whether name may be in b.
func (b *NameBloom) Has(name string) bool {
	i, m := nameBit(name)
	return b[i]&m != 0
}
