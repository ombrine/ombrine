package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
)

// Hit-test index.
//
// hitBox used to test every display item, back to front, mapping the
// point through each item's spatial node: three full scans per mouse move
// (HitTest, CursorAt, LinkAt) on pages with tens of thousands of items.
// The index groups the hit-testable items by spatial node (the point maps
// to the same local coordinates for every item of a group) and buckets
// each group's items by the vertical extent of their rectangles in the
// group's local (layout) space. A query maps the point once per group,
// takes the items of the bucket under it, and tests those candidates in
// paint order, back to front, with the same per-item test as the scan.
// Every item whose rectangle contains the local point is a candidate, so
// the result is the scan's.
//
// Local coordinates do not move when a scroll offset, a sticky offset or
// a transform changes (those live in the spatial nodes), so the index only
// depends on the items: it is built on the first query of each display
// list generation (in-place updates bump the generation too).

const (
	hitSmallGroup  = 16   // groups up to this size are tested whole
	hitBucketH     = 128  // bucket height (local px)
	hitMaxBuckets  = 4096 // per group (taller groups get taller buckets)
	hitMaxItemSpan = 32   // items spanning more buckets are tested always
)

type hitIndex struct {
	dl           *displayList
	gen          int
	groups       []hitGroup
	byGrp        map[*spatial]int32
	lists        []hitList     // query scratch: candidate lists
	heap         []int32       // query scratch: lists by their last candidate
	lps          []geom.Point  // per group: the query point in local coordinates
	invs         []geom.Matrix // per group: cached inverted world matrix
	oks          []bool        // per group: the world matrix was invertible
	invValid     bool
	invScrollGen uint64
	invSX, invSY float64
}

type hitGroup struct {
	sp     *spatial
	items  []int32 // all items, in paint order (build scratch for large groups)
	always []int32 // items tested for every point in the group, in paint order
	y0, bh float64 // bucket origin and height
	// bounds of the items' rects: no item contains a point outside
	// (rectContains), so the group is skipped for such points
	bx0, by0, bx1, by1 float64
	offs               []int32 // bucket b holds ents[offs[b]:offs[b+1]] (paint order)
	ents               []int32
}

// hitList is a run of candidate items of one group, in paint order.
type hitList struct {
	ents []int32
	grp  int32
}

// hitIndexFor returns the index of the current display list.
func (t *Tree) hitIndexFor() *hitIndex {
	dl := t.dl
	if h := t.hix; h != nil && h.dl == dl && h.gen == dl.gen {
		return h
	}
	h := buildHitIndex(dl)
	t.hix = h
	return h
}

func buildHitIndex(dl *displayList) *hitIndex {
	h := &hitIndex{dl: dl, gen: dl.gen, byGrp: map[*spatial]int32{}}
	items := dl.items
	for i := range items {
		it := &items[i]
		if !it.hit || it.box == nil {
			continue
		}
		g, ok := h.byGrp[it.sp]
		if !ok {
			g = int32(len(h.groups))
			h.byGrp[it.sp] = g
			h.groups = append(h.groups, hitGroup{sp: it.sp})
		}
		h.groups[g].items = append(h.groups[g].items, int32(i))
	}
	for gi := range h.groups {
		h.groups[gi].build(items)
	}
	h.lps = make([]geom.Point, len(h.groups))
	h.invs = make([]geom.Matrix, len(h.groups))
	h.oks = make([]bool, len(h.groups))
	return h
}

func finiteY(r geom.Rect) bool { return finite(r.Min.Y) && finite(r.Max.Y) }

// build buckets the group's items by vertical extent.
func (g *hitGroup) build(items []ditem) {
	g.bx0, g.by0 = math.Inf(1), math.Inf(1)
	g.bx1, g.by1 = math.Inf(-1), math.Inf(-1)
	for _, i := range g.items {
		r := items[i].rect
		if r.Min.X != r.Min.X || r.Min.Y != r.Min.Y || r.Max.X != r.Max.X || r.Max.Y != r.Max.Y {
			continue // NaN: contains no point
		}
		g.bx0, g.by0 = math.Min(g.bx0, r.Min.X), math.Min(g.by0, r.Min.Y)
		g.bx1, g.by1 = math.Max(g.bx1, r.Max.X), math.Max(g.by1, r.Max.Y)
	}
	if len(g.items) <= hitSmallGroup {
		g.always, g.items = g.items, nil
		return
	}
	y0, y1 := math.Inf(1), math.Inf(-1)
	for _, i := range g.items {
		r := items[i].rect
		if finiteY(r) && r.Min.Y < r.Max.Y {
			y0 = math.Min(y0, r.Min.Y)
			y1 = math.Max(y1, r.Max.Y)
		}
	}
	if !(y0 < y1) {
		g.always, g.items = g.items, nil
		return
	}
	bh := float64(hitBucketH)
	nb := int(math.Ceil((y1 - y0) / bh))
	if nb > hitMaxBuckets || nb < 1 {
		nb = hitMaxBuckets
		bh = (y1 - y0) / hitMaxBuckets
	}
	g.y0, g.bh = y0, bh
	// two passes: count the entries of each bucket, then fill them in
	// item (paint) order
	counts := make([]int32, nb+1)
	for _, i := range g.items {
		b0, b1, ok := g.span(items[i].rect, nb)
		if !ok {
			continue
		}
		for b := b0; b <= b1; b++ {
			counts[b+1]++
		}
	}
	for b := 1; b <= nb; b++ {
		counts[b] += counts[b-1]
	}
	g.offs = counts
	g.ents = make([]int32, counts[nb])
	next := append([]int32(nil), counts[:nb]...)
	for _, i := range g.items {
		b0, b1, ok := g.span(items[i].rect, nb)
		if !ok {
			g.always = append(g.always, i)
			continue
		}
		for b := b0; b <= b1; b++ {
			g.ents[next[b]] = i
			next[b]++
		}
	}
	g.items = nil
}

// span returns the buckets item rect r is in. ok is false for items that
// are tested for every point (non-finite or tall rectangles); an empty
// span (b0 > b1) means the item can contain no point.
func (g *hitGroup) span(r geom.Rect, nb int) (b0, b1 int, ok bool) {
	if !finiteY(r) {
		return 0, 0, false
	}
	if !(r.Min.Y < r.Max.Y) {
		return 1, 0, true // contains nothing (rectContains)
	}
	b0, b1 = g.bucket(r.Min.Y, nb), g.bucket(r.Max.Y, nb)
	if b1-b0+1 > hitMaxItemSpan {
		return 0, 0, false
	}
	return b0, b1, true
}

// bucket returns the (clamped) bucket of local y. It is monotonic in y,
// so a point inside an item's [Min.Y, Max.Y) falls in one of its buckets.
func (g *hitGroup) bucket(y float64, nb int) int {
	f := math.Floor((y - g.y0) / g.bh)
	if !(f > 0) {
		return 0
	}
	if f >= float64(nb-1) {
		return nb - 1
	}
	return int(f)
}

// candidates appends the lists of items of the group that may contain
// local point lp.
func (g *hitGroup) candidates(out []hitList, gi int32, lp geom.Point) []hitList {
	if !(lp.X >= g.bx0 && lp.X < g.bx1 && lp.Y >= g.by0 && lp.Y < g.by1) {
		return out
	}
	if len(g.always) > 0 {
		out = append(out, hitList{g.always, gi})
	}
	if g.offs != nil && finite(lp.Y) {
		b := g.bucket(lp.Y, len(g.offs)-1)
		if e := g.ents[g.offs[b]:g.offs[b+1]]; len(e) > 0 {
			out = append(out, hitList{e, gi})
		}
	}
	return out
}

// last returns the last (topmost) item of list i.
func (h *hitIndex) last(i int32) int32 {
	e := h.lists[i].ents
	return e[len(e)-1]
}

// down restores the max-heap property of h.heap (by last item) from k.
func (h *hitIndex) down(k int) {
	hp := h.heap
	for {
		c := 2*k + 1
		if c >= len(hp) {
			return
		}
		if c+1 < len(hp) && h.last(hp[c+1]) > h.last(hp[c]) {
			c++
		}
		if h.last(hp[c]) <= h.last(hp[k]) {
			return
		}
		hp[k], hp[c] = hp[c], hp[k]
		k = c
	}
}

// invertFast inverts m, with a fast path for translations that gives the
// same point mapping as Invert (x + -E is x - E; the zero terms vanish).
func invertFast(m geom.Matrix) (geom.Matrix, bool) {
	if m.A == 1 && m.B == 0 && m.C == 0 && m.D == 1 && finite(m.E) && finite(m.F) {
		return geom.Matrix{A: 1, D: 1, E: -m.E, F: -m.F}, true
	}
	return m.Invert()
}

// applyInv maps p through an inverse from invertFast.
func applyInv(inv geom.Matrix, p geom.Point) geom.Point {
	if inv.A == 1 && inv.B == 0 && inv.C == 0 && inv.D == 1 {
		return geom.Point{X: p.X + inv.E, Y: p.Y + inv.F}
	}
	return inv.Apply(p)
}

// hitBoxIndexed is hitBox through the index.
func (t *Tree) hitBoxIndexed(x, y float64) (*Box, geom.Point, *dom.Node) {
	h := t.hitIndexFor()
	gen := 0
	if !h.invValid || h.invScrollGen != t.scrollGen || h.invSX != t.scrollX || h.invSY != t.scrollY {
		gen = t.queryGen()
		for gi := range h.groups {
			h.invs[gi], h.oks[gi] = invertFast(h.groups[gi].sp.worldMatrix(gen))
		}
		h.invValid = true
		h.invScrollGen, h.invSX, h.invSY = t.scrollGen, t.scrollX, t.scrollY
	}
	pt := geom.Pt(x, y)
	lists := h.lists[:0]
	for gi := range h.groups {
		if !h.oks[gi] {
			continue // the scan skips each of its items
		}
		lp := applyInv(h.invs[gi], pt)
		h.lps[gi] = lp
		lists = h.groups[gi].candidates(lists, int32(gi), lp)
	}
	h.lists = lists
	// Paint order, topmost first: the lists (each in paint order;
	// groups interleave in the display list) are merged from their ends
	// through a max-heap of their last items, until an item is hit.
	hp := h.heap[:0]
	for i := range lists {
		hp = append(hp, int32(i))
	}
	h.heap = hp
	for k := len(hp)/2 - 1; k >= 0; k-- {
		h.down(k)
	}
	items := t.dl.items
	for len(h.heap) > 0 {
		li := h.heap[0]
		l := &h.lists[li]
		idx := l.ents[len(l.ents)-1]
		if b, local, inner, ok := t.hitItem(&items[idx], pt, h.lps[l.grp], &gen); ok {
			return b, local, inner
		}
		l.ents = l.ents[:len(l.ents)-1]
		if len(l.ents) == 0 {
			n := len(h.heap) - 1
			h.heap[0] = h.heap[n]
			h.heap = h.heap[:n]
		}
		h.down(0)
	}
	return nil, geom.Point{}, nil
}

// hitItem tests display item it (hit-testable, with a box) at document
// point pt, lp being pt in the item's local coordinates.
func (t *Tree) hitItem(it *ditem, pt, lp geom.Point, gen *int) (*Box, geom.Point, *dom.Node, bool) {
	if !rectContains(it.rect, lp) {
		return nil, geom.Point{}, nil, false
	}
	b := it.box
	if it.kind == dText {
		cs := it.fr.style
		if cs == nil || cs.Visibility != css.VisibilityVisible || cs.PointerEvents == css.PointerEventsNone {
			return nil, geom.Point{}, nil, false
		}
	} else if !hittable(b) {
		return nil, geom.Point{}, nil, false
	}
	if t.doc.MayHaveInert() {
		// inert nodes (behind a modal dialog, inert attribute) are not
		// hit, as with pointer-events: none (HTML §6.3)
		if n := nodeOf(b); n != nil && n.Inert() {
			return nil, geom.Point{}, nil, false
		}
	}
	if it.kind == dBox || it.kind == dReplaced {
		radii := borderRadii(b.Style, b.W, b.H)
		if !radii.IsZero() && !inRoundRect(it.rect, radii, lp) {
			return nil, geom.Point{}, nil, false
		}
	}
	if it.clip != nil {
		if *gen == 0 {
			*gen = t.queryGen()
		}
		if !t.inClipChain(it.clip, pt, *gen) {
			return nil, geom.Point{}, nil, false
		}
	}
	local := geom.Pt(lp.X-b.ax, lp.Y-b.ay)
	if it.kind == dReplaced && b.repl != nil && b.repl.kind == replSVG && SVGHitTest != nil && b.Node != nil {
		g := makeGeom(b.Style, borderRect(b), b.border, b.padding)
		if n := t.svgHitTest(b.Node, g.content, lp); n != nil {
			return b, local, n, true
		}
	}
	if ib := blockInInlineAt(b, local); ib != nil {
		return ib, geom.Pt(lp.X-ib.ax, lp.Y-ib.ay), nil, true
	}
	return b, local, nil, true
}
