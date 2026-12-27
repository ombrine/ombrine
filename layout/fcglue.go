package layout

import (
	"math"

	"browser/css"
	"browser/layout/fc"
	"browser/layout/flex"
	"browser/layout/grid"
	"browser/layout/table"
)

// layoutHook observes fc item layout calls (tests).
var layoutHook func(b *Box, hit bool)

// item adapts a Box to fc.Item.
type item struct {
	l       *lctx
	b       *Box
	lastCBW float64
	lastCBH float64
	hasLast bool
}

func (it *item) Style() *css.ComputedStyle {
	b := it.b
	if b.kind == kindTableWrapper && b.Parent != nil && b.Parent.kind == kindFlex && b.Style != nil {
		if g := tableGrid(b); g != nil && g.Style != nil {
			return flexTableStyle(b, g)
		}
	}
	return b.Style
}

// flexTableStyle merges a table wrapper's flex/margin/alignment properties
// with its inner table grid's border, padding, box-sizing and sizing
// properties so the flex algorithm sizes the table item accurately.
func flexTableStyle(w, g *Box) *css.ComputedStyle {
	s := w.Style.Clone()
	gs := g.Style
	s.BorderTopWidth, s.BorderRightWidth, s.BorderBottomWidth, s.BorderLeftWidth = gs.BorderTopWidth, gs.BorderRightWidth, gs.BorderBottomWidth, gs.BorderLeftWidth
	s.BorderTopStyle, s.BorderRightStyle, s.BorderBottomStyle, s.BorderLeftStyle = gs.BorderTopStyle, gs.BorderRightStyle, gs.BorderBottomStyle, gs.BorderLeftStyle
	if gs.BorderCollapse != css.BorderCollapseCollapse {
		s.PaddingTop, s.PaddingRight, s.PaddingBottom, s.PaddingLeft = gs.PaddingTop, gs.PaddingRight, gs.PaddingBottom, gs.PaddingLeft
	}
	s.BoxSizing = gs.BoxSizing
	s.Width, s.MinWidth, s.MaxWidth = gs.Width, gs.MinWidth, gs.MaxWidth
	// Only forward table height when there are no captions; with captions
	// the wrapper height is the sum of the table grid and caption heights.
	if len(w.Kids) == 1 {
		s.Height, s.MinHeight, s.MaxHeight = gs.Height, gs.MinHeight, gs.MaxHeight
	}
	return s
}

func (it *item) ContentWidths(cbW float64) (float64, float64) {
	if it.b.kind == kindTableWrapper && it.b.Parent != nil && it.b.Parent.kind == kindFlex {
		return it.l.tableFlexContentWidths(it.b, cbW)
	}
	return it.l.contentWidths(it.b, cbW)
}

// ContentWidthsH implements fc.HeightAwareWidths: the intrinsic widths
// with percentage heights resolved against cbH (< 0: indefinite).
func (it *item) ContentWidthsH(cbW, cbH float64) (float64, float64) {
	if it.b.kind == kindTableWrapper && it.b.Parent != nil && it.b.Parent.kind == kindFlex {
		return it.l.tableFlexContentWidths(it.b, cbW)
	}
	return it.l.contentWidthsH(it.b, cbW, cbH)
}

// ContentWidthsForcedH implements fc.DefiniteHeightWidths: the intrinsic widths
// treating contentH as the item's own definite content-box height for its
// children's percentage heights.
func (it *item) ContentWidthsForcedH(cbW, contentH float64) (float64, float64) {
	if it.b.kind == kindTableWrapper && it.b.Parent != nil && it.b.Parent.kind == kindFlex {
		return it.l.tableFlexContentWidths(it.b, cbW)
	}
	return it.l.contentWidthsForcedH(it.b, cbW, contentH)
}

// tableFlexContentWidths returns a table wrapper flex item's content-based
// min/max widths, ignoring the table's own width/min-width/max-width.
func (l *lctx) tableFlexContentWidths(w *Box, cbW float64) (float64, float64) {
	g := tableGrid(w)
	var mn, mx float64
	if g != nil {
		t, _ := l.buildTable(g)
		mn, mx = table.ContentWidths(t, cbW)
	}
	for _, c := range w.Kids {
		if c.kind == kindTable || c.abspos {
			continue
		}
		cmn, _ := l.contribution(c, cbW)
		mn = math.Max(mn, cmn)
	}
	if mx < mn {
		mx = mn
	}
	return clampf(mn), clampf(mx)
}

// LayoutIndefiniteH implements fc.IndefiniteHeightLayout: lays out the item
// at border-box size (w, h) while keeping its own height indefinite for its
// descendants' percentage height resolution (CSS Flexbox §9.8).
func (it *item) LayoutIndefiniteH(w, h, cbW, cbH float64) fc.Result {
	it.lastCBW, it.lastCBH, it.hasLast = cbW, cbH, true
	l, b := it.l, it.b
	if l.mmHOK {
		defer l.setBasisH(l.mmH, l.mmHOK)
		l.setBasisH(0, false)
	}
	prev := l.indefH
	l.indefH = b
	defer func() {
		l.indefH = prev
		// Do not let a subsequent definite-height layout of b reuse this
		// indefinite-height cached layout (percentage-heights-019.html).
		if b.lc != nil {
			b.lc.valid = false
		}
	}()
	b.pend = false
	if m := b.memo; m != nil {
		m.cur = 0
	}
	if b.lc != nil {
		b.lc.valid = false
	}
	return it.layout(w, h, cbW, cbH)
}

// IsTable implements fc.TableItem.
func (it *item) IsTable() bool { return it.b.kind == kindTableWrapper }

// CompressedMinContent implements fc.Compressible.
func (it *item) CompressedMinContent() (float64, bool) { return compressedMin(it.b) }

func (it *item) Layout(w, h, cbW, cbH float64) fc.Result {
	it.lastCBW, it.lastCBH, it.hasLast = cbW, cbH, true
	l, b := it.l, it.b
	if l.mmHOK {
		// a measurement inside intrinsic sizing: its own layout does not
		// inherit the intrinsic percentage basis
		defer l.setBasisH(l.mmH, l.mmHOK)
		l.setBasisH(0, false)
	}
	kcbH := cbH
	if !dependsOnCBH(b.Style) && !wrappedDependsOnCBH(b) {
		kcbH = -2 // the result does not depend on the containing block height
	}
	m := b.memo
	if m == nil {
		m = &itemMemo{}
		b.memo = m
	}
	if m.pass != l.pass {
		// first call in this layout pass on a box carried from an earlier
		// layout (incremental.go): the memo starts empty, as for a fresh
		// box; the earlier entries serve measurements below
		m.pass = l.pass
		m.nextPass()
		b.pend = false
	}
	// memoized results: a measurement (h < 0) may reuse any cached entry;
	// a sized layout only when the box tree is still in that state
	for i := range m.cache {
		e := &m.cache[i]
		if int(e.gen) == l.gen && e.w == w && e.h == h && e.cbW == cbW && e.cbH == kcbH {
			if h < 0 || m.cur == i+1 || l.overBudget() {
				if layoutHook != nil {
					layoutHook(b, true)
				}
				if h >= 0 && m.cur != i+1 {
					l.degraded++
				}
				// Tables use natural heights for sizing only. Never defer cell layout.
				if b.kind != kindCell && h < 0 && m.cur != i+1 && l.noCache == 0 && !l.overBudget() {
					// the subtree was laid out otherwise since: callers
					// may keep it as measured, so it is laid out again
					// this way unless a later call supersedes it
					// (settlePending, incremental.go)
					m.cur = i + 1
					if !b.pend {
						l.pend = append(l.pend, b)
					}
					b.pend, m.pendCBH = true, cbH
					// the subtree changed outside the layouts of its
					// ancestors that are not being laid out (a grid
					// measuring the items of a subgrid)
					touchUp(b.Parent)
				}
				l.logEsc(b)
				return e.result()
			}
		}
	}
	if h < 0 && l.noCache == 0 {
		// a measurement an earlier layout of this (carried) subtree made
		// with the same inputs: its result holds, but a fresh layout would
		// also leave the subtree laid out that way. The layout is
		// deferred (pending) until a later call supersedes it or the
		// enclosing layout ends (settlePending).
		for i := range m.prev {
			e := &m.prev[i]
			if int(e.gen) == l.gen && e.w == w && e.h == h && e.cbW == cbW && e.cbH == kcbH {
				if layoutHook != nil {
					layoutHook(b, true)
				}
				ent := *e
				ent.pass = l.pass
				l.storeEntry(b, ent)
				if b.kind != kindCell {
					if !b.pend {
						l.pend = append(l.pend, b)
					}
					b.pend, m.pendCBH = true, cbH
					touchUp(b.Parent)
				}
				l.replayEsc(b)
				return e.result()
			}
		}
	}
	if layoutHook != nil {
		layoutHook(b, false)
	}
	b.pend = false
	res := it.layout(w, h, cbW, cbH)
	l.storeEntry(b, layoutCacheEntry{gen: int32(l.gen), pass: l.pass, w: w, h: h, cbW: cbW, cbH: kcbH, height: res.Height, base: res.Baseline, lastBase: res.LastBaseline, autoH: b.autoH})
	return res
}

// result returns the cached layout result.
func (e *layoutCacheEntry) result() fc.Result {
	return fc.Result{Height: e.height, Baseline: e.base, LastBaseline: e.lastBase, ContentHeight: e.autoH, HasContentHeight: e.autoH >= 0}
}

// storeEntry records a layout result in b's memo as its current state.
func (l *lctx) storeEntry(b *Box, e layoutCacheEntry) {
	m := b.memo
	slot := m.cur % memoSlots // all in use: round robin after the current entry
	for i := 0; i < memoSlots; i++ {
		if i >= len(m.cache) || int(m.cache[i].gen) != l.gen {
			slot = i // the first empty entry
			break
		}
	}
	if slot >= len(m.cache) {
		// (slot == len(m.cache): the cache grows by one entry)
		if slot >= cap(m.cache) {
			n := memoSlots
			if cap(m.cache) == 0 {
				n = memoSlots / 2
			}
			nc := make([]layoutCacheEntry, len(m.cache), n)
			copy(nc, m.cache)
			m.cache = nc
		}
		m.cache = m.cache[:slot+1]
	}
	m.cache[slot] = e
	m.cur = slot + 1
}

// dependsOnCBH reports whether a box's own sizes refer to its containing
// block height.
func dependsOnCBH(cs *css.ComputedStyle) bool {
	return cs.Height.HasPercent() || cs.MinHeight.HasPercent() || cs.MaxHeight.HasPercent() ||
		cs.Top.HasPercent() || cs.Bottom.HasPercent() || cs.FlexBasis.HasPercent()
}

// wrappedDependsOnCBH reports whether the table of a table wrapper box
// has sizes that refer to the containing block height (the wrapper's
// style does not carry them).
func wrappedDependsOnCBH(b *Box) bool {
	if b.kind != kindTableWrapper {
		return false
	}
	g := tableGrid(b)
	return g != nil && g.Style != nil && dependsOnCBH(g.Style)
}

func (it *item) layout(w, h, cbW, cbH float64) fc.Result {
	l, b := it.l, it.b
	b.lastCBW = cbW
	l.resolveEdges(b, math.Max(cbW, 0))
	b.W = clampf(math.Max(0, w))
	if b.kind == kindReplaced && h < 0 {
		// height from the used width and the ratio
		r := l.natural(b)
		bpw := b.border.H() + b.padding.H()
		bph := b.border.V() + b.padding.V()
		if isTextarea(b) { // as in replacedSizeMode
			bpw -= b.contentBoxGutterW()
			bph -= b.contentBoxGutterH()
		}
		if sh, ok := l.specH(b, cbH); ok {
			h = sh
		} else if r.ratio > 0 || b.Style.AspectRatio.Ratio > 0 {
			ratio := r.ratio
			if b.Style.AspectRatio.Ratio > 0 {
				ratio = b.Style.AspectRatio.Ratio
			}
			h = math.Max(0, b.W-bpw)/ratio + bph
		} else {
			_, h = l.replacedSize(b, cbW, cbH)
		}
		lo, hi := l.minMaxH(b, cbH)
		h = fc.ClampSize(h, lo, hi)
	}
	l.layoutInside(b, nil, 0, 0, cbH, h)
	res := fc.Result{Height: b.H, Baseline: math.NaN(), LastBaseline: math.NaN()}
	if b.kind != kindReplaced && b.autoH >= 0 {
		res.ContentHeight, res.HasContentHeight = b.autoH, true
	}
	if fb, ok := boxFirstBaseline(b); ok {
		res.Baseline = fb
	}
	if lb, ok := boxLastBaseline(b); ok {
		res.LastBaseline = lb
	}
	return res
}

// SubgridItems implements fc.SubgridItem: a grid container can be a
// subgrid unless it establishes an independent formatting context
// (containment, container queries, content-visibility; CSS Grid 2 §9).
// Orthogonal (vertical) grid containers are not subgrids yet.
func (it *item) SubgridItems() ([]fc.Item, bool) {
	b := it.b
	cs := b.Style
	if b.kind != kindGrid || b.abspos || b.vert != vertNone || isVerticalRoot(b) ||
		cs.Contain&(css.ContainLayout|css.ContainPaint) != 0 || cs.ContainerType != css.ContainerTypeNormal ||
		cs.ContentVisibility != css.ContentVisibilityVisible {
		return nil, false
	}
	if !it.l.gridRoom(1) {
		// beyond the grid memory budget (gridmem.go): not a subgrid,
		// and no stale tracks of an earlier layout either
		it.SetSubgrid(nil)
		return nil, false
	}
	return it.l.fcItems(b), true
}

// SetSubgrid implements fc.SubgridItem. New tracks drop the memoized
// layouts of the box: they are not part of the memo key.
func (it *item) SetSubgrid(s *fc.Subgrid) {
	b := it.b
	if !it.l.setSubgrid(b, s) {
		return
	}
	if m := b.memo; m != nil {
		m.reset()
	}
}

func (it *item) SetPosition(x, y float64) {
	b := it.b
	if b.X != x || b.Y != y {
		touchUp(b.Parent)
	}
	b.X, b.Y = x, y
}

func (it *item) AspectRatio() float64 {
	b := it.b
	if b.Style.AspectRatio.Ratio > 0 && (!b.Style.AspectRatio.Auto || b.kind != kindReplaced) {
		return b.Style.AspectRatio.Ratio
	}
	if b.kind == kindReplaced {
		r := it.l.natural(b)
		if r.ratio > 0 {
			if inVerticalRoot(b) {
				// Inside a vertical writing-mode root, width and height are
				// swapped into logical space, so the physical natural aspect
				// ratio (w/h) inverts to (h/w).
				return 1 / r.ratio
			}
			return r.ratio
		}
	}
	return b.Style.AspectRatio.Ratio
}

// IsReplaced reports replaced elements. Form controls other than
// checkboxes and radio buttons are not replaced for alignment purposes:
// browsers lay them out as (atomic) non-replaced boxes, so they stretch in
// grid areas like blocks do.
func (it *item) IsReplaced() bool {
	b := it.b
	if b.kind != kindReplaced {
		return false
	}
	if b.repl != nil {
		switch b.repl.kind {
		case replTextInput, replButton, replSelect, replFile, replTextarea, replRange, replColor, replMeter, replProgress:
			return false
		}
	}
	return true
}

// useCentralBaseline reports whether b is inside a vertical-rl / vertical-lr
// formatting context using a central baseline (text-orientation != sideways).
func useCentralBaseline(b *Box) bool {
	if b.Style != nil && b.Style.TextOrientation == css.TextOrientationSideways {
		return false
	}
	for p, n := b.Parent, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p.vert == vertRL || p.vert == vertLR {
			return true
		}
		if p.vert != vertNone {
			return false
		}
	}
	return false
}

func clampScrollBaseline(b *Box, v float64) float64 {
	if b.isScrollContainer() && !lineClampBox(b.Style) {
		return math.Max(0, math.Min(b.H, v))
	}
	return v
}

func boxFirstBaseline(b *Box) (float64, bool) {
	var v float64
	var ok bool
	switch b.kind {
	case kindFlex, kindGrid, kindTableWrapper:
		v, ok = b.baseline, b.hasBase
	case kindReplaced:
		return 0, false
	default:
		v, ok = firstBaselineMode(b, useCentralBaseline(b))
	}
	if !ok {
		return 0, false
	}
	return clampScrollBaseline(b, v), true
}

func boxLastBaseline(b *Box) (float64, bool) {
	var v float64
	var ok bool
	switch b.kind {
	case kindFlex, kindGrid:
		v, ok = b.baseline+b.lastOff, b.hasBase
	case kindTableWrapper:
		v, ok = b.baseline, b.hasBase
	case kindReplaced:
		return 0, false
	default:
		v, ok = lastBaselineMode(b, useCentralBaseline(b))
	}
	if !ok {
		return 0, false
	}
	return clampScrollBaseline(b, v), true
}

// fcItems returns the in-flow children of a flex/grid container as items.
func (l *lctx) fcItems(b *Box) []fc.Item {
	items := make([]fc.Item, 0, len(b.Kids))
	for _, c := range b.Kids {
		if c.abspos {
			continue
		}
		items = append(items, &item{l: l, b: c})
	}
	return items
}

func (l *lctx) container(b *Box, cbH, forcedH float64) fc.Container {
	defH, has := l.definiteContentH(b, cbH, forcedH)
	bp := b.border.V() + b.padding.V()
	lo, hi := l.minMaxH(b, cbH)
	centralBase := (b.vert == vertRL || b.vert == vertLR || useCentralBaseline(b)) &&
		(b.Style == nil || b.Style.TextOrientation != css.TextOrientationSideways)
	c := fc.Container{Style: b.Style, ContentW: b.contentW(), ContentH: -1, MinH: math.Max(0, lo-bp), MaxH: hi - bp,
		OffsetX: b.contentX(), OffsetY: b.contentY(), Tracks: l.gridMeter(), CentralBaseline: centralBase}
	if has {
		c.ContentH = defH
	}
	if c.MaxH < 0 {
		c.MaxH = 0
	}
	return c
}

func (l *lctx) layoutFlex(b *Box, cbH, forcedH float64) {
	c := l.container(b, cbH, forcedH)
	for _, k := range b.Kids {
		if k.abspos {
			k.setStatic(b.contentX(), b.contentY())
			l.registerAbs(k)
		}
	}
	res := flex.Layout(c, l.fcItems(b))
	l.finishFC(b, res, cbH, forcedH, true)
}

func (l *lctx) layoutGrid(b *Box, cbH, forcedH float64) {
	c := l.container(b, cbH, forcedH)
	for _, k := range b.Kids {
		if k.abspos {
			k.setStatic(b.contentX(), b.contentY())
			l.registerAbs(k)
		}
	}
	if b.Parent != nil && b.Parent.kind == kindGrid && !b.abspos {
		c.Subgrid = b.subgridOf()
	}
	// Automatic content-based minimum height with aspect-ratio (CSS Sizing 4
	// §5.1): when height and min-height are auto and overflow is visible,
	// ratioBorderH acts as a floor rather than capping content height below
	// the rows (so align-content aligns against max(ratioH, sumRows)).
	if forcedH < 0 && b.Style.Height.IsAuto() && b.Style.MinHeight.IsAuto() &&
		!b.isScrollContainer() && b.Style.OverflowY != css.OverflowClip {
		if hh, ok := ratioBorderH(b); ok {
			bp := b.border.V() + b.padding.V()
			lo, hi := l.minMaxH(b, cbH)
			rh := math.Max(0, fc.ClampSize(hh, lo, hi)-bp)
			c.ContentH = fc.Indefinite
			c.MinH = math.Max(c.MinH, rh)
		}
	}
	items := l.fcItems(b)
	res := grid.Layout(c, items)
	l.setGridResult(b, res) // gridmem.go
	l.finishFC(b, res, cbH, forcedH, false)
	// Relative offsets of grid items resolve against their grid area
	// (passed as cbW/cbH to item.Layout), not the grid container's box.
	cw := b.contentW()
	ch := b.contentH()
	if h, ok := l.definiteContentH(b, cbH, forcedH); ok {
		ch = h
	}
	for _, raw := range items {
		it := raw.(*item)
		aw, ah := cw, ch
		if it.hasLast {
			if it.lastCBW >= 0 {
				aw = it.lastCBW
			}
			if it.lastCBH >= 0 {
				ah = it.lastCBH
			}
		}
		l.applyRelative(it.b, aw, ah)
	}
}

func (l *lctx) finishFC(b *Box, res fc.ContainerResult, cbH, forcedH float64, applyRel bool) {
	b.H = l.usedHeight(b, res.ContentH, cbH, forcedH)
	if !math.IsNaN(res.Baseline) {
		b.baseline = b.contentY() + res.Baseline
		b.hasBase = true
		b.lastOff = 0
		if !math.IsNaN(res.LastBaseline) {
			b.lastOff = res.LastBaseline - res.Baseline
		}
	} else if !math.IsNaN(res.LastBaseline) {
		b.baseline = b.contentY() + res.LastBaseline
		b.hasBase = true
		b.lastOff = 0
	}
	if !applyRel {
		return
	}
	cw := b.contentW()
	ch := -1.0
	if h, ok := l.definiteContentH(b, cbH, forcedH); ok {
		ch = h
	} else {
		ch = b.contentH()
	}
	for _, k := range b.Kids {
		if !k.abspos {
			l.applyRelative(k, cw, ch)
		}
	}
}

// ---------------------------------------------------------------------------
// tables

type tableResult struct {
	res table.Result
}

func tableGrid(w *Box) *Box {
	for _, c := range w.Kids {
		if c.kind == kindTable {
			return c
		}
	}
	return nil
}

type cellItem struct {
	item
	gx, gy float64
}

func (c *cellItem) SetCollapsedBorder(e fc.Edges) {
	c.b.border = e
	c.b.collapsedBorder = true
}

func (c *cellItem) ShiftContent(dy float64) {
	b := c.b
	delta := dy - b.cellShift()
	b.setCellShift(dy)
	if delta == 0 {
		return
	}
	shiftContent(b, delta)
	assignDirty(b) // its cached layout entry stays: assign must see the move
}

func (c *cellItem) SetPosition(x, y float64) { c.gx, c.gy = x, y }

func (c *cellItem) Layout(w, h, cbW, cbH float64) fc.Result {
	// layoutInside resets cellShift when it positions the content anew; a
	// cached layout keeps the content (and the shift already applied), so
	// resetting here would apply vertical-align twice
	if h < 0 {
		prev := c.l.measuringCell
		c.l.measuringCell = c.b
		defer func() { c.l.measuringCell = prev }()
	}
	return c.item.Layout(w, h, cbW, cbH)
}

// shiftContent moves the content of b down by dy. Line fragments are in
// IFC-root coordinates; non-atomic inline boxes and text boxes are
// positioned relative to the IFC root and are not moved themselves, but
// atomic inlines, floats and abspos boxes inside them are.
func shiftContent(b *Box, dy float64) {
	var shiftKids func(p *Box, depth int)
	shiftKids = func(p *Box, depth int) {
		for _, k := range p.Kids {
			if (k.kind == kindInline || k.kind == kindText) && depth < maxBoxDepth {
				shiftKids(k, depth+1)
				continue
			}
			k.Y += dy
		}
	}
	shiftKids(b, 0)
	for _, ln := range b.lines {
		ln.y += dy
		ln.baseline += dy
		for _, f := range ln.frags {
			f.y += dy
			f.baseline += dy
		}
	}
	if b.marker() != nil {
		b.marker().Y += dy
	}
	b.baseline += dy
}

type rectBox struct {
	b              *Box
	gx, gy, gw, gh float64
	set            bool
}

func (r *rectBox) SetRect(x, y, w, h float64) { r.gx, r.gy, r.gw, r.gh, r.set = x, y, w, h, true }

type tableBuild struct {
	cells  []*cellItem
	rows   []*rectBox
	groups []*rectBox
	cols   []*Box // col boxes per column index
}

// buildTable converts a table grid box's children to table.Table.
func (l *lctx) buildTable(g *Box) (*table.Table, *tableBuild) {
	t := &table.Table{Style: g.Style}
	tb := &tableBuild{}
	for _, c := range g.Kids {
		switch c.kind {
		case kindColGroup:
			n := 0
			for _, col := range c.Kids {
				if col.kind != kindCol {
					continue
				}
				for s := 0; s < int(col.colSpan) && len(t.Columns) < 20000; s++ {
					t.Columns = append(t.Columns, table.Column{Style: col.Style, GroupStyle: c.Style})
					tb.cols = append(tb.cols, col)
					n++
				}
			}
			if n == 0 {
				for s := 0; s < int(c.colSpan) && len(t.Columns) < 20000; s++ {
					t.Columns = append(t.Columns, table.Column{GroupStyle: c.Style})
					tb.cols = append(tb.cols, nil)
				}
			}
		case kindCol:
			for s := 0; s < int(c.colSpan) && len(t.Columns) < 20000; s++ {
				t.Columns = append(t.Columns, table.Column{Style: c.Style})
				tb.cols = append(tb.cols, c)
			}
		case kindRowGroup:
			rg := table.RowGroup{Style: c.Style}
			switch c.Style.Display.Inner {
			case css.DisplayTableHeaderGroup:
				rg.Kind = table.Header
			case css.DisplayTableFooterGroup:
				rg.Kind = table.Footer
			}
			gp := &rectBox{b: c}
			rg.Box = gp
			tb.groups = append(tb.groups, gp)
			for _, r := range c.Kids {
				if r.kind != kindRow {
					continue
				}
				rp := &rectBox{b: r}
				tb.rows = append(tb.rows, rp)
				row := table.Row{Box: rp, Style: r.Style}
				for _, cell := range r.Kids {
					if cell.kind != kindCell {
						continue
					}
					ci := &cellItem{item: item{l: l, b: cell}}
					cell.collapsedBorder = false
					tb.cells = append(tb.cells, ci)
					cs, rs := int(cell.colSpan), int(cell.rowSpan)
					if cs < 1 {
						cs = 1
					}
					row.Cells = append(row.Cells, table.Slot{Cell: ci, ColSpan: cs, RowSpan: rs})
				}
				rg.Rows = append(rg.Rows, row)
			}
			t.Groups = append(t.Groups, rg)
		}
	}
	return t, tb
}

// tableWrapperWidth computes the border-box width of a table wrapper box
// (= the grid box width, at least the captions' min-content widths).
func (l *lctx) tableWrapperWidth(w *Box, cbW, avail float64) float64 {
	g := tableGrid(w)
	if g == nil {
		return 0
	}
	t, _ := l.buildTable(g)
	width := table.Width(t, cbW, math.Max(0, avail-w.margin.H()))
	for _, c := range w.Kids {
		if c.kind == kindTable {
			continue
		}
		cmn, _ := l.contribution(c, cbW)
		width = math.Max(width, cmn)
	}
	return clampf(width)
}

// layoutTableWrapper lays out the captions and grid box of a table wrapper
// whose width has been determined. forcedH >= 0 forces the wrapper's target
// height (flex/grid stretched or flexed height).
func (l *lctx) layoutTableWrapper(w *Box, cbH, forcedH float64) {
	g := tableGrid(w)
	y := 0.0
	if g == nil {
		w.H = 0
		return
	}
	cbW := w.lastCBW
	t, tb := l.buildTable(g)
	isFlexItem := w.Parent != nil && w.Parent.kind == kindFlex && !w.abspos
	if isFlexItem {
		t.HasForcedWidth = true
		t.ForcedWidth = w.W
	}
	captionsH := 0.0
	for _, c := range w.Kids {
		if c.kind != kindTable && !c.abspos {
			cmn, _ := l.contribution(c, cbW)
			t.MinWidth = math.Max(t.MinWidth, cmn)
			if forcedH >= 0 || isFlexItem {
				l.resolveEdges(c, w.W)
				c.W = l.blockWidth(c, w.W, w.W)
				c.X = c.margin.Left
				l.layoutInside(c, nil, 0, 0, -1, -1)
				captionsH += c.margin.Top + c.H + c.margin.Bottom
			}
		}
	}
	if forcedH >= 0 {
		t.HasForcedHeight = true
		t.ForcedHeight = math.Max(0, forcedH-captionsH)
	}
	l.resolveEdges(g, math.Max(cbW, 0))
	// The enclosing cell only needs the grid size and baseline. Its
	// final layout will size the nested cells at the used height.
	t.MeasureOnly = l.measuringCell != nil && w.Parent == l.measuringCell && !l.overBudget()
	res := table.Layout(t, cbW, cbH, w.W)
	g.W, g.H = res.Width, res.Height
	g.rareData().tableRes = &tableResult{res: res}
	// positions: groups/rows relative to their parents
	for _, gp := range tb.groups {
		gp.b.X, gp.b.Y, gp.b.W, gp.b.H = gp.gx, gp.gy, gp.gw, gp.gh
	}
	for _, rp := range tb.rows {
		p := rp.b.Parent
		rp.b.X, rp.b.Y, rp.b.W, rp.b.H = rp.gx-p.X, rp.gy-p.Y, rp.gw, rp.gh
	}
	for _, ci := range tb.cells {
		r := ci.b.Parent
		gx, gy := r.X, r.Y
		if r.Parent != nil && r.Parent != g {
			gx += r.Parent.X
			gy += r.Parent.Y
		}
		ci.b.X, ci.b.Y = ci.gx-gx, ci.gy-gy
	}
	for i, col := range tb.cols {
		if col == nil || i >= len(res.ColX) {
			continue
		}
		if col.W == 0 || col.mm == nil || col.mm.gen != -2 {
			col.X, col.W = res.ColX[i], res.ColW[i]
			col.Y, col.H = 0, res.Height
			if col.mm == nil {
				col.mm = &mmCache{}
			}
			col.mm.gen = -2
		} else {
			x1 := math.Max(col.X+col.W, res.ColX[i]+res.ColW[i])
			col.X = math.Min(col.X, res.ColX[i])
			col.W = x1 - col.X
		}
	}
	for _, c := range g.Kids {
		if c.kind == kindCol && c.mm != nil {
			c.mm.gen = 0
		}
		if c.kind == kindColGroup {
			var gg geom4
			for _, col := range c.Kids {
				if col.kind != kindCol {
					// not laid out (e.g. ::before of a colgroup): no stale
					// geometry from an earlier layout (incremental.go)
					col.X, col.Y, col.W, col.H = 0, 0, 0, 0
				}
				if col.mm != nil {
					col.mm.gen = 0
				}
				gg = gg.union(geom4{col.X, col.Y, col.X + col.W, col.Y + col.H})
			}
			c.X, c.Y, c.W, c.H = gg.x0, gg.y0, gg.x1-gg.x0, gg.y1-gg.y0
			for _, col := range c.Kids {
				col.X -= c.X
			}
		}
	}
	if !math.IsNaN(res.Baseline) {
		g.baseline = res.Baseline
		g.hasBase = true
	}
	// captions and grid stacked
	for _, c := range w.Kids {
		if c.kind == kindTable {
			c.X = 0
			c.Y = y
			y += c.H
			if c.hasBase {
				w.baseline = c.Y + c.baseline
				w.hasBase = true
			}
			continue
		}
		if c.abspos {
			c.setStatic(0, y)
			l.registerAbs(c)
			continue
		}
		if !(forcedH >= 0 || isFlexItem) {
			l.resolveEdges(c, w.W)
			c.W = l.blockWidth(c, w.W, w.W)
			c.X = c.margin.Left
			l.layoutInside(c, nil, 0, 0, -1, -1)
			captionsH += c.margin.Top + c.H + c.margin.Bottom
		}
		y += c.margin.Top
		c.Y = y
		y += c.H + c.margin.Bottom
	}
	// center the grid box when captions are wider
	g.X = 0
	w.H = y
	w.autoH = clampf(captionsH + res.ContentHeight)
	if l.isAbsCB(g) {
		l.layoutAbsFor(g)
	}
}
