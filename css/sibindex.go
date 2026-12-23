package css

// siblingCache memoizes sibling-index() and sibling-count() per element
// for one state of the tree: it lives in the Engine's bloomCache, which
// ResetAncestorCache drops whenever elements may have moved. Without it
// every occurrence of the functions walked the sibling list, so N
// siblings using them cost O(N^2) walks (times the occurrences per
// declaration), with nothing to interrupt the style computation.
//
// A lookup walks towards the start (index) or the end (count) of the
// sibling list only until it meets an element whose answer is cached,
// and records the answer of every element it walked over, so styling a
// sibling list in any order costs O(N) walks in total.
type siblingCache struct {
	idx map[Element]int32
	cnt map[Element]int32
	// used: an answer was read since the engine last cleared it (the
	// style being computed depends on the element's position: no
	// matched-properties cache entry, matchcache.go)
	used bool
}

const (
	maxSiblingWalk  = 1 << 20 // bound one walk on huge sibling lists (as the plain walk)
	maxSiblingCache = 1 << 20 // entries per map; the map is dropped beyond (answers stay exact)
)

func nilSibling(s Element) bool { return s == nil || isNilElement(s) }

// treeCountCached returns sibling-index() / sibling-count() of el, from c
// when el can key a map (c may be nil).
func treeCountCached(c *siblingCache, el Element, op CalcOp) int {
	if c != nil {
		c.used = true
	}
	if nilSibling(el) {
		return 1
	}
	if c == nil || !comparableElement(el) {
		return treeCount(el, op)
	}
	if op == CalcSiblingIndex {
		return c.index(el)
	}
	return c.count(el)
}

func (c *siblingCache) index(el Element) int {
	if v, ok := c.idx[el]; ok {
		return int(v)
	}
	// steps uncached elements precede el, after the first sibling or
	// after an element with a cached index
	steps, base := 0, 1
	for s := el.PrevElementSibling(); !nilSibling(s) && steps < maxSiblingWalk; s = s.PrevElementSibling() {
		if v, ok := c.idx[s]; ok {
			base = int(v) + 1
			break
		}
		steps++
	}
	n := base + steps
	if c.idx == nil || len(c.idx)+steps+1 > maxSiblingCache {
		c.idx = make(map[Element]int32, 64)
	}
	// record el and the elements walked over
	s := el
	for i := 0; i <= steps && !nilSibling(s); i++ {
		c.idx[s] = int32(n - i)
		s = s.PrevElementSibling()
	}
	return n
}

func (c *siblingCache) count(el Element) int {
	if v, ok := c.cnt[el]; ok {
		return int(v)
	}
	// steps uncached elements follow el, up to the last sibling (whose
	// index is the count) or an element with a cached count
	steps, n := 0, -1
	for s := el.NextElementSibling(); !nilSibling(s) && steps < maxSiblingWalk; s = s.NextElementSibling() {
		if v, ok := c.cnt[s]; ok {
			n = int(v)
			break
		}
		steps++
	}
	if n < 0 {
		n = c.index(el) + steps
	}
	if c.cnt == nil || len(c.cnt)+steps+1 > maxSiblingCache {
		c.cnt = make(map[Element]int32, 64)
	}
	s := el
	for i := 0; i <= steps && !nilSibling(s); i++ {
		c.cnt[s] = int32(n)
		s = s.NextElementSibling()
	}
	return n
}
