package css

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
		for j := range s.PartSimples {
			if simpleUsesNthOf(&s.PartSimples[j], depth, budget) {
				return true
			}
		}
		if listUsesNthOf(s.Slotted, depth+1, budget) {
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
