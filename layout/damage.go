package layout

import (
	"cmp"
	"math"
	"slices"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
)

// Damage tracking for embedders that paint frames directly (when the
// display list cannot be split into cached layers, see bands.go).
//
// ViewItems summarises every display item that may paint inside the
// viewport, in paint order and with the hash of its effect groups, as
// BandItemsFor does for a band of the scrolling layer. Two summaries of
// the same view (same viewport scroll offset) are compared with
// DiffBandItems: repainting the rectangles of the items that differ
// gives the pixels of a full repaint, except for what the hashes do not
// cover (ViewVolatile: canvas bitmaps, frame documents, form control
// state, inline SVG; image pixels the embedder changed; the selection).
// Painting a region clipped is pixel-identical to painting the whole
// view, except inside effect groups whose filters read pixels around
// them (blur, drop-shadow): their rectangles are reported as fragile,
// and a region touching one must be repainted whole.

// DisplayGen identifies the state of the display list items: it changes
// with every rebuild or in-place update (RestylePaint). Element scroll
// offsets and the viewport scroll offset are not part of it.
func (t *Tree) DisplayGen() int {
	if t == nil || t.dlLazy || t.dl == nil {
		return 0 // to be built: unknown
	}
	return t.dl.gen
}

// ViewportGen is DisplayGen for the viewport layer's items: it stays the
// same across in-place patches of the display list (RestylePaint) that
// touch only scrolling-layer items (an offscreen CSS animation), and
// changes with every other new generation. 0 means unknown.
func (t *Tree) ViewportGen() int {
	if t == nil || t.dlLazy || t.dl == nil {
		return 0
	}
	return t.dl.vpGen
}

// ViewItems returns the items of the display list (both layers) that may
// paint inside document rectangle view at the tree's current scroll
// offsets, and the document rectangles of the groups with region-reading
// filters (fragile). ok is false when there is no display list. The
// summaries of two viewport scroll offsets compare like those of one:
// items that move with the viewport (fixed and viewport-sticky content,
// the viewport scrollbars, fixed backgrounds) differ, the others match.
func (t *Tree) ViewItems(view geom.Rect) (items []BandItem, fragile []geom.Rect, ok bool) {
	if t == nil || t.displayList() == nil || !finiteRect(view) {
		return nil, nil, false
	}
	return t.viewItems(view, 0, nil, 0)
}

// ViewportItems is ViewItems for the viewport layer only (the items
// PaintViewportLayer paints; valid when ScrollLayerSplitIn holds). An
// embedder that keeps the frame it composited from cached bands and the
// viewport layer repaints, at the same scroll offset, only the viewport
// items that changed (with the bands' own damage) instead of the whole
// viewport layer. ok is false when the display list cannot be split.
func (t *Tree) ViewportItems(view geom.Rect) (items []BandItem, fragile []geom.Rect, ok bool) {
	if t == nil || t.displayList() == nil || !finiteRect(view) {
		return nil, nil, false
	}
	k, ok := t.layerSplit()
	if !ok {
		return nil, nil, false
	}
	// effect groups hold the items of one layer only (computeSplit,
	// hoistSplit): the scrolling layer's items, groups included, are
	// skipped
	if vp := t.split.vp; vp != nil {
		return t.viewItems(view, t.split.first, vp, 1)
	}
	return t.viewItems(view, k, nil, 1)
}

// GeometryGen changes whenever what the display items cover may have
// moved or changed shape: a new display list, or an in-place update
// (RestylePaint) that changed transforms or clips. Updates that only
// change colours, opacity, filters or shadows keep it (box geometry,
// queries like BorderBox and the item rectangles stay valid). Scroll
// offsets are not part of it. 0 means unknown.
func (t *Tree) GeometryGen() int {
	if t == nil || t.dlLazy || t.dl == nil {
		return 0
	}
	return t.dl.geoGen
}

// viewMemo keeps the candidates of the last viewItems pass of a kind
// (slot: ViewItems, ViewportItems): the items that may paint inside its
// view, in paint order, with their ink and the hash of the item alone,
// and every effect group boundary. A pass over the same display list,
// geometry, scroll offsets and view looks again only at the items
// patched in place since (RestylePaint, displayList.patchLog); the
// hashes of the open groups are mixed into the item hashes on every pass
// (a patched group changes the hashes of its items). Spiegel-like pages
// (an inner scroller, so the whole page is the viewport layer, and an
// offscreen animation patching the list every frame) then cost a pass
// over the visible items instead of a transform per item of the page.
type viewMemo struct {
	dl        *displayList
	gen       int // dl.gen of cand
	logLen    int // len(dl.patchLog) at gen
	scrollGen uint64
	sx, sy    float64
	view      geom.Rect
	from      int
	only      []bool
	hasOnly   bool
	cand      []viewCand
}

// viewCand is a viewMemo candidate: a group boundary (dPush with the
// hash of the group alone, dPop) or an item painting inside the view.
type viewCand struct {
	idx  int32
	ih   uint64
	ink  geom.Rect
	ink2 geom.Rect // the viewport scrollbars: the bottom strip (ink: the right one)
}

// maxMemoPatches bounds the patched items a viewMemo is brought up to
// date with (more: the pass starts from scratch).
const maxMemoPatches = 512

// usable reports whether m describes the items of dl for view at the
// tree's current scroll state, up to the patches logged since m.gen.
func (m *viewMemo) usable(t *Tree, dl *displayList, view geom.Rect, from int, only []bool) bool {
	if m == nil || m.dl != dl || m.gen < dl.logBase || m.gen > dl.gen || dl.geoGen > m.gen || m.logLen > len(dl.patchLog) ||
		m.scrollGen != t.scrollGen || m.sx != t.scrollX || m.sy != t.scrollY || m.view != view || m.from != from ||
		m.hasOnly != (only != nil) || len(m.only) != len(only) {
		return false
	}
	for i, v := range only {
		if m.only[i] != v {
			return false
		}
	}
	return true
}

// update brings m up to date with the items patched since m.gen; false
// when there are too many (start from scratch).
func (m *viewMemo) update(t *Tree, view geom.Rect, ih *hasher) bool {
	dl := t.dl
	if m.gen == dl.gen {
		return true
	}
	log := dl.patchLog[m.logLen:]
	if len(log) > maxMemoPatches {
		return false
	}
	idx := append([]int32(nil), log...)
	slices.Sort(idx)
	idx = slices.Compact(idx)
	gen := t.nextGen()
	clipMemo := t.clipMemoMap()
	for _, i := range idx {
		if int(i) < m.from || int(i) >= len(dl.items) || m.hasOnly && (int(i) >= len(m.only) || !m.only[i]) {
			continue
		}
		c, in := t.viewCandOf(&dl.items[i], i, view, gen, clipMemo, ih)
		j, found := slices.BinarySearchFunc(m.cand, i, func(c viewCand, i int32) int { return cmp.Compare(c.idx, i) })
		switch {
		case found && in:
			m.cand[j] = c
		case found:
			m.cand = slices.Delete(m.cand, j, j+1)
		case in:
			m.cand = slices.Insert(m.cand, j, c)
		}
	}
	m.gen, m.logLen = dl.gen, len(dl.patchLog)
	return true
}

// viewCandOf returns the candidate for item i (it) in view; false when
// it paints nothing there (or is hit-testing only).
func (t *Tree) viewCandOf(it *ditem, i int32, view geom.Rect, gen int, clipMemo map[*clipNode]clipBound, ih *hasher) (viewCand, bool) {
	switch it.kind {
	case dHit:
		return viewCand{}, false
	case dPop:
		return viewCand{idx: i}, true
	case dPush:
		ih.reset()
		t.hashItem(ih, it, gen)
		var ink geom.Rect
		if itemBackdrop(it) {
			d := xformRect(it.sp.worldMatrix(gen), it.rect)
			if !finiteRect(d) {
				ink = everything
			} else if rectsIntersect(d, view) {
				ink = d
				if cb, ok := clipDocBounds(it.clip, gen, clipMemo); ok {
					ink = ink.Intersect(cb)
				}
			}
		}
		return viewCand{idx: i, ih: ih.Sum64(), ink: ink}, true
	}
	ink, ink2 := everything, geom.Rect{}
	if it.kind == dScrollbars && it.box == nil {
		// the viewport scrollbars paint along the right and bottom edges
		// only (paintViewportScrollbars): two strips, so that a frame
		// shifted for a scroll repaints those instead of the viewport
		wm := it.sp.worldMatrix(gen)
		sw := math.Max(t.vsb, scrollbarW) + 4
		ink = xformRect(wm, geom.Rect{Min: geom.Pt(t.vp.W-sw, -4), Max: geom.Pt(t.vp.W+4, t.vp.H+4)})
		ink2 = xformRect(wm, geom.Rect{Min: geom.Pt(-4, t.vp.H-scrollbarW-4), Max: geom.Pt(t.vp.W+4, t.vp.H+4)})
		if !finiteRect(ink) || !finiteRect(ink2) {
			ink, ink2 = everything, geom.Rect{}
		}
	} else if it.kind != dCanvas {
		wm := it.sp.worldMatrix(gen)
		// (the view test first: most items of a long page are outside)
		r := it.rect
		m := inkMargin(it) + BandMargin
		d := xformRect(wm, geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)})
		if finiteRect(d) && !rectsIntersect(d, view) {
			return viewCand{}, false
		}
		ink = docInk(it, wm)
		if cb, ok := clipDocBounds(it.clip, gen, clipMemo); ok {
			if ink = ink.Intersect(cb); ink.Empty() {
				return viewCand{}, false
			}
		}
	}
	ih.reset()
	t.hashItem(ih, it, gen)
	if itemFixedBackground(it) {
		// a fixed background paints relative to the viewport: summaries
		// at two scroll offsets must differ (an embedder shifting the
		// previous frame repaints what changed between them)
		writeF(ih, t.scrollX)
		writeF(ih, t.scrollY)
	}
	if it.kind == dScrollbars && it.box == nil {
		// the viewport scrollbars paint from the document size and
		// scroll offset (the band hashes never cover them: the tile
		// cache paints the viewport layer every frame)
		for _, v := range [...]float64{t.docW, t.docH, t.scrollX, t.scrollY, t.vsb, t.vp.W, t.vp.H} {
			writeF(ih, v)
		}
		if t.Root != nil {
			ih.wu(t.styleHash(t.Root.Style))
		}
		t.hashParts(ih, t.vsbp)                // custom scrollbars (webkitscrollbar.go)
		for _, tk := range t.ViewportTicks() { // find match marks (find.go)
			writeF(ih, tk.Y)
			if tk.Active {
				ih.wu(1)
			}
		}
	}
	return viewCand{idx: i, ih: ih.Sum64(), ink: ink, ink2: ink2}, true
}

// itemFixedBackground reports items painting a background-attachment:
// fixed background.
func itemFixedBackground(it *ditem) bool {
	switch it.kind {
	case dCanvas:
		return fixedBackground(it.bgBox())
	case dBox, dInlineBox:
		return fixedBackground(it.box)
	}
	return false
}

// viewItems summarises the items from index from on that may paint inside
// view, skipping those not marked in only when it is not nil (whole
// effect groups: an item's hash covers the groups around it). slot
// selects the memo (viewMemo).
func (t *Tree) viewItems(view geom.Rect, from int, only []bool, slot int) (items []BandItem, fragile []geom.Rect, ok bool) {
	dl := t.dl
	from = max(from, 0)
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var ih hasher
	m := t.vmemo[slot]
	if !m.usable(t, dl, view, from, only) || !m.update(t, view, &ih) {
		if m == nil {
			m = &viewMemo{}
			t.vmemo[slot] = m
		}
		cand := m.cand[:0]
		if cand == nil && t.env != nil {
			// a new tree's first pass: as many candidates as the last tree's
			// (growing from nil allocated about twice the final size)
			if n := t.env.cands[slot]; n > 0 {
				cand = make([]viewCand, 0, n+n/8+8)
			}
		}
		gen := t.nextGen()
		clipMemo := t.clipMemoMap()
		list := dl.items
		for i := from; i < len(list); i++ {
			if only != nil && (i >= len(only) || !only[i]) {
				continue
			}
			if c, ok := t.viewCandOf(&list[i], int32(i), view, gen, clipMemo, &ih); ok {
				cand = append(cand, c)
			}
		}
		if t.env != nil {
			t.env.cands[slot] = len(cand)
		}
		*m = viewMemo{dl: dl, gen: dl.gen, logLen: len(dl.patchLog), scrollGen: t.scrollGen, sx: t.scrollX, sy: t.scrollY,
			view: view, from: from, only: append(m.only[:0], only...), hasOnly: only != nil, cand: cand}
	}
	comb := func(a, b uint64) uint64 {
		ih.reset()
		ih.wu(a)
		ih.wu(b)
		return ih.Sum64()
	}
	stack := []uint64{0}
	blur := 0 // open groups with blur / drop-shadow filters
	var blurStack []bool
	list := dl.items
	// backdrop-filter groups (backdrop.go) read what is painted under
	// their border box: an item drawn there damages the whole box
	var backdrops []geom.Rect
	bdGen := 0
	for _, c := range m.cand {
		if it := &list[c.idx]; itemBackdrop(it) {
			if bdGen == 0 {
				bdGen = t.nextGen()
			}
			if r := xformRect(it.sp.worldMatrix(bdGen), it.rect); finiteRect(r) {
				backdrops = append(backdrops, r)
			} else {
				backdrops = append(backdrops, everything)
			}
		}
	}
	items = make([]BandItem, 0, len(m.cand))
	for _, c := range m.cand {
		it := &list[c.idx]
		switch it.kind {
		case dPop:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			if n := len(blurStack); n > 0 {
				if blurStack[n-1] {
					blur--
				}
				blurStack = blurStack[:n-1]
			}
			continue
		case dPush:
			stack = append(stack, comb(stack[len(stack)-1], c.ih))
			b := false
			for _, f := range it.filters {
				if f.Kind == css.FilterBlur || f.Kind == css.FilterDropShadow {
					b = true
				}
			}
			if b {
				blur++
			}
			blurStack = append(blurStack, b)
			if itemBackdrop(it) && !c.ink.Empty() {
				// Emit a summary entry for the backdrop-filter itself so
				// changing its filter damages its border box even when
				// the group paints no inner items (e.g. a table row).
				ink := c.ink
				if blur > 0 {
					fragile = append(fragile, ink)
					ink = everything
				}
				for _, r := range backdrops {
					if rectsIntersect(ink, r) {
						ink = ink.Union(r)
					}
				}
				items = append(items, BandItem{Hash: stack[len(stack)-1] ^ 0xbd, Rect: ink})
			}
			continue
		}
		ink := c.ink
		if blur > 0 {
			// what a blurred group paints spreads beyond its items: any
			// change in it repaints the view
			fragile = append(fragile, ink)
			ink = everything
		}
		for _, r := range backdrops {
			if rectsIntersect(ink, r) {
				ink = ink.Union(r)
			}
		}
		hv := comb(stack[len(stack)-1], c.ih)
		items = append(items, BandItem{Hash: hv, Rect: ink})
		if !c.ink2.Empty() {
			items = append(items, BandItem{Hash: hv ^ 1, Rect: c.ink2})
		}
	}
	return items, fragile, true
}

// ViewVolatile is VolatileItems for every item of the display list (both
// layers) that may paint inside view.
func (t *Tree) ViewVolatile(view geom.Rect) []VolatileRect {
	if t == nil || t.displayList() == nil {
		return nil
	}
	gen := t.nextGen()
	var out []VolatileRect
	for _, i := range t.dl.volatileIdx() {
		it := &t.dl.items[i]
		r := it.rect
		m := inkMargin(it)
		r = it.sp.worldMatrix(gen).TransformRect(geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)})
		if finiteRect(r) && !rectsIntersect(r, view) {
			continue
		}
		out = append(out, VolatileRect{Rect: r, Sig: t.volatileSig(it, gen)})
	}
	return out
}

// ViewportVolatile is ViewVolatile for the viewport layer only (valid
// when ScrollLayerSplitIn holds).
func (t *Tree) ViewportVolatile(view geom.Rect) []VolatileRect {
	if t == nil || t.displayList() == nil {
		return nil
	}
	k, ok := t.layerSplit()
	if !ok {
		return nil
	}
	vp := t.split.vp
	if vp != nil {
		k = t.split.first
	}
	gen := t.nextGen()
	var out []VolatileRect
	for _, j := range t.dl.volatileIdx() {
		i := int(j)
		if i < k || vp != nil && (i >= len(vp) || !vp[i]) {
			continue
		}
		it := &t.dl.items[i]
		r := it.rect
		m := inkMargin(it)
		r = it.sp.worldMatrix(gen).TransformRect(geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)})
		if finiteRect(r) && !rectsIntersect(r, view) {
			continue
		}
		out = append(out, VolatileRect{Rect: r, Sig: t.volatileSig(it, gen)})
	}
	return out
}

// NodeInk returns the union of the document ink rectangles of the display
// items painted for the elements in nodes (their boxes and
// pseudo-element boxes; for the box whose background paints the canvas,
// the canvas), at the current scroll offsets, and the elements that have
// items. Embedders use it to repaint what shows an image whose pixels
// changed (an animated CSS background).
func (t *Tree) NodeInk(nodes map[*dom.Node]bool) (u geom.Rect, found map[*dom.Node]bool) {
	if t == nil || len(nodes) == 0 || t.displayList() == nil {
		return geom.Rect{}, nil
	}
	gen := t.nextGen()
	clipMemo := map[*clipNode]clipBound{}
	found = map[*dom.Node]bool{}
	for i := range t.dl.items {
		it := &t.dl.items[i]
		b := it.box
		if it.kind == dCanvas {
			b = it.bgBox()
		}
		if b == nil || it.kind == dHit || it.kind == dPop {
			continue
		}
		n := b.Node
		if n == nil && b.Parent != nil {
			n = b.Parent.Node // as painter.resolveImage
		}
		if n == nil || !nodes[n] {
			continue
		}
		found[n] = true
		r := everything
		if it.kind != dCanvas {
			r = docInk(it, it.sp.worldMatrix(gen))
			if cb, ok := clipDocBounds(it.clip, gen, clipMemo); ok {
				if r = r.Intersect(cb); r.Empty() {
					continue
				}
			}
		}
		if u.Empty() {
			u = r
		} else {
			u = u.Union(r)
		}
	}
	return u, found
}
