package layout

import (
	"encoding/binary"
	"hash/maphash"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/scratch"
	"browser/layout/fc"
)

// Support for tiled paint caches in the embedder.
//
// The display list is split into two layers:
//
//   - the scrolling layer: everything whose painted pixels (in document
//     coordinates) do not depend on the viewport scroll offset;
//   - the viewport layer: position:fixed content, viewport-sticky content,
//     their descendants and the viewport scrollbars, which move with the
//     viewport.
//
// The split is possible when the viewport layer is a suffix of the display
// list that does not start inside an effect group, and when the scrolling
// layer has no viewport-dependent painting (background-attachment: fixed)
// and no layer filters whose result depends on the painted region (blur,
// drop-shadow). Then painting the scrolling layer into document-space bands,
// compositing the bands and painting the viewport layer on top is the same
// as painting everything at once.
//
// BandHashes summarises the scrolling layer per band so that an embedder
// can tell which cached bands are still valid after a relayout or an
// element scroll. The hash covers the geometry and computed style of every
// item; content that painting reads from outside the tree (canvas bitmaps,
// frame documents, form control state, inline SVG) is not covered: it is
// reported by VolatileRects, which the embedder repaints whenever that
// content may have changed (with every new tree, at least). Items clipped
// out of a band do not count for it.

// ScrollLayerSplit reports whether the display list can be painted as a
// scrolling layer plus a viewport layer (PaintScrollLayer,
// PaintViewportLayer) at every scroll offset.
func (t *Tree) ScrollLayerSplit() bool {
	_, ok := t.layerSplit()
	return ok && t.split.vp == nil && !t.split.sBackdrop
}

// ScrollLayerSplitIn is ScrollLayerSplit for the viewport scrolled to show
// document rectangle view (the tree's current scroll offset): viewport
// layer content that is painted below scrolling content (a fixed box
// inside a header that paints over it) can still be painted on top when
// nothing painted after it overlaps it at this scroll offset.
func (t *Tree) ScrollLayerSplitIn(view geom.Rect) bool {
	t.splitWhy = ""
	if _, ok := t.layerSplit(); !ok {
		t.splitWhy = t.split.why
		return false
	}
	if t.split.sBackdrop {
		t.splitWhy = "backdrop-filter"
		return false
	}
	if t.split.vp == nil {
		return true
	}
	if !t.hoistable(view) {
		t.splitWhy = "fixed content overlapped by scrolling content"
		return false
	}
	return true
}

// SplitFailure names why the last ScrollLayerSplitIn call returned false
// ("" if it did not): a blur or drop-shadow filter or a fixed background
// in the scrolling layer, an effect group holding both layers, a
// viewport-layer group that cannot be hoisted, fixed content overlapped
// by scrolling content painted after it. For fallback statistics.
func (t *Tree) SplitFailure() string {
	if t == nil {
		return ""
	}
	return t.splitWhy
}

// PaintScrollLayer paints the scrolling layer of the part of the document
// intersecting dirty (like Paint). Valid only when ScrollLayerSplit(In) is
// true.
func (t *Tree) PaintScrollLayer(c *gfx.Canvas, dirty geom.Rect) {
	if t == nil || c == nil || t.displayList() == nil {
		return
	}
	k, ok := t.layerSplit()
	if !ok {
		return
	}
	t.paintLayer(c, dirty, 0, k, t.split.vp, false)
}

// PaintViewportLayer paints the viewport layer (fixed and viewport-sticky
// content, viewport scrollbars). Valid only when ScrollLayerSplit(In) is
// true.
func (t *Tree) PaintViewportLayer(c *gfx.Canvas, dirty geom.Rect) {
	if t == nil || c == nil || t.displayList() == nil {
		return
	}
	k, ok := t.layerSplit()
	if !ok {
		return
	}
	if t.split.vp != nil {
		k = 0
	}
	t.paintLayer(c, dirty, k, len(t.dl.items), t.split.vp, true)
}

// PaintViewportLayerBar paints the viewport layer without the viewport
// scrollbars (bar false) or the viewport scrollbars alone (bar true).
// The scrollbars are the last item of the display list, painted over
// everything: an embedder that models them (the compositor) composites
// the rest of the layer, then its own bars. Valid only when
// ScrollLayerSplit(In) is true.
func (t *Tree) PaintViewportLayerBar(c *gfx.Canvas, dirty geom.Rect, bar bool) {
	if t == nil || c == nil || t.displayList() == nil {
		return
	}
	k, ok := t.layerSplit()
	if !ok {
		return
	}
	if t.split.vp != nil {
		k = 0
	}
	n := len(t.dl.items)
	if n == 0 || t.dl.items[n-1].kind != dScrollbars || t.dl.items[n-1].box != nil {
		if !bar {
			t.paintLayer(c, dirty, k, n, t.split.vp, true)
		}
		return
	}
	if bar {
		t.paintLayer(c, dirty, n-1, n, t.split.vp, true)
		return
	}
	t.paintLayer(c, dirty, k, n-1, t.split.vp, true)
}

type splitInfo struct {
	gen int
	k   int
	ok  bool
	// vp marks the viewport-layer items when they are interleaved with
	// scrolling-layer items (nil: the items from k on). k is then the
	// number of items and first the index of the first viewport item.
	vp    []bool
	first int
	why   string // why the split failed (SplitFailure)
	// iso memoizes the isolation decisions of filter groups (isolate.go)
	iso map[int]isoInfo
	// vpBackdrop: the viewport layer has backdrop-filter groups
	// (vpbackdrop.go); noBackdrop: paint them without their backdrop
	// (PaintViewportSegment)
	vpBackdrop, noBackdrop bool
	// sBackdrop: the scrolling layer has top-level backdrop-filter
	// groups: only the layers in paint order can paint it (each starts a
	// layer); ScrollLayerSplit(In) is false
	sBackdrop bool
	// plan: the layers in paint order (layers.go), nil until asked for
	plan *layerPlan
	// planAlt: the plans returned before plan, most recent first (an
	// embedder trying the whole scroll range, then smaller ones, finds
	// them memoized)
	planAlt [3]*layerPlan
}

// layerSplit returns the index of the first viewport-layer item (the
// number of items when split.vp marks them).
func (t *Tree) layerSplit() (int, bool) {
	if t == nil || t.displayList() == nil {
		return 0, false
	}
	if t.split.gen == t.dl.gen && t.split.gen != 0 {
		return t.split.k, t.split.ok
	}
	t.split = splitInfo{gen: t.dl.gen}
	k, ok := t.computeSplit()
	t.split.k, t.split.ok = k, ok
	return k, ok
}

// viewportItem reports whether display item it moves with the viewport.
func viewportItem(it *ditem) bool {
	return spViewportDependent(it.sp) || clipViewportDependent(it.clip)
}

func (t *Tree) computeSplit() (int, bool) {
	k, ok := t.computeSplit0()
	if !ok {
		return k, ok
	}
	// a backdrop-filter group reads what is painted below it
	// (backdrop.go): only top-level groups of the viewport layer, painted
	// over the scrolling layer (vpbackdrop.go), and top-level groups of
	// the scrolling layer, each starting a layer of its own in the layers
	// in paint order (layers.go: the two-layer split then declines)
	items := t.dl.items
	vp := t.split.vp
	depth, sdepth := 0, 0
	for i := range items {
		it := &items[i]
		inVP := vp != nil && vp[i] || vp == nil && i >= k
		if it.kind == dPop {
			if inVP {
				depth--
			} else {
				sdepth--
			}
			continue
		}
		if it.kind != dPush {
			continue
		}
		if itemBackdrop(it) {
			switch {
			case inVP && depth == 0:
				t.split.vpBackdrop = true
			case !inVP && sdepth == 0:
				t.split.sBackdrop = true
			default:
				t.split.why = "backdrop-filter"
				t.split.vp = nil
				return 0, false
			}
		}
		if inVP {
			depth++
		} else {
			sdepth++
		}
	}
	return k, true
}

func (t *Tree) computeSplit0() (int, bool) {
	items := t.dl.items
	k := len(items)
	for i := range items {
		it := &items[i]
		if it.kind == dPop {
			continue
		}
		if viewportItem(it) {
			k = i
			break
		}
	}
	if why := t.scrollLayerWhy(items[:k], nil); why != "" {
		t.split.why = why
		return 0, false
	}
	depth := 0
	for i := 0; i < k; i++ {
		switch items[i].kind {
		case dPush:
			depth++
		case dPop:
			depth--
		}
	}
	if depth != 0 {
		return t.hoistSplit(k)
	}
	for i := k; i < len(items); i++ {
		it := &items[i]
		if it.kind == dPop {
			continue
		}
		if !viewportItem(it) {
			return t.hoistSplit(k)
		}
	}
	return k, true
}

// scrollLayerWhy reports why the scrolling-layer items (those not
// marked in vp) cannot be cached in bands ("" if they can): blurs and
// drop-shadows (unless their group paints nothing that can be seen:
// inertFilterGroup) and fixed backgrounds cannot.
func (t *Tree) scrollLayerWhy(items []ditem, vp []bool) string {
	gen := 0
	for i := range items {
		if vp != nil && vp[i] {
			continue
		}
		it := &items[i]
		switch it.kind {
		case dPush:
			for _, f := range it.filters {
				if f.Kind != css.FilterBlur && f.Kind != css.FilterDropShadow || f.Kind == css.FilterBlur && !(f.Amount > 0) {
					continue // (blur(0): mastodon's revealed media)
				}
				if gen == 0 {
					gen = t.nextGen()
				}
				if inertFilterGroup(items, i, gen) {
					break
				}
				if t.isolated(i, gen).iso { // (items is a prefix of the display list)
					break // painted over its whole extent (isolate.go)
				}
				if f.Kind == css.FilterBlur {
					return "blur filter"
				}
				return "drop-shadow filter"
			}
		case dCanvas:
			if fixedBackground(it.bgBox()) {
				return "fixed background"
			}
		case dBox, dInlineBox:
			if fixedBackground(it.box) {
				return "fixed background"
			}
		}
	}
	return ""
}

// inertFilterGroup reports whether the effect group pushed at items[i]
// paints nothing that a band can show, so that its filters cannot make
// band painting differ from a full paint: everything in it is hidden
// (visibility), paints nothing (transparent boxes without a border,
// empty replaced boxes such as a 0x0 inline SVG) or lies, grown by the
// filters' reach, above or left of the document origin (offscreen
// content placed at negative coordinates). Pages keep such groups
// around (a hidden blurred backdrop, an SVG holding filter
// definitions); each one used to turn the tile cache off.
func inertFilterGroup(items []ditem, i int, gen int) bool {
	reach := 0.0
	for _, f := range items[i].filters {
		switch f.Kind {
		case css.FilterBlur:
			reach += 3*math.Abs(f.Amount) + 2
		case css.FilterDropShadow:
			s := f.Shadow
			reach += math.Abs(s.OffsetX) + math.Abs(s.OffsetY) + 1.5*math.Abs(s.Blur) + 2
		}
	}
	if !(reach < 1e6) {
		return false
	}
	var parts [4]geom.Rect
	depth := 0
	for j := i; j < len(items) && j-i < 1<<16; j++ {
		it := &items[j]
		switch it.kind {
		case dPush:
			depth++
			continue
		case dPop:
			if depth--; depth == 0 {
				return true
			}
			continue
		case dHit:
			continue
		}
		if !itemMayPaint(it, &parts) {
			continue
		}
		m := inkMargin(it) + reach
		r := it.rect
		r = geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)}
		r = xformRect(it.sp.worldMatrix(gen), r)
		if !finiteRect(r) || r.Max.X > 0 && r.Max.Y > 0 {
			return false
		}
	}
	return false // (unbalanced or too long)
}

// itemMayPaint reports whether display item it may paint pixels.
func itemMayPaint(it *ditem, parts *[4]geom.Rect) bool {
	b := it.box
	switch it.kind {
	case dText:
		return it.fr.style == nil || it.fr.style.Visibility == css.VisibilityVisible
	case dBox:
		if n, ok := boxInkParts(it, parts); ok && n == 0 {
			return false
		}
	case dScrollbars:
		// (a box's scrollbars: none when it clips without scrolling)
		if b != nil && b.Style != nil {
			hid := func(o css.Overflow) bool { return o == css.OverflowHidden || o == css.OverflowClip }
			if !visible(b) || hid(b.Style.OverflowX) && hid(b.Style.OverflowY) {
				return false
			}
		}
	case dInlineBox, dReplaced, dTableBorders:
		if b != nil && b.Style != nil && !visible(b) {
			return false
		}
		if it.kind == dReplaced && !(it.rect.W() > 0 && it.rect.H() > 0) && b != nil && b.Style != nil &&
			b.Style.OverflowX != css.OverflowVisible && len(b.Style.BoxShadow) == 0 {
			return false // an empty replaced box clipped to its content box
		}
	}
	return true
}

// hoistSplit marks the viewport-layer items of a display list in which
// they are interleaved with scrolling-layer items (split.vp). Every
// effect group must hold items of one layer only, and the viewport
// layer's groups must composite source-over without filters or masks
// (painted later than their place in the list, over content that does
// not overlap them: hoistable).
func (t *Tree) hoistSplit(first int) (int, bool) {
	items := t.dl.items
	vp := make([]bool, len(items))
	var stack []int
	for i := range items {
		it := &items[i]
		switch it.kind {
		case dPop:
			if len(stack) == 0 {
				t.split.why = "unbalanced effect groups"
				return 0, false
			}
			vp[i] = vp[stack[len(stack)-1]]
			stack = stack[:len(stack)-1]
			continue
		case dHit:
			vp[i] = viewportItem(it)
			continue
		}
		v := viewportItem(it)
		if len(stack) > 0 && vp[stack[len(stack)-1]] != v {
			t.split.why = "effect group holding fixed and scrolling content"
			return 0, false
		}
		vp[i] = v
		if it.kind == dPush {
			// (filters and masks act on the group alone: painted later,
			// over content it does not overlap (hoistable, which grows
			// it by the filters' reach), it gives the same pixels; a
			// blend mode mixes it with what lies below)
			if v && gfx.CompositeOp(it.blend) != gfx.SourceOver {
				t.split.why = "fixed content with a blend mode below scrolling content"
				return 0, false
			}
			stack = append(stack, i)
		}
	}
	if len(stack) != 0 {
		t.split.why = "unbalanced effect groups"
		return 0, false
	}
	if why := t.scrollLayerWhy(items, vp); why != "" {
		t.split.why = why
		return 0, false
	}
	t.split.vp, t.split.first = vp, first
	return len(items), true
}

// hoistable reports whether painting the viewport layer over the whole
// scrolling layer gives the pixels of painting the display list in order
// for the viewport showing document rectangle view: no viewport item is
// overlapped there by a scrolling-layer item painted after it.
// hoistRow is the height of the rows of the view hoistable sorts
// scrolling items into (CSS px).
const hoistRow = 32

func (t *Tree) hoistable(view geom.Rect) bool {
	return t.hoistableSwept(view, 0, 0)
}

// HoistRange returns how far (CSS px, up to maxUp and maxDown) the
// viewport may scroll from view with the viewport layer still painted
// over the scrolling layer (ScrollLayerSplitIn true all the way): the
// compositor keeps its frames within it. Coarse: the largest of a few
// fractions of the maxima that pass. Viewport-sticky boxes are not
// modelled (their own range bounds the compositor).
func (t *Tree) HoistRange(view geom.Rect, maxUp, maxDown float64) (up, down float64) {
	if t == nil || t.displayList() == nil {
		return 0, 0
	}
	if _, ok := t.layerSplit(); !ok {
		return 0, 0
	}
	if t.split.vp == nil {
		return maxUp, maxDown
	}
	for _, f := range [...]float64{1, 0.5, 0.25, 0.1} {
		if u, d := maxUp*f, maxDown*f; t.hoistableSwept(view, u, d) {
			return u, d
		}
	}
	return 0, 0
}

// hoistableSwept is hoistable for every viewport offset from view
// scrolled up by up to view scrolled down by down: viewport-layer items
// are swept over that range.
func (t *Tree) hoistableSwept(view geom.Rect, up, down float64) bool {
	items, vp := t.dl.items, t.split.vp
	if len(vp) != len(items) || !finiteRect(view) || !(up >= 0) || !(down >= 0) {
		return false
	}
	swept := func(r geom.Rect) geom.Rect {
		return geom.Rect{Min: geom.Pt(r.Min.X, r.Min.Y-up), Max: geom.Pt(r.Max.X, r.Max.Y+down)}
	}
	view = swept(view)
	gen := t.nextGen()
	reach := filterReach(items, gen) // (blurred and shadowed groups)
	memo := t.clipMemoMap()
	grow := func(it *ditem, r geom.Rect, mx, my float64) (geom.Rect, bool) {
		r = geom.Rect{Min: geom.Pt(r.Min.X-mx, r.Min.Y-my), Max: geom.Pt(r.Max.X+mx, r.Max.Y+my)}
		r = xformRect(it.sp.worldMatrix(gen), r)
		if cb, ok := clipDocBounds(it.clip, gen, memo); ok && finiteRect(r) {
			// (clipped out: an empty rectangle, which overlaps nothing)
			if r = r.Intersect(cb); r.Empty() {
				r = geom.Rect{Min: r.Min, Max: r.Min}
			}
		}
		return r, finiteRect(r)
	}
	// backwards: rows holds the scrolling items after position i, by
	// the rows of hoistRow CSS px of the view they touch
	nrow := int(math.Ceil(view.H()/hoistRow)) + 1
	if nrow > 4096 {
		return false
	}
	rows := make([][]geom.Rect, nrow)
	rowRange := func(r geom.Rect) (int, int) {
		a := int((r.Min.Y - view.Min.Y) / hoistRow)
		b := int((r.Max.Y - view.Min.Y) / hoistRow)
		return max(min(a, nrow-1), 0), max(min(b, nrow-1), 0)
	}
	nrs := 0
	var bbox geom.Rect
	checks := 0
	var parts [4]geom.Rect
	for i := len(items) - 1; i >= t.split.first; i-- {
		it := &items[i]
		if it.kind == dPop || it.kind == dHit || it.kind == dPush && !(vp[i] && itemBackdrop(it)) {
			continue
		}
		// a box that paints only its border (or nothing: transparent
		// overlay containers spanning the viewport) is the border edges
		n, ok := boxInkParts(it, &parts)
		if ok {
			for j := 0; j < n; j++ {
				parts[j] = parts[j].Intersect(it.rect) // (edges of a degenerate box)
			}
		} else if it.kind == dScrollbars && it.box != nil {
			n = scrollbarParts(it, &parts)
		} else {
			parts[0], n = it.rect, 1
		}
		mx, my := hoistMargins(it)
		if reach != nil {
			mx += reach[i]
			my += reach[i]
		}
		for j := 0; j < n; j++ {
			r, ok := grow(it, parts[j], mx, my)
			if !ok {
				return false
			}
			if vp[i] {
				r = swept(r) // (moves with the viewport)
			}
			if !rectsIntersect(r, view) {
				continue
			}
			r = r.Intersect(view)
			a, b := rowRange(r)
			if !vp[i] {
				if nrs += b - a + 1; nrs > 1<<16 {
					return false
				}
				if nrs == b-a+1 {
					bbox = r
				} else {
					bbox = bbox.Union(r)
				}
				for k := a; k <= b; k++ {
					rows[k] = append(rows[k], r)
				}
				continue
			}
			if nrs == 0 || !rectsIntersect(r, bbox) {
				continue
			}
			for k := a; k <= b; k++ {
				for _, s := range rows[k] {
					if checks++; checks > 1<<21 {
						return false
					}
					if rectsIntersect(r, s) {
						return false
					}
				}
			}
		}
	}
	return true
}

// hoistMargins returns how far (CSS px, horizontally and vertically)
// item it may paint outside its rectangle, plus a pixel for antialiased
// edges, for the overlap test of hoistable. It is tighter than
// inkMargin (which bounds painting for culling and band assignment):
// boxes without shadows and replaced content paint inside their
// rectangle; glyphs stay inside the content area vertically (ascent
// plus descent) except for decorations and marks, and overhang it
// horizontally by a fraction of the font size (italics, side
// bearings). A mistake here only changes which of two items touching
// within a pixel or two is painted on top.
func hoistMargins(it *ditem) (mx, my float64) {
	const aa = 1
	b := it.box
	switch it.kind {
	case dBox:
		if b != nil && b.Style != nil && len(b.Style.BoxShadow) == 0 {
			return aa, aa
		}
	case dReplaced:
		if b != nil && (b.repl == nil || b.repl.kind != replRange) {
			return aa, aa
		}
	case dScrollbars:
		if b != nil { // (strips: scrollbarParts)
			return aa, aa
		}
	case dInlineBox:
		// (background and border of the fragment; its text is dText)
		if b != nil && b.Style != nil && len(b.Style.BoxShadow) == 0 {
			return aa, aa
		}
	case dText:
		cs := it.fr.style
		if cs == nil && b != nil {
			cs = b.Style
		}
		f := it.fr.font
		if cs == nil || f == nil || !(f.size >= 0) {
			break
		}
		m := inkMargin(it) - f.size // shadows, stroke (computeInkMargin)
		mx = m + 0.25*f.size + aa
		my = m + aa
		for _, d := range it.fr.decos {
			// an underline may reach below the descent
			if d.font != nil {
				my = math.Max(my, m+math.Abs(d.offset)+2*d.thickness+aa)
			}
		}
		if hasEmphasis(cs) {
			my = math.Max(my, m+0.75*f.size+aa) // emphasis marks (emphasis.go)
		}
		if mx < 1e6 && my < 1e6 {
			return mx, my
		}
	}
	m := inkMargin(it) + 2
	return m, m
}

// scrollbarParts returns the parts of a box's scrollbar item that can
// paint (local CSS px): strips along the right and bottom edges of its
// border box, as wide as the widest scrollbar plus the border.
func scrollbarParts(it *ditem, parts *[4]geom.Rect) int {
	r := it.rect
	w := scrollbarW + 2.0
	showX, showY := true, true
	if b := it.box; b != nil {
		w = math.Max(w, math.Max(b.sbW(), b.sbH())+2) + math.Max(b.border.Right, b.border.Bottom)
		if cs := b.Style; cs != nil && b.sbW() == 0 && b.sbH() == 0 {
			// overlay bars: shown as paintScrollbars shows them
			if cs.ScrollbarWidth == css.ScrollbarWidthNone || hiddenCustomSB(b) {
				return 0
			}
			cw, ch := b.clientSize()
			sw, sh := math.Max(b.scrollW(), cw), math.Max(b.scrollH(), ch)
			showY = cs.OverflowY == css.OverflowScroll || cs.OverflowY == css.OverflowAuto && sh > ch+0.5
			showX = cs.OverflowX == css.OverflowScroll || cs.OverflowX == css.OverflowAuto && sw > cw+0.5
		}
	}
	if !(w < r.W()/2) || !(w < r.H()/2) {
		if !showX && !showY {
			return 0
		}
		parts[0] = r
		return 1
	}
	n := 0
	if showY {
		parts[n] = geom.Rect{Min: geom.Pt(r.Max.X-w, r.Min.Y), Max: r.Max}
		n++
	}
	if showX {
		parts[n] = geom.Rect{Min: geom.Pt(r.Min.X, r.Max.Y-w), Max: r.Max}
		n++
	}
	return n
}

// boxInkParts reports the parts of box item it that can paint (local
// CSS px) when its decorations are at most a border: none for a box that
// paints nothing (transparent overlay and portal containers that span
// the viewport), the border edges (as wide as the corner radii) for a
// box with a border only. ok false: the whole rectangle may paint. Box
// shadows, themed controls, table parts, column rules and border images
// are not modelled.
func boxInkParts(it *ditem, parts *[4]geom.Rect) (int, bool) {
	b := it.box
	if it.kind != dBox || b == nil || b.Style == nil {
		return 0, false
	}
	cs := b.Style
	if !visible(b) {
		return 0, true
	}
	switch b.kind {
	case kindCol, kindColGroup, kindRow, kindRowGroup, kindTableWrapper, kindCell, kindTable:
		return 0, false
	}
	if cs.Appearance != css.AppearanceNone || len(cs.BoxShadow) > 0 || cs.BorderImageSource != nil || (b.mc() != nil && len(b.mc().rules) > 0) {
		return 0, false
	}
	if it.opacity != -1 { // (-1: the canvas paints this background)
		if cs.BackgroundColor.A != 0 {
			return 0, false
		}
		for _, im := range cs.BackgroundImage {
			if im != nil {
				return 0, false
			}
		}
	}
	r := it.rect
	cr := borderRadii(cs, r.W(), r.H())
	rad := 0.0
	for _, q := range cr {
		rad = math.Max(rad, math.Max(q.X, q.Y))
	}
	side := func(w float64, st css.BorderStyle, c css.Color) float64 {
		if !(w > 0) || st == css.BorderStyleNone || st == css.BorderStyleHidden || c.A == 0 {
			return 0
		}
		return math.Max(w, rad)
	}
	bw := b.border
	n := 0
	if w := side(bw.Top, cs.BorderTopStyle, cs.BorderTopColor); w > 0 {
		parts[n] = geom.Rect{Min: r.Min, Max: geom.Pt(r.Max.X, r.Min.Y+w)}
		n++
	}
	if w := side(bw.Bottom, cs.BorderBottomStyle, cs.BorderBottomColor); w > 0 {
		parts[n] = geom.Rect{Min: geom.Pt(r.Min.X, r.Max.Y-w), Max: r.Max}
		n++
	}
	if w := side(bw.Left, cs.BorderLeftStyle, cs.BorderLeftColor); w > 0 {
		parts[n] = geom.Rect{Min: r.Min, Max: geom.Pt(r.Min.X+w, r.Max.Y)}
		n++
	}
	if w := side(bw.Right, cs.BorderRightStyle, cs.BorderRightColor); w > 0 {
		parts[n] = geom.Rect{Min: geom.Pt(r.Max.X-w, r.Min.Y), Max: r.Max}
		n++
	}
	// (a side's rounded corners lie in the corner squares, inside its
	// strip as wide as the largest radius)
	return n, true
}

func fixedBackground(b *Box) bool {
	if b == nil || b.Style == nil {
		return false
	}
	for _, a := range b.Style.BackgroundAttachment {
		if a == css.BackgroundAttachmentFixed {
			return true
		}
	}
	return false
}

// spViewportDependent reports whether the world matrix of sp depends on
// the viewport scroll offset.
func spViewportDependent(sp *spatial) bool {
	for s, n := sp, 0; s != nil && n < 10000; s, n = s.parent, n+1 {
		switch s.kind {
		case spFixed, spFixedX, spFixedY:
			return true
		case spSticky:
			if stickyScroller(s.box) == nil {
				return true
			}
		}
	}
	return false
}

func clipViewportDependent(c *clipNode) bool {
	for x, n := c, 0; x != nil && n < 10000; x, n = x.parent, n+1 {
		if spViewportDependent(x.sp) {
			return true
		}
	}
	return false
}

// stickyScroller returns the scroll container a sticky box sticks in (nil:
// the viewport), as in stickyOffset.
func stickyScroller(b *Box) *Box {
	if b == nil {
		return nil
	}
	for p := b.Parent; p != nil; p = p.Parent {
		if p.isScrollContainer() && p.Parent != nil {
			return p
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// band hashes

// BandMargin is how far (CSS px) beyond its band an item may be and still
// be painted into it: PaintScrollLayer for band i must be called with the
// band rectangle grown by BandMargin vertically so that painting and
// hashing agree on which items touch a band.
const BandMargin = 64

// BandHashes returns one hash per band of the scrolling layer; band i
// covers document y in [i*bandHeight, (i+1)*bandHeight). An item belongs to
// every band its ink rectangle (grown by BandMargin) intersects. Bands
// beyond the document get no entry. Returns nil when ScrollLayerSplit is
// false.
func (t *Tree) BandHashes(bandHeight float64) []uint64 {
	if _, ok := t.layerSplit(); !ok || !(bandHeight >= 1) {
		return nil
	}
	_, dh := t.DocumentSize()
	n := int(math.Ceil(math.Max(dh, t.vp.H)/bandHeight)) + 1
	if n > 1<<16 {
		n = 1 << 16
	}
	bands := make([]int, n)
	for i := range bands {
		bands[i] = i
	}
	return t.BandHashesFor(bandHeight, bands)
}

// BandHashesFor is BandHashes for the listed bands only (out[i] is the
// hash of band bands[i]); items outside them are not hashed, so the cost
// is proportional to the content of those bands. Returns nil when
// ScrollLayerSplit is false.
func (t *Tree) BandHashesFor(bandHeight float64, bands []int) []uint64 {
	return t.bandScan(bandHeight, bands, nil)
}

// BandItem is a scrolling-layer item touching a band: its hash (what the
// band hash sums) and a document rectangle containing its ink (its box
// grown by its ink margin, bounded by its clip chain; everything for the
// canvas background).
type BandItem struct {
	Hash uint64
	Rect geom.Rect
}

// BandItemsFor is BandHashesFor that also returns the items of each band
// in paint order. An embedder that kept the items a cached band was
// painted with can repaint only what changed: items present in one list
// but not matched, in order, in the other (DiffBandItems).
func (t *Tree) BandItemsFor(bandHeight float64, bands []int) ([]uint64, [][]BandItem) {
	items := make([][]BandItem, len(bands))
	hs := t.bandScan(bandHeight, bands, items)
	if hs == nil {
		return nil, nil
	}
	return hs, items
}

// bandScan hashes the listed bands, appending their items to items (when
// non-nil).
func (t *Tree) bandScan(bandHeight float64, bands []int, bandItems [][]BandItem) []uint64 {
	return t.bandScanSel(bandHeight, bands, bandItems, nil)
}

// bandScanSel is bandScan for the items marked in sel (a layer of the
// paint order plan, layers.go; nil: the scrolling layer).
func (t *Tree) bandScanSel(bandHeight float64, bands []int, bandItems [][]BandItem, sel []bool) []uint64 {
	k, ok := t.layerSplit()
	if !ok || !(bandHeight >= 1) {
		return nil
	}
	gen := t.nextGen()
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	hs := make([]hasher, len(bands))
	slot := make(map[int][]int, len(bands))
	minB, maxB := math.MaxInt, math.MinInt
	for i, b := range bands {
		hs[i].reset()
		slot[b] = append(slot[b], i)
		minB, maxB = min(minB, b), max(maxB, b)
	}
	if len(bands) == 0 {
		return nil
	}
	var ih hasher
	clipMemo := t.clipMemoMap()
	// effect stack: hash of the open groups
	stack := []uint64{0}
	items := t.dl.items[:k]
	vp := t.split.vp
	if sel != nil {
		items, vp = t.dl.items[:min(len(sel), len(t.dl.items))], nil
	}
	for i := 0; i < len(items); i++ {
		it := &items[i]
		if vp != nil && vp[i] || sel != nil && !sel[i] {
			continue
		}
		switch it.kind {
		case dHit:
			continue
		case dPop:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			continue
		case dPush:
			if spreads(it) {
				if end, ok := t.bandScanIsolated(items, i, gen, stack[len(stack)-1], bandHeight, minB, maxB, slot, hs, bandItems, clipMemo); ok {
					i = end
					continue
				}
			}
			ih.reset()
			ih.wu(stack[len(stack)-1])
			t.hashItem(&ih, it, gen)
			stack = append(stack, ih.Sum64())
			continue
		}
		lo, hi := minB, maxB
		ink := everything
		if it.kind != dCanvas {
			r := it.rect
			m := inkMargin(it) + BandMargin
			wm := it.sp.worldMatrix(gen)
			r = geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)}
			d := xformRect(wm, r)
			cb, clipped := clipDocBounds(it.clip, gen, clipMemo)
			clipped = clipped && finiteRect(d)
			if clipped {
				// an item clipped out of a band paints nothing there (a
				// running animation in a hidden carousel slide must not
				// invalidate the bands its unclipped box spans)
				if !rectsIntersect(d, cb) {
					continue
				}
				d = d.Intersect(cb)
			}
			if finiteRect(d) {
				lo = max(lo, int(math.Max(math.Floor(d.Min.Y/bandHeight), -1<<40)))
				hi = min(hi, int(math.Min(math.Floor(d.Max.Y/bandHeight), 1<<40)))
			}
			if lo > hi {
				continue // (before the ink: most items are in no listed band)
			}
			if bandItems != nil {
				ink = docInk(it, wm)
				if clipped {
					if ink = ink.Intersect(cb); ink.Empty() {
						ink = geom.Rect{Min: ink.Min, Max: ink.Min}
					}
				}
			}
		}
		if lo > hi {
			continue
		}
		var v uint64
		hashed := false
		visit := func(b int) {
			for _, si := range slot[b] {
				if !hashed {
					ih.reset()
					ih.wu(stack[len(stack)-1])
					t.hashItem(&ih, it, gen)
					v, hashed = ih.Sum64(), true
				}
				hs[si].wu(v)
				if bandItems != nil {
					bandItems[si] = append(bandItems[si], BandItem{Hash: v, Rect: ink})
				}
			}
		}
		if hi-lo < 2*len(bands) {
			for b := lo; b <= hi; b++ {
				visit(b)
			}
		} else {
			for b := range slot {
				if b >= lo && b <= hi {
					visit(b)
				}
			}
		}
	}
	out := make([]uint64, len(bands))
	for i := range hs {
		out[i] = hs[i].Sum64()
	}
	return out
}

// bandScanIsolated hashes isolated filter group items[i] (isolate.go)
// as one item covering its whole extent: a change anywhere in it
// changes the filtered pixels of all of it. It returns the index of the
// group's dPop; ok false: the group is not isolated (scan its items).
func (t *Tree) bandScanIsolated(items []ditem, i, gen int, parent uint64, bandHeight float64, minB, maxB int,
	slot map[int][]int, hs []hasher, bandItems [][]BandItem, clipMemo map[*clipNode]clipBound) (int, bool) {
	info := t.isolated(i, gen)
	if !info.iso || info.end <= i || info.end >= len(items) {
		return 0, false
	}
	ext, end, ok := isoExtent(items, i, gen, clipMemo)
	if !ok || end != info.end {
		return 0, false
	}
	if ext.Empty() {
		return end, true // paints nothing
	}
	m := float64(BandMargin)
	d := geom.Rect{Min: geom.Pt(ext.Min.X-m, ext.Min.Y-m), Max: geom.Pt(ext.Max.X+m, ext.Max.Y+m)}
	lo := max(minB, int(math.Max(math.Floor(d.Min.Y/bandHeight), -1<<40)))
	hi := min(maxB, int(math.Min(math.Floor(d.Max.Y/bandHeight), 1<<40)))
	if lo > hi {
		return end, true
	}
	var v uint64
	hashed := false
	visit := func(b int) {
		for _, si := range slot[b] {
			if !hashed {
				var h, ih hasher
				h.reset()
				h.wu(parent)
				for j := i; j <= end; j++ {
					if items[j].kind == dHit {
						continue
					}
					ih.reset()
					t.hashItem(&ih, &items[j], gen)
					h.wu(ih.Sum64())
				}
				v, hashed = h.Sum64(), true
			}
			hs[si].wu(v)
			if bandItems != nil {
				bandItems[si] = append(bandItems[si], BandItem{Hash: v, Rect: ext})
			}
		}
	}
	if hi-lo < 2*len(slot) {
		for b := lo; b <= hi; b++ {
			visit(b)
		}
	} else {
		for b := range slot {
			if b >= lo && b <= hi {
				visit(b)
			}
		}
	}
	return end, true
}

// docInk returns a conservative document bounding box of what item it
// paints, as painter.itemInk (everything when there is no usable bound).
func docInk(it *ditem, wm geom.Matrix) geom.Rect {
	r := it.rect
	m := inkMargin(it) + 4
	switch it.kind {
	case dReplaced:
		if b := it.box; b != nil && b.repl != nil && b.repl.kind == replVideo {
			return everything // the poster is not clipped to the box (object-fit)
		}
	case dTableBorders:
		if b := it.box; b != nil && b.tableRes() != nil {
			w := 0.0
			for _, s := range b.tableRes().res.Borders {
				w = math.Max(w, s.Width)
			}
			m += w
		}
	}
	if !(m < 1e6) {
		return everything
	}
	d := xformRect(wm, geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)})
	if !finiteRect(d) || !(d.W() < 1e7) || !(d.H() < 1e7) {
		return everything
	}
	return d
}

var everything = geom.Rect{Min: geom.Pt(-1e9, -1e9), Max: geom.Pt(1e9, 1e9)}

// maxDiffCells bounds the work of DiffBandItems' longest common
// subsequence (the part of the lists between their common prefix and
// suffix).
const maxDiffCells = 1 << 18

// DiffBandItems returns rectangles covering every pixel whose painting
// differs between two item lists of a band: the rectangles of the items
// not matched in a longest common subsequence of the two lists (by hash,
// in paint order). ok is false when the lists are too different to
// compare cheaply (repaint the whole band).
func DiffBandItems(old, cur []BandItem) (rects []geom.Rect, ok bool) {
	p := 0
	for p < len(old) && p < len(cur) && old[p].Hash == cur[p].Hash {
		p++
	}
	so, sc := len(old), len(cur)
	for so > p && sc > p && old[so-1].Hash == cur[sc-1].Hash {
		so--
		sc--
	}
	a, b := old[p:so], cur[p:sc]
	if len(a) == 0 {
		for _, it := range b {
			rects = append(rects, it.Rect)
		}
		return rects, true
	}
	if len(b) == 0 {
		for _, it := range a {
			rects = append(rects, it.Rect)
		}
		return rects, true
	}
	if (len(a)+1)*(len(b)+1) > maxDiffCells {
		return nil, false
	}
	// LCS lengths of suffixes: l[i][j] for a[i:], b[j:]
	w := len(b) + 1
	l := lcsPool.Get((len(a) + 1) * w)
	defer lcsPool.Put(l)
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i].Hash == b[j].Hash {
				l[i*w+j] = l[(i+1)*w+j+1] + 1
			} else {
				l[i*w+j] = max(l[(i+1)*w+j], l[i*w+j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i].Hash == b[j].Hash:
			i++
			j++
		case l[(i+1)*w+j] >= l[i*w+j+1]:
			rects = append(rects, a[i].Rect)
			i++
		default:
			rects = append(rects, b[j].Rect)
			j++
		}
	}
	for ; i < len(a); i++ {
		rects = append(rects, a[i].Rect)
	}
	for ; j < len(b); j++ {
		rects = append(rects, b[j].Rect)
	}
	return rects, true
}

// lcsPool holds DiffBandItems' LCS tables (up to maxDiffCells entries;
// the engine diffs every changed band of every new tree).
var lcsPool = scratch.New[int32](16*maxDiffCells, 4)

type clipBound struct {
	r  geom.Rect
	ok bool
}

// clipMemoMap returns an empty clip bound memo for one pass over the
// display list (bandScan, viewItems): the lineage's, reused from pass to
// pass (passes run one at a time, on the tree's goroutine).
func (t *Tree) clipMemoMap() map[*clipNode]clipBound {
	if t.env == nil {
		return map[*clipNode]clipBound{}
	}
	m := t.env.clipMemo
	if m == nil || len(m) > 1<<14 {
		m = map[*clipNode]clipBound{}
		t.env.clipMemo = m
	} else {
		clear(m)
	}
	return m
}

// clipDocBounds returns a document rectangle containing everything clip
// chain c lets through, grown by a pixel (ok is false when there is no
// usable bound: no clip, a very deep chain, non-finite geometry).
func clipDocBounds(c *clipNode, gen int, memo map[*clipNode]clipBound) (geom.Rect, bool) {
	if c == nil {
		return geom.Rect{}, false
	}
	if b, ok := memo[c]; ok {
		return b.r, b.ok
	}
	// collect the nodes up to the first memoized ancestor
	var chain []*clipNode
	var acc clipBound
	for x := c; x != nil; x = x.parent {
		if b, ok := memo[x]; ok {
			acc = b
			break
		}
		chain = append(chain, x)
		if len(chain) > 256 {
			memo[c] = clipBound{}
			return geom.Rect{}, false
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		x := chain[i]
		r := x.sp.worldMatrix(gen).TransformRect(x.rect)
		if finiteRect(r) {
			r = geom.Rect{Min: geom.Pt(r.Min.X-1, r.Min.Y-1), Max: geom.Pt(r.Max.X+1, r.Max.Y+1)}
			if acc.ok {
				r = r.Intersect(acc.r)
				if r.Empty() {
					r = geom.Rect{Min: r.Min, Max: r.Min}
				}
			}
			acc = clipBound{r: r, ok: true}
		}
		memo[x] = acc
	}
	return acc.r, acc.ok
}

// VolatileRects returns the document rectangles of scrolling-layer items
// whose painting reads state outside the layout tree (canvas bitmaps,
// frame documents, form control values, inline SVG content). Band hashes
// do not cover that state: repaint these rectangles whenever it may have
// changed, and with every new tree.
func (t *Tree) VolatileRects() []geom.Rect {
	vs := t.VolatileItems()
	out := make([]geom.Rect, len(vs))
	for i, v := range vs {
		out[i] = v.Rect
	}
	return out
}

// VolatileRect is a VolatileItems entry.
type VolatileRect struct {
	Rect geom.Rect
	// Sig summarises the outside state the item paints from when that
	// state is known to the tree (form controls: value, checkedness,
	// attributes, label): while an item keeps its rectangle and
	// signature its pixels do not change. 0: unknown (canvas bitmaps,
	// frame documents, inline SVG), repaint whenever it may have changed.
	Sig uint64
}

// VolatileItems is VolatileRects with state signatures.
func (t *Tree) VolatileItems() []VolatileRect {
	k, ok := t.layerSplit()
	if !ok {
		return nil
	}
	gen := t.nextGen()
	var out []VolatileRect
	vp := t.split.vp
	for _, j := range t.dl.volatileIdx() {
		i := int(j)
		if i >= k {
			break // (ascending)
		}
		if vp != nil && vp[i] {
			continue
		}
		it := &t.dl.items[i]
		r := it.rect
		m := inkMargin(it)
		r = geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)}
		out = append(out, VolatileRect{Rect: it.sp.worldMatrix(gen).TransformRect(r), Sig: t.volatileSig(it, gen)})
	}
	return out
}

// FrameStateProvider is optionally implemented by a resource provider
// that paints frame documents (resource.FrameProvider). FrameState
// summarises everything the document shown by frame element n paints
// from (its DOM, styles, resources, scroll offsets, animations, nested
// frames): while the value and the frame element's item stay the same,
// the frame's pixels do not change. 0 means unknown (repaint whenever
// the frame may have changed).
type FrameStateProvider interface {
	FrameState(n *dom.Node) uint64
}

// frameSig is volatileSig for a frame element: its item's hash with the
// provider's state of the nested document, or 0.
func (t *Tree) frameSig(it *ditem, gen int) uint64 {
	fp, ok := t.res.(FrameStateProvider)
	if !ok {
		return 0
	}
	st := fp.FrameState(it.box.Node)
	if st == 0 {
		return 0
	}
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var h hasher
	h.reset()
	t.hashItem(&h, it, gen)
	h.wu(st)
	if v := h.Sum64(); v != 0 {
		return v
	}
	return 1
}

// volatileSig returns the signature of what form control item it paints
// from outside the tree (paintReplaced reads the node's value,
// checkedness and attributes, and the ::placeholder color), with the
// item's own hash (geometry, style, label); 0 for other kinds.
// svgSig is volatileSig for an inline <svg>: RenderSVG paints the
// element subtree with the resolver's styles, so a signature of the
// nodes, attributes, text and computed style objects (immutable) covers
// it. Same-document references (<use href="#icon">, fill="url(#grad)",
// gradient and pattern hrefs, markers) are followed: the referenced
// subtrees are part of the signature (sprite icons). Anything else that
// refers outside the document or animates without changing the DOM
// (SMIL), masks, clip paths and filters by reference, and large subtrees
// get 0.
func (t *Tree) svgSig(it *ditem, gen int) uint64 {
	root := it.box.Node
	if t.r == nil || root == nil || root.Namespace != dom.NamespaceSVG {
		return 0
	}
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	// references resolve in the document (as svg's renderer.lookup does
	// for a connected root); elsewhere they are not followed
	var doc *dom.Document
	if d := root.OwnerDocument; d != nil && root.Root() == d.Root() {
		doc = d
	}
	var h hasher
	h.reset()
	t.hashItem(&h, it, gen)
	count := 0
	seen := map[*dom.Node]bool{root: true}
	queue := []*dom.Node{root}
	// follow queues the element a same-document reference u names
	follow := func(u string) bool {
		id, ok := svgFragment(u)
		if !ok || doc == nil || !svgFollowRefs {
			return false
		}
		x := doc.GetElementByID(id)
		h.ws(id)
		if x == nil {
			h.wb(0) // (an element with that id may appear: the attribute changes nothing, the sig does)
			return true
		}
		if !seen[x] {
			if len(seen) > 64 {
				return false
			}
			seen[x] = true
			queue = append(queue, x)
		}
		h.wu(uint64(len(seen)))
		return true
	}
	for len(queue) > 0 {
		top := queue[0]
		queue = queue[1:]
		h.wb(1) // (subtree boundary)
		for n := top; n != nil; {
			if count++; count > 2048 {
				return 0
			}
			switch n.Type {
			case dom.ElementNode:
				switch n.LocalName {
				case "animate", "set", "animateTransform", "animateMotion", "animateColor", "foreignObject",
					"script", "image", "feImage", "a":
					return 0
				}
				h.ws(n.LocalName)
				h.wu(uint64(n.State))
				for _, a := range n.Attrs {
					if a.Name == "href" || strings.Contains(a.Value, "url(") {
						if !follow(a.Value) {
							return 0
						}
					}
					h.ws(a.Name)
					h.ws(a.Value)
				}
				if n != root {
					cs := t.r.Style(n)
					if cs != nil && (cs.ClipPath.Kind == css.ShapeURL || cs.MaskLayers() != nil) {
						return 0
					}
					if cs != nil {
						for _, ref := range [...]string{svgPaintRef(cs.Fill), svgPaintRef(cs.Stroke), cs.MarkerStart, cs.MarkerMid, cs.MarkerEnd} {
							if ref != "" && !follow(ref) {
								return 0
							}
						}
						for _, f := range cs.Filter {
							if f.Kind == css.FilterURL {
								return 0
							}
						}
					}
					h.wu(identity(cs))
				}
			case dom.TextNode, dom.CDATASectionNode:
				h.ws(n.Data)
			}
			// next in document order within top
			if n.FirstChild != nil {
				n = n.FirstChild
				continue
			}
			for n != top && n.NextSibling == nil {
				n = n.Parent
			}
			if n == top {
				break
			}
			n = n.NextSibling
		}
	}
	if v := h.Sum64(); v != 0 {
		return v
	}
	return 1
}

// svgFollowRefs enables following same-document references in svgSig.
var svgFollowRefs = true

// svgPaintRef returns the reference of a url() paint, or "".
func svgPaintRef(p css.Paint) string {
	if p.Kind != css.PaintURL {
		return ""
	}
	if p.URL == "" {
		return "#" // (unresolvable: not followed)
	}
	return p.URL
}

// svgFragment returns the id of a same-document reference: "#id",
// "url(#id)" or url("#id"); ok is false for anything else (other
// documents, several references in one value).
func svgFragment(u string) (string, bool) {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, "url(") {
		if !strings.HasSuffix(u, ")") || strings.Count(u, "url(") != 1 {
			return "", false
		}
		u = strings.TrimSpace(u[4 : len(u)-1])
		if len(u) >= 2 && (u[0] == '"' || u[0] == '\'') && u[len(u)-1] == u[0] {
			u = u[1 : len(u)-1]
		}
	}
	if len(u) < 2 || u[0] != '#' || strings.ContainsAny(u, "() \t\n\"'") {
		return "", false
	}
	return u[1:], true
}

func (t *Tree) volatileSig(it *ditem, gen int) uint64 {
	b := it.box
	if b == nil || b.repl == nil || b.Node == nil {
		return 0
	}
	r := b.repl
	switch r.kind {
	case replTextInput, replTextarea, replButton, replFile, replSelect, replCheckbox, replRadio,
		replRange, replColor, replMeter, replProgress:
	case replSVG:
		return t.svgSig(it, gen)
	case replIframe:
		return t.frameSig(it, gen)
	case replVideo, replAudio:
		return t.mediaSig(it, gen) // media.go
	default:
		return 0
	}
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var h hasher
	h.reset()
	t.hashItem(&h, it, gen)
	n := b.Node
	h.ws(n.Value())
	if n.Checked() {
		h.wb(1)
	}
	if n.Indeterminate() {
		h.wb(2)
	}
	attrs := n.Attrs
	if len(attrs) > 256 {
		return 0
	}
	for _, a := range attrs {
		h.ws(a.Name)
		h.ws(a.Value)
	}
	if r.isPlace && t.r != nil {
		if ps := t.r.PseudoStyle(n, css.PseudoPlaceholder); ps != nil {
			writeColor(&h, ps.Color)
		}
	}
	if r.kind == replSelect && IsListBox(n) && !listBoxSig(&h, b) { // listbox.go
		return 0
	}
	if v := h.Sum64(); v != 0 {
		return v
	}
	return 1
}

// volatileItem reports items painting state read at paint time.
func volatileItem(it *ditem) bool {
	b := it.box
	if b == nil {
		return false
	}
	switch it.kind {
	case dReplaced, dBox:
		if b.repl == nil {
			return false
		}
		switch b.repl.kind {
		case replImage:
			return false
		}
		return true // (video/audio: frames and controls, MediaProvider)
	}
	return false
}

// nonceItem reports items whose painting reads DOM state outside the box
// tree that VolatileRects does not report (SVG clip/mask references):
// their hash changes with every layout. Volatile items are not nonced:
// the embedder repaints their rects (so a form control no longer forces
// a repaint of its whole band at every relayout).
func nonceItem(it *ditem) bool {
	return it.kind == dPush && it.mask
}

var treeNonce atomic.Uint64

func (t *Tree) hashItem(h *hasher, it *ditem, gen int) {
	h.wb(byte(it.kind))
	writeMatrix(h, it.sp.worldMatrix(gen))
	writeRect(h, it.rect)
	for c, n := it.clip, 0; c != nil && n < 256; c, n = c.parent, n+1 {
		h.wb(0xc1)
		writeMatrix(h, c.sp.worldMatrix(gen))
		writeRect(h, c.rect)
		for _, p := range c.radii {
			writeF(h, p.X)
			writeF(h, p.Y)
		}
		if c.path != nil {
			h.wb(1)
			h.wb(byte(c.rule))
		}
	}
	if nonceItem(it) {
		if t.nonce == 0 {
			t.nonce = treeNonce.Add(1)
		}
		h.wu(t.nonce)
	}
	writeF(h, it.opacity)
	h.wb(byte(it.blend))
	if it.mask {
		h.wb(1)
	}
	if len(it.filters) > 0 {
		h.steps = 0
		if styleHashGenOK() {
			filtersHashGen(h, &it.filters)
			if h.steps > reflectBudget {
				h.over = true
			}
		} else {
			hashReflect(h, reflect.ValueOf(it.filters), 0)
		}
		h.unhashable()
	}
	writeF(h, it.ox)
	writeF(h, it.oy)
	if bg := it.bgBox(); bg != nil {
		h.wb(2)
		h.wu(t.styleHash(bg.Style))
	}
	if it.kind == dCanvas && t.Root != nil {
		r := t.Root
		writeRect(h, borderRect(r))
		writeEdges(h, r.border)
		writeEdges(h, r.padding)
		h.wu(t.styleHash(r.Style))
	}
	if b := it.box; b != nil {
		t.hashBox(h, b)
	}
	if fr := it.fr; fr != nil {
		t.hashFrag(h, fr)
	}
}

func (t *Tree) hashBox(h *hasher, b *Box) {
	h.wb(byte(b.kind))
	h.wb(byte(b.pseudo))
	h.wu(t.styleHash(b.Style))
	writeF(h, b.W)
	writeF(h, b.H)
	writeEdges(h, b.border)
	writeEdges(h, b.padding)
	writeF(h, b.scrollX())
	writeF(h, b.scrollY())
	writeF(h, b.scrollW())
	writeF(h, b.scrollH())
	writeF(h, b.sbW())
	writeF(h, b.sbH())
	t.hashParts(h, b.customSB()) // custom scrollbars (webkitscrollbar.go)
	if b.collapsedBorder {
		h.wb(1)
	}
	if r := b.repl; r != nil {
		h.wb(byte(r.kind))
		h.ws(r.url)
		h.ws(r.alt)
		h.ws(r.label)
		if r.img != nil {
			h.wu(identity(r.img))
		}
		if r.svgDoc != nil {
			h.wu(uint64(reflect.ValueOf(r.svgDoc).Pointer()))
		}
		writeF(h, r.natW)
		writeF(h, r.natH)
		if r.broken {
			h.wb(1)
		}
		if r.pending {
			h.wb(4)
		}
		if r.isPlace {
			h.wb(1)
		}
		if (r.kind == replVideo || r.kind == replAudio) && b.Node != nil && b.Node.HasAttribute("controls") {
			h.wb(3) // paintReplaced draws the controls bar (not volatile)
		}
	}
	if tr := b.tableRes(); tr != nil {
		for _, s := range tr.res.Borders {
			writeF(h, s.X0)
			writeF(h, s.Y0)
			writeF(h, s.X1)
			writeF(h, s.Y1)
			writeF(h, s.Width)
			h.wb(byte(s.Style))
			writeColor(h, s.Color)
		}
	}
	if b.Node != nil && b.kind != kindText {
		// generated content and form controls read attributes at paint time
		h.wu(uint64(reflect.ValueOf(b.Node).Pointer()))
	}
}

func (t *Tree) hashFrag(h *hasher, fr *frag) {
	h.wb(byte(fr.kind))
	writeF(h, fr.x)
	writeF(h, fr.y)
	writeF(h, fr.w)
	writeF(h, fr.h)
	writeF(h, fr.baseline)
	if fr.startEdge {
		h.wb(1)
	}
	if fr.endEdge {
		h.wb(2)
	}
	h.wb(fr.level)
	h.wb(byte(fr.symbol))
	h.ws(fr.gen)
	if fr.style != nil {
		h.wu(t.styleHash(fr.style))
	}
	writeFont(h, fr.font)
	var last any
	for i := range fr.glyphs {
		g := &fr.glyphs[i]
		if g.Face != last {
			last = g.Face
			h.wu(identity(g.Face))
		}
		h.wu(uint64(g.ID))
		writeF(h, g.Size)
		writeF(h, g.X)
		writeF(h, g.Y)
		writeF(h, g.Advance)
		writeF(h, g.XOffset)
		writeF(h, g.YOffset)
	}
	for _, d := range fr.decos {
		h.wu(uint64(d.line))
		h.wb(byte(d.style))
		writeColor(h, d.color)
		writeF(h, d.thickness)
		writeF(h, d.offset)
		writeF(h, d.baseline)
		writeFont(h, d.font)
	}
}

func writeFont(h *hasher, f *fontInfo) {
	if f == nil {
		h.wb(0)
		return
	}
	h.wu(identity(f.face))
	writeF(h, f.size)
	writeF(h, f.ascent)
	writeF(h, f.descent)
}

// identity returns a pointer identity for interface values holding
// pointers (faces, images), 0 otherwise.
func identity(v any) uint64 {
	if v == nil {
		return 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return uint64(rv.Pointer())
	}
	return 0
}

func (t *Tree) styleHash(cs *css.ComputedStyle) uint64 {
	if cs == nil {
		return 0
	}
	if v, ok := t.styleHashes[cs]; ok {
		return v
	}
	for _, m := range t.oldStyleHashes {
		if v, ok := m[cs]; ok {
			// computed styles are immutable: an earlier tree's hash holds
			t.styleHashes[cs] = v
			return v
		}
	}
	var h hasher
	h.reset()
	if styleHashGenOK() {
		// stylehash_gen.go: hashReflect's words and steps without reflection
		styleHashGen(&h, cs)
		if h.steps > reflectBudget {
			h.over = true
		}
	} else {
		v0 := reflect.ValueOf(cs).Elem()
		for _, path := range stylePlan() {
			hashReflect(&h, planField(v0, path), 2)
		}
	}
	// too deep or large to hash: a hash of its own (the pointer keeps it
	// in styleHashes and oldStyleHashes: computed styles are immutable)
	h.unhashable()
	v := h.Sum64()
	t.styleHashes[cs] = v
	return v
}

// geometryOnly lists computed style properties whose effect on painting is
// fully captured by the box geometry, the glyphs, the spatial/clip nodes
// or the display item order, which are hashed separately; style hashes
// skip them (they are most of the struct).
var geometryOnly = map[string]bool{
	// fonts and text layout: glyph faces, IDs and positions are hashed
	"FontFamily": true, "FontSize": true, "FontWeight": true, "FontStyle": true, "FontStretch": true,
	"FontVariantCaps": true, "FontVariantNumeric": true, "FontVariantLigatures": true,
	"FontVariantEastAsian": true, "FontVariantPosition": true, "FontFeatureSettings": true,
	"FontVariationSettings": true, "FontKerning": true, "FontOpticalSizing": true,
	"FontSizeAdjust": true, "FontSynthesis": true, "LineHeight": true,
	"TextAlign": true, "TextAlignLast": true, "TextJustify": true, "TextIndent": true,
	"TextTransform": true, "WhiteSpaceCollapse": true, "TextWrapMode": true, "TextWrapStyle": true,
	"WordBreak": true, "OverflowWrap": true, "LineBreak": true, "Hyphens": true,
	"LetterSpacing": true, "WordSpacing": true, "TabSize": true, "Quotes": true,
	"BorderSpacing": true, "CaptionSide": true, "Orphans": true, "Widows": true,
	"Cursor": true, "PointerEvents": true,
	// box geometry
	"Display": true, "Position": true, "Float": true, "Clear": true, "BoxSizing": true,
	"Width": true, "Height": true, "MinWidth": true, "MinHeight": true, "MaxWidth": true, "MaxHeight": true,
	"MarginTop": true, "MarginRight": true, "MarginBottom": true, "MarginLeft": true,
	"PaddingTop": true, "PaddingRight": true, "PaddingBottom": true, "PaddingLeft": true,
	"Top": true, "Right": true, "Bottom": true, "Left": true, "ZIndex": true,
	"FlexDirection": true, "FlexWrap": true, "FlexGrow": true, "FlexShrink": true, "FlexBasis": true,
	"Order": true, "AlignContent": true, "AlignItems": true, "AlignSelf": true,
	"JustifyContent": true, "JustifyItems": true, "JustifySelf": true, "RowGap": true, "ColumnGap": true,
	"GridTemplateColumns": true, "GridTemplateRows": true, "GridTemplateAreas": true,
	"GridAutoColumns": true, "GridAutoRows": true, "GridAutoFlow": true,
	"GridRowStart": true, "GridRowEnd": true, "GridColumnStart": true, "GridColumnEnd": true,
	"TableLayout": true, "CounterReset": true, "CounterIncrement": true, "CounterSet": true,
	"TransitionProperty": true, "TransitionDuration": true, "TransitionTimingFunction": true,
	"TransitionDelay": true, "TransitionBehavior": true,
	"AnimationName": true, "AnimationDuration": true, "AnimationTimingFunction": true,
	"AnimationDelay": true, "AnimationIterationCount": true, "AnimationDirection": true,
	"AnimationFillMode": true, "AnimationPlayState": true,
	"WillChange": true, "ContainerType": true, "ContainerName": true,
	"ColumnCount": true, "ColumnWidth": true, "ColumnFill": true, "ColumnSpan": true,
	"TouchAction": true, "ScrollBehavior": true, "OverscrollBehaviorX": true, "OverscrollBehaviorY": true,
	"AspectRatio": true, "BreakBefore": true, "BreakAfter": true, "BreakInside": true,
	"LineClamp": true, "BoxOrient": true, "BoxAlign": true, "BoxPack": true,
	"ShapeOutside": true, "ShapeMargin": true, "VerticalAlign": true,
}

var (
	stylePlanOnce sync.Once
	stylePlanIdx  [][]int
)

// stylePlan returns the index paths (group, field; or group, sub-group,
// field for the groups ResetStyle holds by pointer) of the ComputedStyle
// fields hashed by styleHash.
func stylePlan() [][]int {
	stylePlanOnce.Do(func() {
		t := reflect.TypeOf(css.ComputedStyle{})
		for g := 0; g < t.NumField(); g++ {
			gt := styleGroupType(t.Field(g))
			if gt == nil {
				continue // Custom (substituted already)
			}
			for f := 0; f < gt.NumField(); f++ {
				if st := styleGroupType(gt.Field(f)); st != nil && gt.Field(f).Anonymous && st.Name() != "RareResetStyle" {
					// a sub-group (ResetStyle's, shared copy on write;
					// the rare group is hashed whole, as one value)
					for k := 0; k < st.NumField(); k++ {
						if !geometryOnly[st.Field(k).Name] {
							stylePlanIdx = append(stylePlanIdx, []int{g, f, k})
						}
					}
					continue
				}
				if !geometryOnly[gt.Field(f).Name] {
					stylePlanIdx = append(stylePlanIdx, []int{g, f})
				}
			}
		}
	})
	return stylePlanIdx
}

// planField returns the field at path (a stylePlan entry) of the style
// value v, following the group pointers.
func planField(v reflect.Value, path []int) reflect.Value {
	for _, i := range path {
		if v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

// planFields returns the struct fields along path (a stylePlan entry).
func planFields(path []int) []reflect.StructField {
	t := reflect.TypeOf(css.ComputedStyle{})
	var out []reflect.StructField
	for _, i := range path {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		f := t.Field(i)
		out = append(out, f)
		t = f.Type
	}
	return out
}

// styleGroupType is the struct type of a ComputedStyle field holding a
// property group (embedded by value or, shared, by pointer); nil for
// other fields.
func styleGroupType(f reflect.StructField) reflect.Type {
	t := f.Type
	if f.Anonymous && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

// styleGroup returns the group g of the style value v (see
// styleGroupType).
func styleGroup(v reflect.Value, g int) reflect.Value {
	f := v.Field(g)
	if f.Kind() == reflect.Pointer {
		f = f.Elem()
	}
	return f
}

// Bounds of hashReflect: past them a value is not hashed but marked
// (hasher.over), and the caller makes its hash unique (unhashable), so that
// nothing deep in a value (calc() trees nest) goes unseen.
const (
	reflectMaxDepth = 64
	reflectBudget   = 1 << 16
)

// hashNonce makes hashes that must not match any other unique.
var hashNonce atomic.Uint64

// unhashable is called after hashReflect: when it ran out of budget, the
// hash is made unique (the value is treated as changed).
func (h *hasher) unhashable() {
	if h.over {
		h.wu(0xdeadbeef)
		h.wu(hashNonce.Add(1))
		h.over = false
	}
}

// hashReflect hashes a value structurally. Maps (custom properties, already
// substituted) and functions are skipped; pointers are followed. Values
// deeper than reflectMaxDepth or larger than reflectBudget set h.over
// (the caller calls unhashable).
func hashReflect(h *hasher, v reflect.Value, depth int) {
	if h.steps++; depth > reflectMaxDepth || h.steps > reflectBudget {
		h.over = true
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			h.wb(1)
		} else {
			h.wb(0)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		h.wu(uint64(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		h.wu(v.Uint())
	case reflect.Float32, reflect.Float64:
		writeF(h, v.Float())
	case reflect.String:
		h.wu(uint64(v.Len()))
		h.ws(v.String())
	case reflect.Slice:
		if v.IsNil() {
			h.wb(0xfe)
			return
		}
		n := v.Len()
		h.wu(uint64(n))
		if v.Type().Elem().Kind() == reflect.Uint8 {
			h.ws(string(v.Bytes()))
			return
		}
		for i := 0; i < n; i++ {
			hashReflect(h, v.Index(i), depth+1)
		}
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			hashReflect(h, v.Index(i), depth+1)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			hashReflect(h, v.Field(i), depth+1)
		}
	case reflect.Pointer:
		if v.IsNil() {
			h.wb(0xfd)
			return
		}
		hashReflect(h, v.Elem(), depth+1)
	case reflect.Interface:
		if v.IsNil() {
			h.wb(0xfc)
			return
		}
		e := v.Elem()
		h.ws(e.Type().String())
		hashReflect(h, e, depth+1)
	}
}

func writeF(h *hasher, f float64) { h.wu(math.Float64bits(f)) }

func writeRect(h *hasher, r geom.Rect) {
	writeF(h, r.Min.X)
	writeF(h, r.Min.Y)
	writeF(h, r.Max.X)
	writeF(h, r.Max.Y)
}

func writeMatrix(h *hasher, m geom.Matrix) {
	writeF(h, m.A)
	writeF(h, m.B)
	writeF(h, m.C)
	writeF(h, m.D)
	writeF(h, m.E)
	writeF(h, m.F)
}

func writeEdges(h *hasher, e fc.Edges) {
	writeF(h, e.Top)
	writeF(h, e.Right)
	writeF(h, e.Bottom)
	writeF(h, e.Left)
}

// hasher is a keyed 64-bit hash over words, built on hash/maphash with a
// random per-process seed. Band hashes decide whether cached pixels are
// reused, so page content must not be able to make two different paints
// hash the same: the previous unkeyed multiply-xorshift chain had
// collisions that hold for every state (flip bit 63 of one word and bits
// 63 and 34 of the next). Words fill a block whose first word is the
// chained state; a full block is hashed (maphash.Bytes) into the next
// state.
type hasher struct {
	n   int // bytes of buf in use (the state takes the first 8)
	buf [128]byte
	// hashReflect's budget (reflectBudget) and whether it ran out
	steps int
	over  bool
}

var hasherSeed = maphash.MakeSeed()

func (h *hasher) reset() {
	binary.LittleEndian.PutUint64(h.buf[:], 0x9e3779b97f4a7c15)
	h.n, h.steps, h.over = 8, 0, false
}

func (h *hasher) wu(x uint64) {
	if h.n >= len(h.buf) {
		binary.LittleEndian.PutUint64(h.buf[:], maphash.Bytes(hasherSeed, h.buf[:]))
		h.n = 8
	}
	binary.LittleEndian.PutUint64(h.buf[h.n:], x)
	h.n += 8
}

func (h *hasher) wb(b byte) { h.wu(uint64(b) | 0x100) }

func (h *hasher) ws(s string) {
	h.wu(uint64(len(s)))
	for len(s) >= 8 {
		h.wu(uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
			uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56)
		s = s[8:]
	}
	var x uint64
	for i := 0; i < len(s); i++ {
		x |= uint64(s[i]) << (8 * i)
	}
	h.wu(x)
}

func (h *hasher) Sum64() uint64 { return maphash.Bytes(hasherSeed, h.buf[:h.n]) }

func writeColor(h *hasher, c css.Color) {
	h.wb(c.R)
	h.wb(c.G)
	h.wb(c.B)
	h.wb(c.A)
}
