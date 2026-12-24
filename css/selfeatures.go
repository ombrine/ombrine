package css

import "strings"

// SelectorsUseNthOf reports whether a selector of l uses
// :nth-child(An+B of S) or :nth-last-child(An+B of S), at any depth inside
// functional pseudo-classes, ::slotted() or ::part() arguments. Nesting
// selectors (&) are not followed: the parent rule's selectors are rules of
// their own. The walk is bounded (depth and node count); when a bound is
// hit it answers true (conservative for style invalidation).
func SelectorsUseNthOf(l SelectorList) bool {
	budget := 1 << 16
	return listUsesNthOf(l, 0, &budget)
}

func listUsesNthOf(l SelectorList, depth int, budget *int) bool {
	if depth > maxSelectorDepth+2 {
		return true
	}
	for _, s := range l {
		if s == nil {
			continue
		}
		for i := range s.compounds {
			for j := range s.compounds[i].simples {
				if simpleUsesNthOf(&s.compounds[i].simples[j], depth, budget) {
					return true
				}
			}
		}
		for j := range s.partSimples() {
			if simpleUsesNthOf(&s.partSimples()[j], depth, budget) {
				return true
			}
		}
		if listUsesNthOf(s.slotted(), depth+1, budget) {
			return true
		}
	}
	return false
}

func simpleUsesNthOf(x *simple, depth int, budget *int) bool {
	if *budget--; *budget < 0 {
		return true
	}
	if x.kind != skPseudoClass || x.sub == nil {
		return false
	}
	if x.pc == pcNthChild || x.pc == pcNthLastChild {
		return true
	}
	return listUsesNthOf(x.sub, depth+1, budget)
}

// NthOfDeps summarizes what the "of S" selector lists of
// :nth-child(An+B of S) and :nth-last-child(An+B of S) depend on, so style
// invalidation can tell whether an attribute or state change of an element
// can change which of its siblings match S (and with it their indexes)
// instead of restyling the whole document.
type NthOfDeps struct {
	// Any: some selector uses :nth-child(... of S).
	Any bool
	// All: S uses something not summarized below (positional or tree
	// pseudo-classes, :has(), :lang(), custom states, an nth-of inside
	// ::slotted()/::part()/:has(), or a bound was hit): any change may
	// matter.
	All bool
	// Attrs (ASCII lowercase), Classes and IDs (as written) are the
	// attribute names, classes and ids tested inside S; States the element
	// states.
	Attrs, Classes, IDs []string
	// States has bit 1<<s set for each element state s tested (all states
	// past 63 share bit 63).
	States uint64
	// Complex: S has combinators, so a change to an element can change
	// whether its descendants match S.
	Complex bool
	// Desc: an nth-of pseudo-class sits outside the subject compound, so
	// the descendants of the siblings depend on it, not only the siblings.
	Desc bool
	// Pseudo: a selector using nth-of has a pseudo-element.
	Pseudo bool
}

// maxNthOfNames bounds the names an NthOfDeps records; past it the
// summary gives up (All).
const maxNthOfNames = 256

// AddSelectors adds the nth-of dependencies of l (a rule's selectors) to d
// and reports whether l uses nth-of at all. The walk is bounded like
// SelectorsUseNthOf; past a bound d.All is set.
func (d *NthOfDeps) AddSelectors(l SelectorList) bool {
	if !SelectorsUseNthOf(l) {
		return false
	}
	d.Any = true
	budget := 1 << 16
	for _, s := range l {
		if s == nil {
			continue
		}
		if s.PseudoElement != PseudoNone {
			d.Pseudo = true
		}
		if listUsesNthOf(s.slotted(), 0, &budget) {
			d.All = true
		}
		for j := range s.partSimples() {
			if simpleUsesNthOf(&s.partSimples()[j], 0, &budget) {
				d.All = true
			}
		}
		d.walkOuter(s, true, 0, &budget)
	}
	if budget < 0 {
		d.All = true
	}
	return true
}

// walkOuter finds the nth-of pseudo-classes of selector s (outside any
// "of S" list); subject tells whether s's rightmost compound is the
// subject of the rule's selector.
func (d *NthOfDeps) walkOuter(s *Selector, subject bool, depth int, budget *int) {
	if depth > maxSelectorDepth+2 {
		d.All = true
		return
	}
	for i := range s.compounds {
		subj := subject && i == 0
		for j := range s.compounds[i].simples {
			x := &s.compounds[i].simples[j]
			if *budget--; *budget < 0 {
				d.All = true
				return
			}
			if x.kind != skPseudoClass || x.sub == nil || !listUsesNthOf(x.sub, depth+1, budget) && x.pc != pcNthChild && x.pc != pcNthLastChild {
				continue
			}
			switch x.pc {
			case pcNthChild, pcNthLastChild:
				if !subj {
					d.Desc = true
				}
				for _, t := range x.sub {
					if t != nil {
						d.walkS(t, depth+1, budget)
					}
				}
			case pcNot, pcIs, pcWhere:
				for _, t := range x.sub {
					if t != nil {
						d.walkOuter(t, subj, depth+1, budget)
					}
				}
			default: // :has(), :host(), ...: not summarized
				d.All = true
			}
		}
	}
}

// walkS records the dependencies of selector t of an "of S" list.
func (d *NthOfDeps) walkS(t *Selector, depth int, budget *int) {
	if depth > maxSelectorDepth+2 || len(d.Attrs)+len(d.Classes)+len(d.IDs) > maxNthOfNames {
		d.All = true
		return
	}
	if len(t.compounds) > 1 {
		d.Complex = true
	}
	for i := range t.compounds {
		for j := range t.compounds[i].simples {
			x := &t.compounds[i].simples[j]
			if *budget--; *budget < 0 {
				d.All = true
				return
			}
			switch x.kind {
			case skType, skUniversal:
			case skID:
				d.IDs = append(d.IDs, x.name)
			case skClass:
				d.Classes = append(d.Classes, x.name)
			case skAttr:
				d.Attrs = append(d.Attrs, asciiLowerSel(x.name))
			case skPseudoClass:
				switch x.pc {
				case pcState:
					d.States |= stateBit(x.elState())
				case pcLink, pcVisited, pcAnyLink:
					d.Attrs = append(d.Attrs, "href")
					d.States |= stateBit(StateLink) | stateBit(StateVisited)
				case pcNot, pcIs, pcWhere:
					for _, u := range x.sub {
						if u != nil {
							d.walkS(u, depth+1, budget)
						}
					}
				default:
					d.All = true
				}
			default:
				d.All = true
			}
		}
	}
}

func asciiLowerSel(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// Merge returns the union of d and o (new slices: neither is modified).
func (d NthOfDeps) Merge(o NthOfDeps) NthOfDeps {
	if !o.Any {
		return d
	}
	if !d.Any {
		return o
	}
	r := NthOfDeps{Any: true, All: d.All || o.All, States: d.States | o.States,
		Complex: d.Complex || o.Complex, Desc: d.Desc || o.Desc, Pseudo: d.Pseudo || o.Pseudo}
	r.Attrs = append(append([]string(nil), d.Attrs...), o.Attrs...)
	r.Classes = append(append([]string(nil), d.Classes...), o.Classes...)
	r.IDs = append(append([]string(nil), d.IDs...), o.IDs...)
	if len(r.Attrs)+len(r.Classes)+len(r.IDs) > maxNthOfNames {
		r.All = true
		r.Attrs, r.Classes, r.IDs = nil, nil, nil
	}
	return r
}

// AttrMatters reports whether a change of attribute name (any case) can
// change which elements match S. Class and id changes are tested with
// ClassMatters and IDMatters.
func (d *NthOfDeps) AttrMatters(name string) bool {
	if !d.Any {
		return false
	}
	if d.All {
		return true
	}
	name = asciiLowerSel(name)
	for _, a := range d.Attrs {
		if a == name {
			return true
		}
	}
	return false
}

// ClassMatters reports whether class c is tested inside S (ASCII
// case-insensitively, conservative for quirks mode).
func (d *NthOfDeps) ClassMatters(c string) bool {
	return d.nameIn(d.Classes, c, "class")
}

// IDMatters reports whether id v is tested inside S.
func (d *NthOfDeps) IDMatters(v string) bool {
	return d.nameIn(d.IDs, v, "id")
}

func (d *NthOfDeps) nameIn(l []string, v, attr string) bool {
	if !d.Any {
		return false
	}
	if d.All || d.AttrMatters(attr) { // [class~=x], [id]
		return true
	}
	for _, x := range l {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// StatesMatter reports whether a change of element state changed can
// change which elements match S.
func (d *NthOfDeps) StatesMatter(changed ElementState) bool {
	return d.Any && (d.All || d.States&stateBit(changed) != 0)
}

func stateBit(s ElementState) uint64 {
	if s > 63 {
		s = 63
	}
	return 1 << s
}
