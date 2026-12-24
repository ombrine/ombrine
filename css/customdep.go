package css

import (
	"iter"
	"maps"
	"math/bits"
	"slices"
	"strings"
)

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
	if containsFunc(pending, "if", 0) {
		// if(style(--x: ...)) reads custom properties outside var():
		// any of them (ReadsCustom always answers yes)
		return NameBloom{^uint64(0), ^uint64(0), ^uint64(0), ^uint64(0)}
	}
	for _, n := range varRefs(pending, nil, 0) {
		b.Add(n)
	}
	if custom != "" && global != gNone {
		b.Add(custom)
	}
	return b
}

// containsFunc reports whether v has a function token named name (ASCII
// case-insensitive) at any nesting depth.
func containsFunc(v []ComponentValue, name string, depth int) bool {
	if depth > maxCVDepth {
		return true // (conservative)
	}
	for i := range v {
		c := &v[i]
		if c.Type == FunctionToken && strings.EqualFold(c.Value, name) {
			return true
		}
		if len(c.Children) > 0 && containsFunc(c.Children, name, depth+1) {
			return true
		}
	}
	return false
}

// customDecls is the set of custom properties an element's matched
// declarations set (immutable; shared by the styles computed from the
// same rule entries through the custom-set cache).
//
// The cascade shares the parent's *CustomProps when the element's custom
// declarations leave every value as inherited (".k { --v: 3px }" under a
// parent with --v: 3px), so cs.Custom == parent.Custom does not mean the
// element declares nothing: when the parent's --v changes, such an
// element keeps its own value and must not take the parent's new set in
// place (RebaseCustom). The names are kept exactly, and a candidate is
// confirmed by comparing its old and new values: pages declare ~180
// custom properties on every element (customcache.go), and a bloom test
// alone would send every inherited-only restyle of a name sharing a bit
// with one of them down the full path.
type customDecls struct {
	bloom NameBloom
	bits  []uint8  // bloom bit of each name (nameBit as w<<6 | bit), ascending
	names []string // in the order of bits
}

// newCustomDecls returns the names of the custom properties in win (the
// custom cascade's winners), nil for none.
func newCustomDecls(win map[string]candidate) *customDecls {
	if len(win) == 0 {
		return nil
	}
	return customDeclsOf(maps.Keys(win), len(win))
}

// customDeclsOf builds the set of the n distinct names of seq (any order;
// seq is iterated twice), sorted by bloom bit with a counting sort (the
// root of a page can declare thousands).
func customDeclsOf(seq iter.Seq[string], n int) *customDecls {
	d := &customDecls{bits: make([]uint8, n), names: make([]string, n)}
	var start [257]int32
	for name := range seq {
		b := declBit(name)
		d.bloom[b>>6] |= 1 << (b & 63)
		start[int(b)+1]++
	}
	for b := 1; b < len(start); b++ {
		start[b] += start[b-1]
	}
	for name := range seq {
		b := declBit(name)
		k := start[b]
		start[b]++
		d.bits[k], d.names[k] = b, name
	}
	return d
}

// declBit is nameBit as one number (w<<6 | bit).
func declBit(name string) uint8 {
	w, m := nameBit(name)
	return uint8(w<<6 | bits.TrailingZeros64(m))
}

// changed reports whether d holds a property whose value differs between
// old and new (names: the bloom of those that may differ).
func (d *customDecls) changed(names *NameBloom, old, new *CustomProps) bool {
	if d == nil || !d.bloom.Intersects(names) {
		return false
	}
	for w := range names {
		for set := names[w] & d.bloom[w]; set != 0; set &= set - 1 {
			bit := uint8(w<<6 | bits.TrailingZeros64(set))
			k, _ := slices.BinarySearch(d.bits, bit)
			for ; k < len(d.bits) && d.bits[k] == bit; k++ {
				n := d.names[k]
				a, okA := old.Get(n)
				b, okB := new.Get(n)
				if okA != okB || okA && !sameCV(a, b) && !tokensEqual(a, b, 0) {
					return true
				}
			}
		}
	}
	return false
}

// mergeCustomDecls returns the union of a and b.
func mergeCustomDecls(a, b *customDecls) *customDecls {
	switch {
	case a == nil || a == b:
		return b
	case b == nil:
		return a
	}
	seen := make(map[string]bool, len(a.names)+len(b.names))
	names := make([]string, 0, len(a.names)+len(b.names))
	for _, l := range [2][]string{a.names, b.names} {
		for _, n := range l {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	return customDeclsOf(slices.Values(names), len(names))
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

// KeepDeps is for a style resolver that keeps cs as an element's style
// in place of fresh, a recomputation of the same element that DiffStyles
// found equal: the dependencies cs records for invalidation (the custom
// properties its declarations read or set, attr() use) are not computed
// values and DiffStyles ignores them, but fresh can have more (a newly
// matching ".k .e { margin-bottom: var(--v) }" whose var() is still
// unset computes the same margin), and later restyles decide from them
// what to recompute. They are merged into cs, which only makes those
// decisions more conservative.
func (cs *ComputedStyle) KeepDeps(fresh *ComputedStyle) {
	if cs == nil || fresh == nil || cs == fresh {
		return
	}
	cs.varRefs.or(&fresh.varRefs)
	cs.attrDep = cs.attrDep || fresh.attrDep
	cs.fontDep = cs.fontDep || fresh.fontDep
	cs.customDecl = mergeCustomDecls(cs.customDecl, fresh.customDecl)
	cs.adoptKey(fresh) // matchcache.go
}

// RebaseCustom gives cs, whose custom-property set is its parent's
// (cs.Custom == old), the parent's new set, in place; names is the bloom
// of the properties whose values differ between old and new
// (CustomOnlyChange). It is only for the style resolver's inherited-only
// restyle: the caller has checked (ReadsCustom) that no other computed
// value of cs reads a changed property. Styles are otherwise immutable.
// Layout and painting read no custom property values (computed values
// have var() substituted); the styles layout derives (anonymous boxes,
// table wrappers) keep the set they copied, unread, and getComputedStyle
// of an anchor-positioned box takes everything but its placement from
// the resolver's current style (layout Tree.AnchoredStyle). Returns false (and changes
// nothing) when cs.Custom is not old, when cs declares a changed property
// itself (its own value wins over the parent's new one: see customDecls),
// or when cs has animations or transitions (their keyframes and
// before-change styles can read custom properties).
func (cs *ComputedStyle) RebaseCustom(old, new *CustomProps, names *NameBloom, memo *RebaseMemo) bool {
	if cs == nil || cs.Custom != old || cs.animates() {
		return false
	}
	if d := cs.customDecl; d != nil && d.bloom.Intersects(names) {
		if memo == nil {
			memo = &RebaseMemo{}
		}
		if memo.decl != d || memo.old != old || memo.new != new {
			*memo = RebaseMemo{decl: d, old: old, new: new, changed: d.changed(names, old, new)}
		}
		if memo.changed {
			return false
		}
	}
	cs.Custom = new
	return true
}

// RebaseMemo remembers RebaseCustom's last declared-property check: the
// styles of one inherited-only restyle mostly share their declared-name
// sets (customcache.go) and their old and new sets. nil is allowed.
type RebaseMemo struct {
	decl     *customDecls
	old, new *CustomProps
	changed  bool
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
