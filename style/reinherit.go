package style

import (
	"browser/css"
	"browser/dom"
)

// Inherited-only restyles for custom-property changes.
//
// A script that sets a custom property on an element on every scroll step
// (github's blame view sets --blame-virt-total-size on the wrapper of its
// virtualized lines; many sites set --scroll-y or --vh on the root)
// changes that element's style only in its custom properties. Its
// descendants inherit the new set, but only those whose matched
// declarations read a changed property can compute anything else
// differently (css.ComputedStyle.ReadsCustom). The others keep their
// style object, which gets the new inherited set in place
// (css.ComputedStyle.RebaseCustom): no selector matching, no new style
// pointers, nothing for layout to rebuild. Elements that read a changed
// property, declare custom properties of their own, or animate are
// recomputed and compared as usual, and the walk continues below them
// with whatever their own set changed.

// maxReinherit bounds the elements one reinherit walk visits; past it the
// rest is dropped (restyled from scratch).
const maxReinherit = 1 << 18

// maxReinheritDepth bounds the recursion of a reinherit walk; deeper
// subtrees are dropped.
const maxReinheritDepth = 512

// reinheritCustom handles a change of e's style that css.CustomOnlyChange
// reported (e's custom property set went from oldC to newC, names may
// differ): e's descendants are brought up to date, as dropDescendants
// would after a full restyle of them.
func (r *Resolver) reinheritCustom(e *dom.Node, oldC, newC *css.CustomProps, names *css.NameBloom) {
	w := reinheritWalk{budget: maxReinherit}
	r.reinheritKids(e, oldC, newC, names, 0, &w)
}

// reinheritWalk is the state of one reinherit walk.
type reinheritWalk struct {
	budget int            // elements left to visit
	memo   css.RebaseMemo // RebaseCustom's checks, shared by the walk's styles
}

// reinheritKids applies the change to the flat-tree children of e (style
// parent e): its shadow root's children and its light children.
func (r *Resolver) reinheritKids(e *dom.Node, oldC, newC *css.CustomProps, names *css.NameBloom, depth int, w *reinheritWalk) {
	if e.Namespace == dom.NamespaceHTML && e.LocalName == "slot" || depth > maxReinheritDepth {
		r.dropDescendants(e) // assigned nodes inherit from a slot
		return
	}
	parent := r.cache[e]
	if parent == nil {
		r.dropDescendants(e)
		return
	}
	visit := func(c *dom.Node) {
		if c.Type != dom.ElementNode || !r.clean {
			return
		}
		if c.StyleParent() != e {
			r.dropSubtree(c) // slotted somewhere else
			return
		}
		r.reinheritOne(c, parent, oldC, newC, names, depth+1, w)
	}
	if sr := e.ShadowRoot(); sr != nil {
		for c := sr.FirstChild; c != nil; c = c.NextSibling {
			visit(c)
		}
	}
	for c := e.FirstChild; c != nil; c = c.NextSibling {
		visit(c)
	}
}

// reinheritOne brings element c (style parent style parent, whose custom
// set went from oldC to newC) up to date.
func (r *Resolver) reinheritOne(c *dom.Node, parent *css.ComputedStyle, oldC, newC *css.CustomProps, names *css.NameBloom, depth int, w *reinheritWalk) {
	cs, ok := r.cache[c]
	if !ok {
		return // not styled yet (it inherits at its first computation)
	}
	if w.budget--; w.budget <= 0 {
		r.dropSubtree(c)
		return
	}
	if !cs.ReadsCustom(names) && r.rebasePseudo(c, oldC, names) && cs.RebaseCustom(oldC, newC, names, &w.memo) {
		if set := r.pseudo[c]; set != nil {
			for _, ps := range set {
				if ps != nil && ps != noPseudo && ps != noPseudoBox && !ps.RebaseCustom(oldC, newC, names, &w.memo) {
					r.dropPseudo(c) // (animated, or declaring a changed property)
					break
				}
			}
		}
		r.reinheritKids(c, oldC, newC, names, depth, w)
		return
	}
	// c reads or declares a changed property, has custom properties of
	// its own or animates: restyle it as flushRestyle does
	ncs := r.computeOne(c, parent, cs)
	ch := css.DiffStyles(cs, ncs)
	if ch == 0 {
		cs.KeepDeps(ncs)
		return // equal (its set too, by value): its descendants and pseudo-elements keep inheriting from cs
	}
	delete(r.pseudo, c)
	r.cache[c] = ncs
	r.noteChanged(c)
	if n2, ok := css.CustomOnlyChange(cs, ncs); ok && r.Engine.CustomRebaseSafe(&n2) {
		r.reinheritKids(c, cs.Custom, ncs.Custom, &n2, depth, w)
	} else if ch&css.StyleInherited != 0 || r.postPass() {
		r.dropDescendants(c)
	} else {
		r.dropInheritingChildren(c)
	}
	if ch&css.StyleLayout != 0 {
		r.layoutChanged()
	} else {
		r.paintChanged(c)
	}
}

// rebasePseudo reports whether the cached pseudo-element styles of c can
// take the new custom set in place: none reads a changed property and
// each inherits c's whole set (Custom == oldC).
func (r *Resolver) rebasePseudo(c *dom.Node, oldC *css.CustomProps, names *css.NameBloom) bool {
	set := r.pseudo[c]
	if set == nil {
		return true
	}
	for _, ps := range set {
		if ps == nil || ps == noPseudo || ps == noPseudoBox {
			continue
		}
		if ps.Custom != oldC || ps.ReadsCustom(names) {
			return false
		}
	}
	return true
}

// dropPseudo drops the cached pseudo-element styles of c (their boxes may
// change).
func (r *Resolver) dropPseudo(c *dom.Node) {
	if r.pseudo[c] == nil {
		return
	}
	delete(r.pseudo, c)
	r.noteChanged(c)
	r.layoutChanged()
}
