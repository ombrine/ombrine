package style

import (
	"browser/css"
	"browser/dom"
)

// tryKey identifies a position-try style: an element (or its ::before /
// ::after) with an @position-try rule applied.
type tryKey struct {
	n      *dom.Node
	pseudo css.PseudoElement
	name   string
}

// tryEntry is a cached position-try style, valid while the element's own
// style is base and the rule is rule.
type tryEntry struct {
	base, cs *css.ComputedStyle
	rule     *css.PositionTryRule
}

// maxTryCache bounds the position-try style cache.
const maxTryCache = 1024

// PositionTryStyle returns the style of element n (of its pseudo-element
// when pseudo is not PseudoNone) with the declarations of the
// @position-try rule name applied in the position fallback origin
// (css-anchor-position-1 §6.4), or nil when there is no such rule. Layout
// uses it for position-try-fallbacks options.
func (r *Resolver) PositionTryStyle(n *dom.Node, pseudo css.PseudoElement, name string) *css.ComputedStyle {
	r.sync()
	if n == nil || n.Type != dom.ElementNode || name == "" {
		return nil
	}
	rule := r.Engine.PositionTry(name)
	if rule == nil {
		return nil
	}
	var base *css.ComputedStyle
	if pseudo == css.PseudoNone {
		base = r.style(n, 0)
	} else {
		base = r.PseudoStyle(n, pseudo)
	}
	if base == nil {
		return nil
	}
	k := tryKey{n, pseudo, name}
	if e, ok := r.tryCache[k]; ok && e.base == base && e.rule == rule {
		return e.cs
	}
	var cs *css.ComputedStyle
	if pseudo == css.PseudoNone {
		var parent *css.ComputedStyle
		if p := n.StyleParent(); p != nil {
			parent = r.style(p, 0)
		}
		cs = r.Engine.ComputeTry(Element(n), r.inlineDecls(n), parent, css.PseudoNone, rule)
		if r.Override != nil {
			if o := r.Override(n, cs); o != nil {
				cs = o
			}
		}
	} else {
		cs = r.Engine.ComputeTry(Element(n), nil, r.style(n, 0), pseudo, rule)
	}
	if cs == nil {
		return nil
	}
	if r.tryCache == nil || len(r.tryCache) >= maxTryCache {
		r.tryCache = map[tryKey]tryEntry{}
	}
	r.tryCache[k] = tryEntry{base: base, cs: cs, rule: rule}
	return cs
}
