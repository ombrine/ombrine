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
// element states change. Nested @scope rules and elements that cannot key
// a map use the walk in scopedMatchAux.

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
	overflow bool // more than maxLiveRoots: use the walk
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

// liveRoots returns the live scoping roots of the top-level scope sc at el
// (nearest first). ok is false when the memo cannot answer (an element
// that cannot key a map, too many live roots, an interrupted or too long
// walk); the caller then walks the ancestors itself.
func (e *Engine) liveRoots(sc *scopeInfo, el Element, aux *MatchContext) (roots []Element, ok bool) {
	if sc.parent != nil || e.noScopeMemo || !comparableElement(el) {
		return nil, false
	}
	memo := &e.bloom.scopes
	if r, hit := memo.get(scopeMemoKey{sc, el}); hit {
		return r.roots, !r.overflow
	}
	// walk up to the nearest ancestor with a memo entry, then compute
	// top-down
	path := []Element{el}
	var cur []Element // live roots at the parent of path's last element
	for a := parentOf(el); a != nil; a = parentOf(a) {
		if !comparableElement(a) || len(path) > maxScopeWalk {
			return nil, false
		}
		if r, hit := memo.get(scopeMemoKey{sc, a}); hit {
			if r.overflow {
				return nil, false
			}
			cur = r.roots
			break
		}
		path = append(path, a)
	}
	for i := len(path) - 1; i >= 0; i-- {
		x := path[i]
		if aux.step(); aux.stopped {
			return nil, false
		}
		if sc.limit != nil && len(cur) > 0 {
			if !sc.limitRef {
				if scopeSelMatches(sc.limit, x, nil, aux) {
					cur = nil // cuts off every root above x
				}
			} else {
				var kept []Element
				for j, r := range cur {
					if scopeSelMatches(sc.limit, x, r, aux) {
						if kept == nil {
							kept = append(make([]Element, 0, len(cur)), cur[:j]...)
						}
					} else if kept != nil {
						kept = append(kept, r)
					}
				}
				if kept != nil {
					cur = kept
				}
			}
		}
		var isRoot bool
		if sc.root == nil {
			isRoot = x.IsRoot()
		} else {
			isRoot = scopeSelMatches(sc.root, x, nil, aux)
		}
		if aux.stopped {
			return nil, false // partial answers are not cached
		}
		if isRoot {
			if len(cur) >= maxLiveRoots {
				memo.put(scopeMemoKey{sc, x}, scopeRoots{overflow: true})
				return nil, false
			}
			next := make([]Element, len(cur)+1)
			next[0] = x
			copy(next[1:], cur)
			cur = next
		}
		memo.put(scopeMemoKey{sc, x}, scopeRoots{roots: cur})
	}
	return cur, true
}
