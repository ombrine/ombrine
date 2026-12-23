package css

// Scoping roots of @scope rules, memoized per element.
//
// For a top-level @scope (root) to (limit) rule set, the roots "live" at
// an element x are the inclusive ancestors r of x that match the root
// selector with no element in (r, x] matching the limit (with :scope = r).
// They follow from the parent's:
//
//	live(x) = [x if x matches root] + {r in live(parent) : x does not match limit(r)}
//
// so with the parent's set cached, each element costs one root match and
// one limit match per live root (one in all, when the limit does not use
// :scope), instead of a walk over every ancestor for every scoped rule
// that matched the element (notion.so: 18 surface scopes over a 40-deep
// tree; 8x the cost of the same rules unscoped). All rules of one @scope
// block share a scopeInfo, hence one memo entry per element.
//
// The memo lives in the ancestor-filter cache (bloomCache) and is dropped
// with it: ResetAncestorCache must be called when elements, attributes or
// element states change. Elements that cannot key a map use the walk in
// scopedMatchAux.

// maxLiveRoots bounds the live roots kept per element; past it the element
// and its descendants use the ancestor walk.
const maxLiveRoots = 32

// scopeMemoGen is the size of one generation of the memo.
const scopeMemoGen = 1 << 14

type scopeMemoKey struct {
	sc *scopeInfo
	el Element
}

// scopeRoots are the live roots at an element, nearest first. Slices are
// immutable once stored (children share their parent's when unchanged).
type scopeRoots struct {
	roots    []Element
	outer    []Element // nested @scope: the parent-scope root of each root
	overflow bool      // more than maxLiveRoots: use the walk
}

type scopeMemo struct {
	cur, old map[scopeMemoKey]scopeRoots
}

func (m *scopeMemo) get(k scopeMemoKey) (scopeRoots, bool) {
	if r, ok := m.cur[k]; ok {
		return r, true
	}
	if r, ok := m.old[k]; ok {
		m.put(k, r)
		return r, true
	}
	return scopeRoots{}, false
}

func (m *scopeMemo) put(k scopeMemoKey, r scopeRoots) {
	if m.cur == nil || len(m.cur) >= scopeMemoGen {
		m.old, m.cur = m.cur, make(map[scopeMemoKey]scopeRoots, 64)
	}
	m.cur[k] = r
}

// liveRoots returns the live scoping roots of sc at el (nearest first; a
// nested scope may list a root more than once, consecutively). ok is false
// when the memo cannot answer (an element that cannot key a map, too many
// live roots, an interrupted or too long walk); the caller then walks the
// ancestors itself.
func (e *Engine) liveRoots(sc *scopeInfo, el Element, aux *MatchContext) (roots []Element, ok bool) {
	if e.noScopeMemo || !comparableElement(el) {
		return nil, false
	}
	return e.liveRootsAt(sc, el, aux, 0)
}

// Nested @scope (sc.parent != nil). A root r of sc is valid for the
// subject x when some root R of the parent scope that is valid for x lies
// above r (or is r, when the root selector uses :scope), r matches the
// root selector with :scope = R, and no limit of sc lies in (r, x]. Since
// a parent root valid for x is valid for every element between it and x,
// the memo keeps (r, R) pairs and filters them going down:
//
//	pairs(x) = {(r, R) in pairs(parent) : R live for the parent scope at x, x not a limit of r}
//	         + {(x, R) : R live for the parent scope at x, x matches the root with :scope = R}
//
// (scopeRoots.outer holds the R of each root). This replaces the walk in
// isScopeRoot, O(depth^2) per element for every rule of a nested @scope
// (notion.so nests its theme scopes in @scope(.nds): 63% of its main
// thread).
func (e *Engine) liveRootsAt(sc *scopeInfo, el Element, aux *MatchContext, depth int) (roots []Element, ok bool) {
	if depth > maxRuleDepth {
		return nil, false
	}
	memo := &e.bloom.scopes
	if r, hit := memo.get(scopeMemoKey{sc, el}); hit {
		return r.roots, !r.overflow
	}
	// walk up to the nearest ancestor with a memo entry, then compute
	// top-down
	path := []Element{el}
	var cur, outer []Element // live roots (and their parent-scope roots) at the parent of path's last element
	for a := parentOf(el); a != nil; a = parentOf(a) {
		if !comparableElement(a) || len(path) > maxScopeWalk {
			return nil, false
		}
		if r, hit := memo.get(scopeMemoKey{sc, a}); hit {
			if r.overflow {
				return nil, false
			}
			cur, outer = r.roots, r.outer
			break
		}
		path = append(path, a)
	}
	for i := len(path) - 1; i >= 0; i-- {
		x := path[i]
		if aux.step(); aux.stopped {
			return nil, false
		}
		var outerX []Element // parent-scope roots live at x
		if sc.parent != nil {
			var ok bool
			if outerX, ok = e.liveRootsAt(sc.parent, x, aux, depth+1); !ok {
				return nil, false
			}
		}
		if len(cur) > 0 && (sc.parent != nil || sc.limit != nil) {
			cutAll := sc.limit != nil && !sc.limitRef && scopeSelMatches(sc.limit, x, nil, aux)
			if cutAll {
				cur, outer = nil, nil // cuts off every root above x
			} else {
				var kept, keptOuter []Element
				filtered := false
				for j, r := range cur {
					drop := sc.parent != nil && !containsElement(outerX, outer[j])
					if !drop && sc.limit != nil && sc.limitRef {
						drop = scopeSelMatches(sc.limit, x, r, aux)
					}
					if drop {
						if !filtered {
							filtered = true
							kept = append(make([]Element, 0, len(cur)), cur[:j]...)
							if outer != nil {
								keptOuter = append(make([]Element, 0, len(cur)), outer[:j]...)
							}
						}
					} else if filtered {
						kept = append(kept, r)
						if outer != nil {
							keptOuter = append(keptOuter, outer[j])
						}
					}
				}
				if filtered {
					cur, outer = kept, keptOuter
				}
			}
		}
		var newOuter []Element // nested: the parent-scope roots that make x a root
		var isRoot bool
		switch {
		case sc.parent != nil:
			rootOK := sc.root == nil || sc.rootRef || scopeSelMatches(sc.root, x, nil, aux)
			for _, R := range outerX {
				if !rootOK {
					break
				}
				if !sc.rootRef && sameElement(R, x) {
					continue // the implicit ":scope " prefix needs a proper ancestor
				}
				if len(newOuter) > 0 && sameElement(newOuter[len(newOuter)-1], R) {
					continue // R listed twice (it roots its scope via several parents)
				}
				if !sc.rootRef || sc.root == nil || scopeSelMatches(sc.root, x, R, aux) {
					newOuter = append(newOuter, R)
				}
			}
			isRoot = len(newOuter) > 0
		case sc.root == nil:
			isRoot = x.IsRoot()
		default:
			isRoot = scopeSelMatches(sc.root, x, nil, aux)
		}
		if aux.stopped {
			return nil, false // partial answers are not cached
		}
		if isRoot {
			n := 1
			if sc.parent != nil {
				n = len(newOuter)
			}
			if len(cur)+n > maxLiveRoots {
				memo.put(scopeMemoKey{sc, x}, scopeRoots{overflow: true})
				return nil, false
			}
			next := make([]Element, len(cur)+n)
			for k := 0; k < n; k++ {
				next[k] = x
			}
			copy(next[n:], cur)
			cur = next
			if sc.parent != nil {
				no := make([]Element, len(next))
				copy(no, newOuter)
				copy(no[n:], outer)
				outer = no
			}
		}
		memo.put(scopeMemoKey{sc, x}, scopeRoots{roots: cur, outer: outer})
	}
	return cur, true
}

// containsElement reports whether l holds el.
func containsElement(l []Element, el Element) bool {
	for _, x := range l {
		if sameElement(x, el) {
			return true
		}
	}
	return false
}
