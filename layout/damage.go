package layout

import (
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

// ViewItems returns the items of the display list (both layers) that may
// paint inside document rectangle view at the tree's current scroll
// offsets, and the document rectangles of the groups with region-reading
// filters (fragile). ok is false when there is no display list.
func (t *Tree) ViewItems(view geom.Rect) (items []BandItem, fragile []geom.Rect, ok bool) {
	if t == nil || t.displayList() == nil || !finiteRect(view) {
		return nil, nil, false
	}
	gen := t.nextGen()
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var ih hasher
	clipMemo := map[*clipNode]clipBound{}
	stack := []uint64{0}
	blur := 0 // open groups with blur / drop-shadow filters
	var blurStack []bool
	list := t.dl.items
	for i := range list {
		it := &list[i]
		switch it.kind {
		case dHit:
			continue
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
			ih.reset()
			ih.wu(stack[len(stack)-1])
			t.hashItem(&ih, it, gen)
			stack = append(stack, ih.Sum64())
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
			continue
		}
		ink := everything
		if it.kind != dCanvas {
			wm := it.sp.worldMatrix(gen)
			ink = docInk(it, wm)
			if cb, ok := clipDocBounds(it.clip, gen, clipMemo); ok {
				if ink = ink.Intersect(cb); ink.Empty() {
					continue
				}
			}
			r := it.rect
			m := inkMargin(it) + BandMargin
			d := xformRect(wm, geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)})
			if finiteRect(d) && !rectsIntersect(d, view) {
				continue
			}
		}
		if blur > 0 {
			// what a blurred group paints spreads beyond its items: any
			// change in it repaints the view
			fragile = append(fragile, ink)
			ink = everything
		}
		ih.reset()
		ih.wu(stack[len(stack)-1])
		t.hashItem(&ih, it, gen)
		if it.kind == dScrollbars && it.box == nil {
			// the viewport scrollbars paint from the document size and
			// scroll offset (the band hashes never cover them: the tile
			// cache paints the viewport layer every frame)
			for _, v := range [...]float64{t.docW, t.docH, t.scrollX, t.scrollY, t.vsb, t.vp.W, t.vp.H} {
				writeF(&ih, v)
			}
			if t.Root != nil {
				ih.wu(t.styleHash(t.Root.Style))
			}
		}
		items = append(items, BandItem{Hash: ih.Sum64(), Rect: ink})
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
	for i := range t.dl.items {
		it := &t.dl.items[i]
		if !volatileItem(it) {
			continue
		}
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
			b = it.bgBox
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
