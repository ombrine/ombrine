package svg

import (
	"runtime"
	"slices"
	"sync"
	"weak"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// Computed SVG styles across renders.
//
// Inline <svg> is rendered again on every paint of its band (scrolling,
// hover, animation ticks), and every render used to compute the style of
// every element afresh: presentation attributes checked against the author
// rules, then a cascade (styler.compute). The base style (cascade with
// presentation attributes and style="", before CSS animations and SMIL)
// is now kept per (element, parent style) for the resolvers of the
// documents being painted.
//
// An entry is reused while
//   - the resolver reports no style change at all (Resolver.Settle
//     generations and the author sheet generation are those of the
//     entry), or else the resolver's own style for the element is still
//     the object it was when the entry was made (any restyle of the
//     element, from a mutation, a sheet, a container size or :hover,
//     replaces it);
//   - the element's attributes are unchanged (presentation attributes the
//     resolver's hints do not cover, such as mask);
//   - the parent style is the same object (it is part of the key: a change
//     inherited from the host page, currentColor or a custom property,
//     gives the <svg> root, and so its descendants, new parent styles).
//
// Only elements of the resolver's document are cached (elements of
// external <use> documents are computed afresh each render).
//
// CSS animations (Resolver.Override) and SMIL values are applied on top of
// the base style by every render, as before. Nodes are held weakly; the
// cache keeps the entries of the four most recently used resolvers and at
// most maxSharedStyles entries each.

const maxSharedStyles = 1 << 15

type sharedKey struct {
	n      weak.Pointer[dom.Node]
	parent *css.ComputedStyle
}

type sharedStyle struct {
	lg, pg, sg uint64             // resolver generations when last validated
	rs         *css.ComputedStyle // the resolver's style of the element (nil: not taken)
	attrs      []dom.Attr         // the element's attributes
	base       *css.ComputedStyle // cascade with presentation attributes
	decls      []css.Declaration  // presentation and style="" declarations (SMIL recomputes with them)
}

type sharedStyles struct {
	mu sync.Mutex
	m  map[sharedKey]*sharedStyle
	// reuses with unchanged generations, reuses checked against the
	// resolver's style, computations (tests)
	hits, rsHits, misses int
}

var sharedStyleCache struct {
	mu   sync.Mutex
	ents [4]sharedStylesEnt // most recently used first
}

type sharedStylesEnt struct {
	r  weak.Pointer[style.Resolver]
	ss *sharedStyles
}

// sharedStylesFor returns the cross-render style cache of resolver r.
func sharedStylesFor(r *style.Resolver) *sharedStyles {
	key := weak.Make(r)
	c := &sharedStyleCache
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.ents {
		if e := c.ents[i]; e.ss != nil && e.r == key {
			copy(c.ents[1:i+1], c.ents[:i])
			c.ents[0] = e
			return e.ss
		}
	}
	// drop the entries of collected resolvers, then the least recently
	// used one
	n := 0
	for _, e := range c.ents {
		if e.ss != nil && e.r.Value() != nil {
			c.ents[n] = e
			n++
		}
	}
	for i := n; i < len(c.ents); i++ {
		c.ents[i] = sharedStylesEnt{}
	}
	copy(c.ents[1:], c.ents[:len(c.ents)-1])
	ss := &sharedStyles{m: map[sharedKey]*sharedStyle{}}
	c.ents[0] = sharedStylesEnt{r: key, ss: ss}
	// The entry goes with its resolver. Dead entries were only dropped
	// when another resolver came, so the styles of the last documents
	// that painted SVG (computed styles with their ancestors: 80 MB
	// after a browsing session) stayed once every tab was closed.
	runtime.AddCleanup(r, dropSharedStyles, key)
	return ss
}

// dropSharedStyles removes the entry of a collected resolver.
func dropSharedStyles(key weak.Pointer[style.Resolver]) {
	c := &sharedStyleCache
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, e := range c.ents {
		if e.ss != nil && e.r != key {
			c.ents[n] = e
			n++
		}
	}
	for i := n; i < len(c.ents); i++ {
		c.ents[i] = sharedStylesEnt{}
	}
}

// sharedBase returns the cached base style of n under parent, or nil.
func (st *styler) sharedBase(n *dom.Node, parent *css.ComputedStyle) *sharedStyle {
	ss := st.shared
	ss.mu.Lock()
	e := ss.m[sharedKey{weak.Make(n), parent}]
	var fresh bool
	var cachedRS *css.ComputedStyle
	if e != nil {
		fresh = e.lg == st.lg && e.pg == st.pg
		cachedRS = e.rs
	}
	ss.mu.Unlock()
	if e == nil || e.sg != st.gen || !slices.Equal(e.attrs, n.Attrs) {
		return nil
	}
	if fresh {
		ss.mu.Lock()
		ss.hits++
		ss.mu.Unlock()
		if cachedRS == nil && takeResolverStyle(n) {
			// reused once: worth the resolver's style, which keeps the
			// entry valid across style changes elsewhere
			rs := st.r.Style(n)
			ss.mu.Lock()
			e.rs = rs
			ss.mu.Unlock()
		}
		return e
	}
	if cachedRS == nil || st.r.Style(n) != cachedRS {
		return nil
	}
	ss.mu.Lock()
	e.lg, e.pg = st.lg, st.pg
	ss.rsHits++
	ss.mu.Unlock()
	return e
}

// takeResolverStyle reports whether the resolver's style of n tracks every
// input of its SVG base style. The resolver ignores the mask attribute: a
// rule change that only alters whether the attribute applies could leave
// the resolver's style alone.
func takeResolverStyle(n *dom.Node) bool {
	_, mask := n.GetAttribute("mask")
	return !mask
}

// storeShared records the base style of n under parent. The resolver's
// style is not taken on the first computation (it may not be computed
// yet: elements that are never reused would pay for two cascades); the
// first reuse or a recomputation takes it.
func (st *styler) storeShared(n *dom.Node, parent, base *css.ComputedStyle, decls []css.Declaration) {
	ss := st.shared
	k := sharedKey{weak.Make(n), parent}
	ss.mu.Lock()
	old := ss.m[k]
	ss.mu.Unlock()
	e := &sharedStyle{lg: st.lg, pg: st.pg, sg: st.gen, attrs: slices.Clone(n.Attrs), base: base, decls: decls}
	if old != nil && takeResolverStyle(n) {
		e.rs = st.r.Style(n)
	}
	ss.mu.Lock()
	ss.misses++
	if len(ss.m) >= maxSharedStyles {
		clear(ss.m)
	}
	ss.m[k] = e
	ss.mu.Unlock()
}
