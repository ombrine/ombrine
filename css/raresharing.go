package css

import "reflect"

// Sharing of equal rare reset groups between elements (copy on write, as
// Blink shares its rare style data groups).
//
// A style that sets a property of the rare group (box-shadow, transform,
// grid placement, ...) gets its own copy of the group (about 3 KB) while
// it is built. Many such copies hold initial values only: shorthands
// reset rare longhands (`border` resets border-image-*, `transition` and
// `animation` theirs), so every table cell styled with `border` had one.
// Others repeat: a list of cards or a grid of cells styled by the same
// rules holds one equal copy per element. After the cascade, compute
// replaces the group with the initial style's when it is equal to it, or
// else with the last group built from the same matched rule entries,
// inline style and presentational hints when that is equal (rareEqual).
// The reset sub-groups that are not initial are shared the same way
// (shareReset).
// A shared group is marked rareShared in every style holding it, so a
// later write through the property setters (animations: CloneSharedRare)
// copies it first; Clone gives the copy its own group, so code outside
// the package that writes rare fields of a clone is unaffected.

// maxRareShare bounds the groups an engine remembers for sharing (rare
// groups, and entries of reset sub-groups: resetshare.go).
const maxRareShare = 1024

// shareGroups replaces cs's own rare group and reset sub-groups with
// equal shared ones, or remembers them for later styles with the same
// matched entries and declarations.
func (e *Engine) shareGroups(cs *ComputedStyle, ents []matched, inline, hints []Declaration) {
	r := cs.RareResetStyle
	rare := r != nil && r != initialRare && !cs.rareShared
	if rare && initialRare != nil && rareEqual(r, initialRare) {
		cs.RareResetStyle = initialRare
		rare = false
	}
	reset := cs.resShared != resAll && styleDiffUseGen()
	if !rare && !reset {
		return
	}
	h, ok := e.shareKey(ents, inline, hints)
	if !ok {
		return
	}
	if reset {
		e.shareReset(cs, h) // resetshare.go
	}
	if !rare {
		return
	}
	if old := e.rareShare[h]; old != nil && old != r && rareEqual(old, r) {
		cs.RareResetStyle = old
		cs.rareShared = true
		return
	}
	if e.rareShare == nil || len(e.rareShare) >= maxRareShare {
		e.rareShare = make(map[uint64]*RareResetStyle)
	}
	e.rareShare[h] = r
	cs.rareShared = true // (the group is no longer cs's alone)
}

// shareKey hashes the cascade inputs of a style: its matched rule
// entries, inline style and presentational hints; ok is false when an
// entry has no key.
func (e *Engine) shareKey(ents []matched, inline, hints []Declaration) (uint64, bool) {
	h := uint64(14695981039346656037)
	mix := func(v uint64) {
		h ^= v
		h *= 1099511628211
	}
	for _, m := range ents {
		v, ok := e.entKey(m)
		if !ok {
			return 0, false
		}
		mix(v)
	}
	for _, d := range [][]Declaration{inline, hints} {
		mix(uint64(len(d)))
		if len(d) > 0 {
			mix(uint64(reflect.ValueOf(&d[0]).Pointer()))
		}
	}
	return h, true
}

// rareEqual reports whether two rare groups hold equal values, field by
// field as DiffStyles compares them (DiffStyles 0: interchangeable), with
// the generated comparison; false when that is stale (no sharing then).
func rareEqual(a, b *RareResetStyle) bool {
	return styleDiffUseGen() && rareEqualGen(a, b)
}
