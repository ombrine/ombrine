package css

// Negative :has() results, memoized per element during style resolution.
//
// A :has() argument whose combinators are all descendant combinators
// (":has(.a)", ":has(.a .b)") and whose compounds are plain type, class,
// ID and attribute selectors matches at an element only if it matches at
// every ancestor too: whatever lies inside the element lies inside its
// ancestors. So when the search from an anchor fails, it fails from every
// element in the anchor's subtree: failed anchors are recorded, and a
// search is skipped when the anchor or a near ancestor failed. Rules like
// amazon's ".s-card-container:has(.x) :has(.x)" (subject compound
// ":has(.x)", matched for every element inside a card) then scan a card
// subtree once instead of once per element (Chromium:
// CheckPseudoHasCacheScope).
//
// The memo lives in the ancestor-filter cache (bloomCache) and is dropped
// with it: ResetAncestorCache must be called when elements or attributes
// change. Only contexts made by Engine.collect for document-scope rules
// carry it (no shadow-tree scope, no :scope element).

// hasMemoMax bounds the entries of the memo; past it the memo is dropped
// and starts again.
const hasMemoMax = 1 << 15

// hasMemoUp bounds the ancestors knownNo looks at.
const hasMemoUp = 64

type hasMemoKey struct {
	sel *Selector
	el  Element
}

type hasMemo struct {
	no map[hasMemoKey]struct{}
}

// monotoneHas reports whether s (a :has() argument) has the subtree
// property above.
func monotoneHas(s *Selector) bool {
	if !s.relative || len(s.compounds) < 2 {
		return false
	}
	for i, c := range s.compounds {
		last := i == len(s.compounds)-1
		if !last && c.comb != CombDescendant {
			return false
		}
		for _, sm := range c.simples {
			switch sm.kind {
			case skType, skUniversal, skID, skClass, skAttr:
			case skHasAnchor:
				if !last {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// memoUsable reports whether ctx may use the memo for anchor e.
func (ctx *MatchContext) memoUsable(e Element) bool {
	return ctx.hasMemo != nil && ctx.ScopeHost == nil && ctx.Scope == nil && ctx.scopeRoot == nil &&
		comparableElement(e)
}

// knownNo reports whether the search for s from e is known to fail: it
// failed from e or from an ancestor of e.
func (m *hasMemo) knownNo(s *Selector, e Element) bool {
	if len(m.no) == 0 {
		return false
	}
	for x, n := e, 0; x != nil && n < hasMemoUp; x, n = parentOf(x), n+1 {
		if _, ok := m.no[hasMemoKey{s, x}]; ok {
			return true
		}
	}
	return false
}

// noteNo records that the search for s from e failed (fully searched).
func (m *hasMemo) noteNo(s *Selector, e Element) {
	if m.no == nil || len(m.no) >= hasMemoMax {
		m.no = make(map[hasMemoKey]struct{}, 64)
	}
	m.no[hasMemoKey{s, e}] = struct{}{}
}
