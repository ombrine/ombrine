// Package grid implements CSS Grid Layout Level 2 on top of the
// formatting-context contract in package layout/fc.
//
// Supported: explicit grids from grid-template-rows/columns (fixed,
// percentage, fr, auto, min-content, max-content, minmax(), fit-content(),
// repeat() with integer counts and auto-fill/auto-fit, line names) and
// grid-template-areas; line-based, named-line, span and auto placement
// (row/column, sparse/dense, order-modified document order); implicit
// tracks sized by grid-auto-rows/columns; the track sizing algorithm
// (§11); gaps; content distribution (justify/align-content); self
// alignment (justify/align-self incl. baseline and auto margins); rtl;
// subgrids (subgrid.go).
package grid

import (
	"math"
	"sort"

	"browser/css"
	"browser/layout/fc"
)

// Layout lays out the in-flow items of a grid container (absolutely
// positioned children are excluded by the caller) and positions them with
// SetPosition (border-box coordinates of the container, i.e. including
// c.OffsetX/OffsetY). Items are given in DOM order; auto-placement uses order-modified document order.
func Layout(c fc.Container, items []fc.Item) fc.ContainerResult {
	g := newGrid(c, items, false)
	defer c.Tracks.Put(g.taken)
	return g.layout()
}

// IntrinsicWidths returns the min-content and max-content widths of the
// container's content box (c.ContentW is ignored).
func IntrinsicWidths(c fc.Container, items []fc.Item) (minContent, maxContent float64) {
	g := newGrid(c, items, true)
	defer c.Tracks.Put(g.taken)
	ax := g.colAxItems()
	mn := g.sizeCols(ax, cMinContent, -1, false)
	mx := g.sizeCols(ax, cMaxContent, -1, false)
	mn = fc.Clamp(math.Max(0, mn))
	mx = fc.Clamp(math.Max(mn, mx))
	return mn, mx
}

// gItem is a grid item with its placement and per-call caches.
type gItem struct {
	it fc.Item
	cs *css.ComputedStyle

	r0, r1, c0, c1 int // line coordinates during placement, track indices after

	pctPad       bool
	cwHave       bool
	cwKey        float64
	cwMin, cwMax float64

	jk, ak       alignKind // resolved justify-self / align-self
	jSafe, aSafe bool

	// final layout
	w, h  float64
	m     fc.Edges
	autoM [4]bool
	res   fc.Result
	x, y  float64 // content-box relative, physical
	areaY float64
	areaH float64

	// subgrids (subgrid.go)
	sub              fc.SubgridItem // non-nil: the item is a subgrid
	subItems         []fc.Item
	subCols, subRows bool // its subgridded axes
	flip             bool // its inline direction is opposite to ours
}

type grid struct {
	c         fc.Container
	cs        *css.ComputedStyle
	rtl       bool
	intrinsic bool

	items      []*gItem
	colT, rowT *axisTemplate
	colGap     float64
	rowGap     float64

	cols, rows       []track
	colBase, rowBase int // explicit-relative line index of track 0

	// subgrids (subgrid.go)
	sg               *fc.Subgrid      // tracks inherited from the parent grid
	subCols, subRows bool             // own axes adopted from the parent
	depth            int              // subgrid nesting depth
	colPos           []float64        // column positions once resolved
	baseMax          map[bkey]float64 // row baseline-sharing groups incl. subgrid items

	taken int // tracks reserved in c.Tracks
}

// minLim is the smallest line clamp a grid gets when its tracks do not fit
// in its fc.TrackMeter.
const minLim = 16

// bkey identifies a row baseline-sharing group: the row of single-row
// items aligned by their first or last baseline.
type bkey struct {
	row  int
	last bool
}

// bEntry is a baseline-aligned item's offset in its group (first: from
// the row start to its baseline; last: from its baseline to the row end).
type bEntry struct {
	idx int // index into the row contributions
	key bkey
	v   float64
}

func finiteOr(v, def float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return v
}

func sanitizeContainer(c fc.Container) fc.Container {
	c.ContentW = math.Max(0, fc.Clamp(c.ContentW))
	if !(c.ContentH >= 0) {
		c.ContentH = fc.Indefinite
	} else {
		c.ContentH = fc.Clamp(c.ContentH)
	}
	if !(c.MinH >= 0) {
		c.MinH = 0
	}
	c.MinH = fc.Clamp(c.MinH)
	if math.IsNaN(c.MaxH) || c.MaxH < 0 {
		c.MaxH = inf
	}
	if !math.IsInf(c.MaxH, 1) {
		c.MaxH = fc.Clamp(c.MaxH)
	}
	c.OffsetX = fc.Clamp(c.OffsetX)
	c.OffsetY = fc.Clamp(c.OffsetY)
	return c
}

func hasPctPadding(cs *css.ComputedStyle) bool {
	for _, l := range [4]css.Length{cs.PaddingTop, cs.PaddingRight, cs.PaddingBottom, cs.PaddingLeft} {
		if l.HasPercent() {
			return true
		}
	}
	return false
}

// styleWidthSpace approximates the container's definite width / min / max
// from its own style (and any resolved container block sizes c.ContentH /
// MinH / MaxH) for auto-repeat counts during intrinsic sizing, transferring
// block-axis constraints through any preferred aspect-ratio (CSS Sizing 4 §5.1).
func styleWidthSpace(cs *css.ComputedStyle, c fc.Container) (avail, minA, maxA float64) {
	bp := fc.BorderPadding(cs, -1)
	bpH, bpV := bp.H(), bp.V()
	conv := func(l css.Length, bpx float64) (float64, bool) {
		if l.Unit != css.UnitPx {
			return 0, false
		}
		v := math.Max(0, fc.Clamp(l.Value))
		if cs.BoxSizing == css.BoxSizingBorderBox {
			v = math.Max(0, v-bpx)
		}
		return v, true
	}
	avail, minA, maxA = -1, 0, inf
	if v, ok := conv(cs.Width, bpH); ok {
		avail = v
	}
	if v, ok := conv(cs.MaxWidth, bpH); ok {
		maxA = v
	}
	if v, ok := conv(cs.MinWidth, bpH); ok {
		minA = v
	}
	if r := cs.AspectRatio.Ratio; validRatio(r) {
		xfer := func(h float64) float64 {
			if cs.BoxSizing == css.BoxSizingBorderBox {
				return math.Max(0, fc.Clamp((h+bpV)*r-bpH))
			}
			return math.Max(0, fc.Clamp(h*r))
		}
		if avail < 0 {
			if c.ContentH >= 0 {
				avail = xfer(c.ContentH)
			} else if h, ok := conv(cs.Height, bpV); ok {
				avail = xfer(h)
			}
		}
		if c.MinH > 0 {
			if w := xfer(c.MinH); w > minA {
				minA = w
			}
		} else if h, ok := conv(cs.MinHeight, bpV); ok {
			if w := xfer(h); w > minA {
				minA = w
			}
		}
		if !math.IsInf(c.MaxH, 1) {
			if w := xfer(c.MaxH); w < maxA {
				maxA = w
			}
		} else if h, ok := conv(cs.MaxHeight, bpV); ok {
			if w := xfer(h); w < maxA {
				maxA = w
			}
		}
	}
	return
}

func newGrid(c fc.Container, items []fc.Item, intrinsic bool) *grid {
	c = sanitizeContainer(c)
	cs := c.Style
	if cs == nil {
		cs = css.InitialStyle()
	}
	g := &grid{c: c, cs: cs, rtl: cs.Direction == css.DirectionRtl, intrinsic: intrinsic}
	if sg := c.Subgrid; sg != nil {
		g.sg, g.depth = sg, sg.Depth
		g.subCols = sg.Cols != nil && len(sg.Cols.Names) >= 2 && isSubgridList(cs.GridTemplateColumns)
		g.subRows = sg.Rows != nil && len(sg.Rows.Names) >= 2 && isSubgridList(cs.GridTemplateRows)
	}

	colAvail, colMin, colMax, colPct := c.ContentW, 0.0, inf, c.ContentW
	if intrinsic {
		colAvail, colMin, colMax = styleWidthSpace(cs, c)
		colPct = -1
		g.colGap = fc.Gap(cs.ColumnGap, -1)
	} else {
		g.colGap = fc.Gap(cs.ColumnGap, c.ContentW)
	}
	g.rowGap = fc.Gap(cs.RowGap, c.ContentH)
	// a subgrid's normal gap is its parent's (§9)
	if g.subCols && cs.ColumnGap.IsNormal() {
		g.colGap = g.sg.Cols.Gap
	}
	if g.subRows && cs.RowGap.IsNormal() {
		g.rowGap = g.sg.Rows.Gap
	}

	g.items = make([]*gItem, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		st := it.Style()
		if st == nil {
			st = css.InitialStyle()
		}
		gi := &gItem{it: it, cs: st, pctPad: hasPctPadding(st)}
		if g.depth < maxSubgridDepth && (isSubgridList(st.GridTemplateColumns) || isSubgridList(st.GridTemplateRows)) {
			if si, ok := it.(fc.SubgridItem); ok {
				if kids, ok := si.SubgridItems(); ok {
					gi.sub, gi.subItems = si, kids
					gi.subCols, gi.subRows = isSubgridList(st.GridTemplateColumns), isSubgridList(st.GridTemplateRows)
					gi.flip = (st.Direction == css.DirectionRtl) != g.rtl
				}
			}
		}
		g.items = append(g.items, gi)
	}
	// order-modified document order
	sort.SliceStable(g.items, func(i, j int) bool { return g.items[i].cs.Order < g.items[j].cs.Order })

	// The explicit grid and placement, at the line clamp that fits in the
	// track meter (fc.TrackMeter): the grids nested in each other's items
	// share it.
	var rowBase, rowEnd, colBase, colEnd int
	for lim := maxLine; ; {
		nca, ca := areaLinesFor(cs.GridTemplateAreas, true, lim)
		nra, ra := areaLinesFor(cs.GridTemplateAreas, false, lim)
		if g.subCols {
			g.colT = buildSubgridTemplate(cs.GridTemplateColumns, g.sg.Cols.Names, ca)
		} else {
			g.colT = buildTemplate(cs.GridTemplateColumns, cs.GridAutoColumns, nca, ca, templateSpace{
				avail: colAvail, minAvail: colMin, maxAvail: colMax, pctBase: colPct, gap: g.colGap, lim: lim})
		}
		if g.subRows {
			g.rowT = buildSubgridTemplate(cs.GridTemplateRows, g.sg.Rows.Names, ra)
		} else {
			g.rowT = buildTemplate(cs.GridTemplateRows, cs.GridAutoRows, nra, ra, templateSpace{
				avail: c.ContentH, minAvail: c.MinH, maxAvail: c.MaxH, pctBase: c.ContentH, gap: g.rowGap, lim: lim})
		}

		g.place()
		g.clampToSubgrid()

		rowBase, rowEnd = 0, g.rowT.nExplicit
		colBase, colEnd = 0, g.colT.nExplicit
		for _, it := range g.items {
			rowBase, rowEnd = min(rowBase, it.r0), max(rowEnd, it.r1)
			colBase, colEnd = min(colBase, it.c0), max(colEnd, it.c1)
		}
		need := (colEnd - colBase) + (rowEnd - rowBase)
		if c.Tracks.Take(need) {
			g.taken = need
			break
		}
		if lim <= minLim {
			c.Tracks.Force(need)
			g.taken = need
			break
		}
		// at most 2*lim tracks per axis
		lim = max(minLim, min(lim/2, c.Tracks.Room()/4))
	}
	g.cols = make([]track, colEnd-colBase)
	for i := range g.cols {
		g.cols[i] = makeTrack(g.colT.sizeAt(i+colBase), colPct)
	}
	g.rows = make([]track, rowEnd-rowBase)
	for i := range g.rows {
		g.rows[i] = makeTrack(g.rowT.sizeAt(i+rowBase), c.ContentH)
	}
	for _, it := range g.items {
		it.r0 -= rowBase
		it.r1 -= rowBase
		it.c0 -= colBase
		it.c1 -= colBase
	}
	g.colBase, g.rowBase = colBase, rowBase
	g.collapse(g.cols, g.colT, colBase, true)
	g.collapse(g.rows, g.rowT, rowBase, false)

	for _, it := range g.items {
		it.jk, it.jSafe = g.resolveJustify(it)
		it.ak, it.aSafe = g.resolveAlign(it)
		// an item whose block size depends on an intrinsic or flexible
		// row it spans does not take part in baseline alignment (CSS
		// Grid §11.5 step 1 note; Align §9.3): its fallback applies
		if (it.ak == alBaseline || it.ak == alLastBaseline) && g.baselineCyclic(it) {
			if it.ak == alBaseline {
				it.ak = alStart
			} else {
				it.ak = alEnd
			}
		}
		// a subgrid is stretched in its subgridded axes (§9)
		if it.subCols {
			it.jk, it.jSafe = alStretch, false
		}
		if it.subRows {
			it.ak, it.aSafe = alStretch, false
		}
	}
	return g
}

// collapse marks empty auto-fit tracks as collapsed.
func (g *grid) collapse(tr []track, t *axisTemplate, base int, cols bool) {
	if !t.autoFit || t.repStart < 0 || t.repEnd <= t.repStart {
		return
	}
	diff := make([]int, len(tr)+1)
	for _, it := range g.items {
		a, b := it.r0, it.r1
		if cols {
			a, b = it.c0, it.c1
		}
		diff[a]++
		diff[b]--
	}
	occ := make([]bool, len(tr))
	run := 0
	for i := range tr {
		run += diff[i]
		occ[i] = run > 0
	}
	for coord := t.repStart; coord < t.repEnd; coord++ {
		i := coord - base
		if i >= 0 && i < len(tr) && !occ[i] {
			tr[i].collapsed = true
		}
	}
}

func (g *grid) contentWidths(it *gItem, cbW float64) (float64, float64) {
	if !it.pctPad {
		cbW = fc.Indefinite
	}
	if it.cwHave && it.cwKey == cbW {
		return it.cwMin, it.cwMax
	}
	var mn, mx float64
	if it.subRows && !it.subCols {
		mn, mx = g.rowSubgridWidths(it, cbW)
	} else {
		mn, mx = it.it.ContentWidths(cbW)
	}
	mn = math.Max(0, fc.Clamp(mn))
	mx = math.Max(mn, fc.Clamp(mx))
	it.cwHave, it.cwKey, it.cwMin, it.cwMax = true, cbW, mn, mx
	return mn, mx
}

func scrollable(o css.Overflow) bool {
	return o == css.OverflowHidden || o == css.OverflowScroll || o == css.OverflowAuto
}

// ratioWidth converts a border-box height to a border-box width through
// the aspect ratio (which applies to the box-sizing box).
func ratioWidth(cs *css.ComputedStyle, h, ratio, bpH, bpV float64) float64 {
	if cs.BoxSizing == css.BoxSizingBorderBox {
		return fc.Clamp(h * ratio)
	}
	return fc.Clamp(math.Max(0, h-bpV)*ratio + bpH)
}

func validRatio(r float64) bool { return r > 0 && !math.IsInf(r, 0) }

// defRowAreaH returns the definite block size of it's grid area when every
// row track it spans has a definite fixed size, or fc.Indefinite otherwise.
func (g *grid) defRowAreaH(it *gItem) float64 {
	if it.r0 < 0 || it.r1 <= it.r0 || it.r1 > len(g.rows) {
		return fc.Indefinite
	}
	sum := 0.0
	nonCol := 0
	for r := it.r0; r < it.r1; r++ {
		t := &g.rows[r]
		if t.collapsed {
			continue
		}
		if t.minK != kFixed || t.maxK != kFixed {
			return fc.Indefinite
		}
		sum += math.Max(t.minV, t.maxV)
		nonCol++
	}
	if nonCol > 1 {
		if g.c.ContentH < 0 && g.cs.RowGap.HasPercent() {
			return fc.Indefinite
		}
		sum += g.rowGap * float64(nonCol-1)
	}
	return fc.Clamp(sum)
}

// itemTransferredHeight returns the border-box height to transfer through
// an item's aspect-ratio when width is auto: from a definite height, or
// from stretching into a definite areaH (when stretch is true).
func (g *grid) itemTransferredHeight(it *gItem, areaH, bpV float64, m fc.Edges, auto [4]bool, stretch bool) (float64, bool) {
	cs := it.cs
	if h, ok := fc.Height(cs, areaH, bpV); ok {
		lo2, hi2 := fc.MinMaxHeight(cs, areaH, bpV)
		return fc.ClampSize(h, lo2, hi2), true
	}
	if stretch && areaH >= 0 && cs.Height.IsAuto() && it.ak == alStretch && !auto[0] && !auto[2] {
		lo2, hi2 := fc.MinMaxHeight(cs, areaH, bpV)
		return fc.ClampSize(math.Max(0, areaH-m.V()), lo2, hi2), true
	}
	return 0, false
}

// colAxItems computes column-axis contributions (§11.5 / §6.6).
func (g *grid) colAxItems() []axItem {
	return g.colAxItemsWith(g.defRowAreaH)
}

func (g *grid) colAxItemsWith(rowAreaH func(*gItem) float64) []axItem {
	out := make([]axItem, len(g.items))
	for k, it := range g.items {
		if it.subCols {
			// a subgrid is empty for sizing its subgridded axis: its
			// items contribute instead (adoptCols)
			out[k] = axItem{s: it.c0, e: it.c0, minSpec: -1}
			continue
		}
		cs := it.cs
		bp := fc.BorderPadding(cs, -1)
		bpH := bp.H()
		m, auto := fc.Margins(cs, -1)
		mh := m.H()
		rowH := rowAreaH(it)
		lo, hi := fc.MinMaxWidth(cs, -1, bpH)
		if _, kw := contentKeywordSize(cs.MinWidth, 0, 0); kw {
			// min-width: min-content / max-content / fit-content
			mn, mx := g.contentWidths(it, fc.Indefinite)
			lk, _ := contentKeywordSize(cs.MinWidth, mn, mx)
			lo = math.Max(lk, bpH)
		}
		a := axItem{s: it.c0, e: it.c1, bpm: mh + bpH, minSpec: -1, autoOK: !scrollable(cs.OverflowX)}
		w, ok := fc.Width(cs, -1, bpH)
		if !ok && cs.Width.IsAuto() {
			if r := it.it.AspectRatio(); validRatio(r) {
				if h, ok2 := g.itemTransferredHeight(it, rowH, bp.V(), m, auto, true); ok2 {
					w, ok = ratioWidth(cs, h, r, bpH, bp.V()), true
				}
			}
		}
		if ok {
			w = fc.ClampSize(w, lo, hi)
			if cs.MaxWidth.HasPercent() {
				if cw, okC := fc.CompressedMinContent(it.it); okC {
					// Compressible replaced element with a definite width
					// and percentage max-width (CSS Sizing 3 §5.2.2): its
					// min-content contribution is compressed so an auto
					// track does not grow past the container's available size.
					mn := fc.ClampSize(math.Min(cw, w), lo, hi)
					a.minC, a.maxC = mn+mh, w+mh
					a.sugg = a.minC
				} else {
					a.minC, a.maxC = w+mh, w+mh
					a.sugg = a.minC
					a.prefFixed = true
				}
			} else {
				a.minC, a.maxC = w+mh, w+mh
				a.sugg = a.minC
				a.prefFixed = true
			}
		} else {
			var mn, mx float64
			if rowH >= 0 && !it.subRows {
				mn, mx = fc.ContentWidthsH(it.it, fc.Indefinite, rowH)
				mn = math.Max(0, fc.Clamp(mn))
				mx = math.Max(mn, fc.Clamp(mx))
			} else {
				mn, mx = g.contentWidths(it, fc.Indefinite)
			}
			if cw, ok := fc.CompressedMinContent(it.it); ok {
				// compressible replaced element (CSS Sizing 3 §5.2.2):
				// both its min-content contribution and its content size
				// suggestion are compressed (Blink, Gecko)
				mn = math.Min(cw, mx)
			}
			switch cs.Width.Unit {
			case css.UnitMinContent:
				mx = mn
			case css.UnitMaxContent:
				mn = mx
			}
			a.minC = fc.ClampSize(mn, lo, hi) + mh
			a.maxC = fc.ClampSize(mx, lo, hi) + mh
			a.sugg = math.Max(math.Min(mn, hi), bpH) + mh
			switch cs.Width.Unit {
			case css.UnitMinContent, css.UnitMaxContent, css.UnitFitContent:
				// a preferred size that neither behaves as auto nor
				// depends on the grid area: the minimum contribution is
				// the min-content contribution (§6.6)
				a.prefFixed = true
			}
		}
		if !cs.MinWidth.IsAuto() {
			a.minSpec = lo + mh
		}
		out[k] = a
	}
	return g.adoptCols(out)
}

// contentKeywordSize resolves a min-content, max-content or fit-content
// size keyword l from the item's border-box min-/max-content widths
// (fit-content under an indefinite available size is max-content).
func contentKeywordSize(l css.Length, mn, mx float64) (float64, bool) {
	switch l.Unit {
	case css.UnitMinContent:
		return mn, true
	case css.UnitMaxContent, css.UnitFitContent:
		return mx, true
	}
	return 0, false
}

// sizeCols runs column sizing and returns the total size (tracks + gaps).
func (g *grid) sizeCols(ax []axItem, constraint int, avail float64, stretch bool) float64 {
	s := &sizer{tr: g.cols, items: ax, gap: g.colGap, constraint: constraint, avail: avail, minAvail: 0, maxAvail: inf}
	s.run(stretch)
	return s.sumBase() + s.totalGaps()
}

func isStretchContent(a css.Alignment) bool {
	return a.Keyword == css.AlignKeywordNormal || a.Keyword == css.AlignKeywordStretch
}

// resolveCols sizes the columns (or adopts a column subgrid's tracks)
// and returns their logical positions.
func (g *grid) resolveCols() []float64 {
	if g.givenCols() {
		g.colPos = adoptTracks(g.cols, g.sg.Cols, g.colGap)
		return g.colPos
	}
	ax := g.colAxItems()
	g.sizeCols(ax, cLayout, g.c.ContentW, isStretchContent(g.cs.JustifyContent))
	g.colPos = trackPositions(g.cols, g.colGap, g.c.ContentW, g.cs.JustifyContent, true, g.rtl)
	return g.colPos
}

// rowAxItems computes the row-axis contributions of the items, measured
// at their column-area widths; the items of row subgrids are adopted.
func (g *grid) rowAxItems(colPos []float64) ([]axItem, []bEntry) {
	rax := make([]axItem, len(g.items))
	var ents []bEntry
	for k, it := range g.items {
		cs := it.cs
		if it.subRows {
			rax[k] = axItem{s: it.r0, e: it.r0, minSpec: -1}
			continue
		}
		areaW := areaSize(g.cols, colPos, it.c0, it.c1)
		w := g.itemWidth(it, areaW, g.defRowAreaH(it))
		g.setSubgrid(it, colPos, nil)
		res := it.it.Layout(w, fc.Indefinite, areaW, fc.Indefinite)
		h := math.Max(0, fc.Clamp(res.Height))
		bpV := fc.BorderPadding(cs, areaW).V()
		m, _ := fc.Margins(cs, areaW)
		mv := m.V()
		lo, _ := fc.MinMaxHeight(cs, -1, bpV)
		a := axItem{s: it.r0, e: it.r1, minC: h + mv, maxC: h + mv, sugg: h + mv, bpm: mv + bpV,
			minSpec: -1, autoOK: !scrollable(cs.OverflowY)}
		if _, ok := fc.Height(cs, -1, bpV); ok {
			a.prefFixed = true
		}
		if !cs.MinHeight.IsAuto() {
			a.minSpec = lo + mv
		}
		rax[k] = a
		if it.r1-it.r0 == 1 {
			base, last := synthBaselines(it.ak, finiteOr(res.Baseline, math.NaN()), finiteOr(res.LastBaseline, math.NaN()), h, g.c.CentralBaseline)
			switch {
			case it.ak == alBaseline && !math.IsNaN(base):
				ents = append(ents, bEntry{k, bkey{it.r0, false}, m.Top + base})
			case it.ak == alLastBaseline && !math.IsNaN(last):
				ents = append(ents, bEntry{k, bkey{it.r0, true}, h - last + m.Bottom})
			}
		}
	}
	for _, it := range g.items {
		if it.subRows {
			rax, ents = g.adoptRows(rax, ents, it, colPos)
		}
	}
	return rax, ents
}

func (g *grid) layout() fc.ContainerResult {
	c := g.c
	// 1. Columns.
	var colAx1 []axItem
	var colPos []float64
	if g.givenCols() {
		colPos = g.resolveCols()
	} else {
		colAx1 = g.colAxItems()
		g.sizeCols(colAx1, cLayout, g.c.ContentW, isStretchContent(g.cs.JustifyContent))
		colPos = trackPositions(g.cols, g.colGap, g.c.ContentW, g.cs.JustifyContent, true, g.rtl)
		g.colPos = colPos
	}

	// 2. Rows, measuring items at their column-area widths.
	sizeRowsPass := func(cPos []float64) ([]float64, float64) {
		ch := c.ContentH
		if g.givenRows() {
			rp := adoptTracks(g.rows, g.sg.Rows, g.rowGap)
			g.inheritBaselines()
			if ch < 0 {
				ch = fc.Clamp(math.Max(0, g.sg.Rows.End[len(g.rows)-1]))
			}
			return rp, ch
		}
		g.baseMax = nil
		rax, ents := g.rowAxItems(cPos)
		g.baselineShims(rax, ents)
		maxA := c.MaxH
		if maxA < c.MinH {
			maxA = c.MinH
		}
		rs := &sizer{tr: g.rows, items: rax, gap: g.rowGap, constraint: cLayout, avail: c.ContentH, minAvail: c.MinH, maxAvail: maxA}
		rs.run(isStretchContent(g.cs.AlignContent))
		sumRows := rs.sumBase() + rs.totalGaps()
		if ch < 0 {
			ch = fc.Clamp(fc.ClampSize(sumRows, c.MinH, c.MaxH))
			pct := g.resolvePctRows(ch)
			if pct || g.needsFlexRowSecondPass(ch, sumRows) {
				// percentage rows behaved as auto for the intrinsic height and
				// now resolve against it (CSS Grid §7.2.1); flexible rows with
				// an indefinite container height resolve in a second pass once
				// the container height is known (§11.7).
				rs = &sizer{tr: g.rows, items: rax, gap: g.rowGap, constraint: cLayout, avail: ch, minAvail: ch, maxAvail: ch}
				rs.run(isStretchContent(g.cs.AlignContent))
			}
		}
		return trackPositions(g.rows, g.rowGap, ch, g.cs.AlignContent, false, false), ch
	}
	rowPos, contentH := sizeRowsPass(colPos)

	// 2b. Re-resolve columns once if any item's inline contribution changed
	// once row sizes became known (CSS Grid §11.1 step 3).
	if !g.givenCols() && len(colAx1) > 0 && g.mayDependOnRowH() {
		colAx2 := g.colAxItemsWith(func(it *gItem) float64 {
			return areaSize(g.rows, rowPos, it.r0, it.r1)
		})
		changed := len(colAx2) != len(colAx1)
		if !changed {
			for i := range colAx1 {
				if math.Abs(colAx1[i].minC-colAx2[i].minC) > 1e-6 || math.Abs(colAx1[i].maxC-colAx2[i].maxC) > 1e-6 {
					changed = true
					break
				}
			}
		}
		if changed {
			oldCol := make([]float64, len(g.cols))
			for i := range g.cols {
				oldCol[i] = g.cols[i].base
			}
			g.sizeCols(colAx2, cLayout, g.c.ContentW, isStretchContent(g.cs.JustifyContent))
			colPos = trackPositions(g.cols, g.colGap, g.c.ContentW, g.cs.JustifyContent, true, g.rtl)
			g.colPos = colPos
			colMoved := false
			for i := range g.cols {
				if math.Abs(g.cols[i].base-oldCol[i]) > 1e-6 {
					colMoved = true
					break
				}
			}
			if colMoved && !g.givenRows() {
				// Rebuild initial row tracks before re-sizing rows so any
				// percentage rows start clean.
				for i := range g.rows {
					collapsed := g.rows[i].collapsed
					g.rows[i] = makeTrack(g.rowT.sizeAt(i+g.rowBase), c.ContentH)
					g.rows[i].collapsed = collapsed
				}
				g.rowGap = fc.Gap(g.cs.RowGap, c.ContentH)
				rowPos, contentH = sizeRowsPass(colPos)
			}
		}
	}

	// 3. Lay out and align items.
	for _, it := range g.items {
		g.layoutItem(it, colPos, rowPos)
	}
	g.alignBaselines()
	for _, it := range g.items {
		it.it.SetPosition(fc.Clamp(c.OffsetX+it.x), fc.Clamp(c.OffsetY+it.y))
	}
	first, last := g.containerBaselines()
	gridW, gridH := 0.0, 0.0
	if n := len(g.cols); n > 0 {
		if g.rtl {
			gridW = math.Max(0, g.c.ContentW-colPos[0])
		} else {
			gridW = math.Max(0, colPos[n-1]+g.cols[n-1].base)
		}
	}
	if m := len(g.rows); m > 0 {
		gridH = math.Max(0, rowPos[m-1]+g.rows[m-1].base)
	}
	return fc.ContainerResult{ContentH: contentH, Baseline: first, LastBaseline: last, AbsArea: g.absAreaFunc(colPos, rowPos),
		Columns: trackSizes(g.cols), Rows: trackSizes(g.rows),
		ColumnNames: lineNamesFor(g.colT, g.colBase, len(g.cols)), RowNames: lineNamesFor(g.rowT, g.rowBase, len(g.rows)),
		GridW: fc.Clamp(gridW), GridH: fc.Clamp(gridH)}
}

// lineNamesFor lists the track-list line names of the n+1 lines of n
// tracks starting at explicit coordinate base (implicit lines: none).
func lineNamesFor(t *axisTemplate, base, n int) [][]string {
	if len(t.lines) == 0 {
		return nil
	}
	out := make([][]string, n+1)
	for i := range out {
		if k := i + base; k >= 0 && k < len(t.lines) {
			out[i] = t.lines[k]
		}
	}
	return out
}

// mayDependOnRowH reports whether any item's column contribution could
// change once indefinite row track sizes become known (CSS Grid §11.1 step 3).
func (g *grid) mayDependOnRowH() bool {
	for _, it := range g.items {
		if it.subCols || g.defRowAreaH(it) >= 0 {
			continue
		}
		cs := it.cs
		if cs.Height.HasPercent() || cs.MinHeight.HasPercent() || cs.MaxHeight.HasPercent() ||
			it.it.IsReplaced() || validRatio(it.it.AspectRatio()) {
			return true
		}
	}
	return false
}

// needsFlexRowSecondPass reports whether flexible row tracks need a second
// sizing pass once an indefinite container height has been resolved: when
// the sum of flex factors is below 1 (findFr scales by max(flexSum, 1)) or
// the container's min/max height clamped sumRows.
func (g *grid) needsFlexRowSecondPass(contentH, sumRows float64) bool {
	hasFlex := false
	flexSum := 0.0
	for i := range g.rows {
		t := &g.rows[i]
		if !t.collapsed && t.maxK == kFlex {
			hasFlex = true
			flexSum += t.flex
		}
	}
	return hasFlex && (flexSum < 1 || math.Abs(contentH-sumRows) > 1e-6)
}

// resolvePctRows rebuilds the row tracks whose sizing functions hold
// percentages against the now known content height h, and the row gap if
// it is a percentage. It reports whether anything changed.
func (g *grid) resolvePctRows(h float64) bool {
	changed := false
	for i := range g.rows {
		ts := g.rowT.sizeAt(i + g.rowBase)
		if !ts.Min.HasPercent() && !ts.Max.HasPercent() {
			continue
		}
		collapsed := g.rows[i].collapsed
		g.rows[i] = makeTrack(ts, h)
		g.rows[i].collapsed = collapsed
		changed = true
	}
	if g.cs.RowGap.HasPercent() {
		g.rowGap = fc.Gap(g.cs.RowGap, h)
		changed = true
	}
	return changed
}

// trackSizes returns the used sizes of tracks.
func trackSizes(tr []track) []float64 {
	out := make([]float64, len(tr))
	for i := range tr {
		if !tr[i].collapsed {
			out[i] = fc.Clamp(math.Max(0, tr[i].base))
		}
	}
	return out
}

// absAxis is what the grid-area resolver of absolutely positioned
// children keeps of one axis: the line-name index, and the start and end
// position of each track. It keeps no tracks nor templates (sized by the
// number of tracks: a page could keep megabytes alive per container).
type absAxis struct {
	t        *axisTemplate // names and nExplicit only
	base     int
	pos, end []float64
}

func newAbsAxis(t *axisTemplate, base int, tr []track, pos []float64) absAxis {
	ax := absAxis{t: &axisTemplate{names: t.names, nExplicit: t.nExplicit, lim: t.lim}, base: base}
	if len(pos) != len(tr) || len(tr) == 0 {
		return ax
	}
	ax.pos = pos
	ax.end = make([]float64, len(tr))
	for i := range tr {
		ax.end[i] = pos[i] + tr[i].base
	}
	return ax
}

// edges resolves one axis of an abspos child's grid area.
func (ax *absAxis) edges(sl, el css.GridLine) (lo, hi float64, hasLo, hasHi bool) {
	sk, ek := classify(sl), classify(el)
	n := len(ax.pos)
	if (sk != lkLine && ek != lkLine) || n == 0 {
		return
	}
	p := ax.t.resolveAxis(sl, el)
	if !p.def {
		return
	}
	startEdge := func(line int) (float64, bool) {
		i := line - ax.base
		if i < 0 || i > n {
			return 0, false
		}
		if i == n {
			return ax.end[i-1], true
		}
		return ax.pos[i], true
	}
	endEdge := func(line int) (float64, bool) {
		i := line - ax.base
		if i < 0 || i > n {
			return 0, false
		}
		if i == 0 {
			return ax.pos[0], true
		}
		return ax.end[i-1], true
	}
	if sk != lkAuto {
		lo, hasLo = startEdge(p.s)
	}
	if ek != lkAuto {
		hi, hasHi = endEdge(p.e)
	}
	if hasLo && hasHi && hi < lo {
		lo, hi = hi, lo // RTL track positions
	}
	return
}

// absAreaFunc returns the resolver of grid areas for absolutely positioned
// children (§9.1): auto lines, spans against auto lines and lines outside
// the grid resolve to the padding edge.
func (g *grid) absAreaFunc(colPos, rowPos []float64) func(cs *css.ComputedStyle) fc.AbsArea {
	cx := newAbsAxis(g.colT, g.colBase, g.cols, colPos)
	rx := newAbsAxis(g.rowT, g.rowBase, g.rows, rowPos)
	rtl, w := g.rtl, g.c.ContentW
	return func(cs *css.ComputedStyle) fc.AbsArea {
		var a fc.AbsArea
		if cs == nil {
			return a
		}
		a.X0, a.X1, a.HasX0, a.HasX1 = cx.edges(cs.GridColumnStart, cs.GridColumnEnd)
		if rtl {
			// column positions are logical: mirror them into the
			// physical content box (an auto edge stays auto)
			a.X0, a.X1, a.HasX0, a.HasX1 = w-a.X1, w-a.X0, a.HasX1, a.HasX0
		}
		a.Y0, a.Y1, a.HasY0, a.HasY1 = rx.edges(cs.GridRowStart, cs.GridRowEnd)
		return a
	}
}

// baselineCyclic reports whether an item's block size refers to its
// grid area (a percentage) while a row it spans is intrinsically sized or
// flexible.
func (g *grid) baselineCyclic(it *gItem) bool {
	cs := it.cs
	if !cs.Height.HasPercent() && !cs.MinHeight.HasPercent() && !cs.MaxHeight.HasPercent() {
		return false
	}
	for r := it.r0; r < it.r1 && r < len(g.rows); r++ {
		t := &g.rows[r]
		if isIntrinsicMin(t) || isIntrinsicMax(t) || t.maxK == kFlex {
			return true
		}
	}
	return false
}

// synthBaselines synthesizes the baseline of a baseline-aligned item that
// has none from its border box (the under/bottom edge for alphabetic
// baselines, or the center h/2 for central baselines; CSS Align §9.1).
func synthBaselines(k alignKind, first, last, h float64, central bool) (float64, float64) {
	syn := h
	if central {
		syn = h / 2
	}
	if k == alBaseline && math.IsNaN(first) {
		first = syn
	}
	if k == alLastBaseline && math.IsNaN(last) {
		last = syn
	}
	return first, last
}

// baselineShims adds to the row contributions of baseline-aligned items
// (spanning one row, subgrid items included) the offset baseline
// alignment will give them, so that rows are tall enough (§11.5 step 1),
// and records the groups' offsets.
func (g *grid) baselineShims(rax []axItem, ents []bEntry) {
	if len(ents) == 0 {
		return
	}
	g.baseMax = map[bkey]float64{}
	for _, e := range ents {
		if old, have := g.baseMax[e.key]; !have || e.v > old {
			g.baseMax[e.key] = e.v
		}
	}
	for _, e := range ents {
		if e.idx >= 0 && e.idx < len(rax) {
			d := g.baseMax[e.key] - e.v
			rax[e.idx].minC += d
			rax[e.idx].maxC += d
			rax[e.idx].sugg += d
		}
	}
}

// areaSize returns the size of the grid area spanning tracks [a, b).
func areaSize(tr []track, pos []float64, a, b int) float64 {
	if b <= a || b > len(tr) || a < 0 {
		return 0
	}
	return math.Max(0, pos[b-1]+tr[b-1].base-pos[a])
}

// itemWidth determines the used border-box width of an item in an area.
func (g *grid) itemWidth(it *gItem, areaW, areaH float64) float64 {
	cs := it.cs
	bp := fc.BorderPadding(cs, areaW)
	m, auto := fc.Margins(cs, areaW)
	if it.subCols {
		// stretched; its width properties are ignored (§9)
		return math.Max(0, areaW-m.H())
	}
	lo, hi := fc.MinMaxWidth(cs, areaW, bp.H())
	_, minKW := contentKeywordSize(cs.MinWidth, 0, 0)
	_, maxKW := contentKeywordSize(cs.MaxWidth, 0, 0)
	if minKW || maxKW {
		// min-/max-width: min-content / max-content / fit-content
		// (OneTrust: width: min-content; min-width: max-content)
		mn, mx := g.contentWidths(it, areaW)
		kw := func(l css.Length) float64 {
			if l.Unit == css.UnitFitContent && areaW >= 0 {
				return math.Min(mx, math.Max(mn, areaW-m.H()))
			}
			v, _ := contentKeywordSize(l, mn, mx)
			return v
		}
		if minKW {
			lo = math.Max(kw(cs.MinWidth), bp.H())
		}
		if maxKW {
			hi = math.Max(kw(cs.MaxWidth), bp.H())
		}
	}
	if w, ok := fc.Width(cs, areaW, bp.H()); ok {
		return fc.ClampSize(w, lo, hi)
	}
	avail := math.Max(0, areaW-m.H())
	switch cs.Width.Unit {
	case css.UnitMinContent:
		mn, _ := g.contentWidths(it, areaW)
		return fc.ClampSize(mn, lo, hi)
	case css.UnitMaxContent:
		_, mx := g.contentWidths(it, areaW)
		return fc.ClampSize(mx, lo, hi)
	case css.UnitAuto:
		if r := it.it.AspectRatio(); validRatio(r) {
			if h, ok := g.itemTransferredHeight(it, areaH, bp.V(), m, auto, false); ok {
				return fc.ClampSize(ratioWidth(cs, h, r, bp.H(), bp.V()), lo, hi)
			}
		}
		if it.jk == alStretch && !auto[1] && !auto[3] {
			return fc.ClampSize(avail, lo, hi)
		}
		if r := it.it.AspectRatio(); validRatio(r) {
			if h, ok := g.itemTransferredHeight(it, areaH, bp.V(), m, auto, true); ok {
				return fc.ClampSize(ratioWidth(cs, h, r, bp.H(), bp.V()), lo, hi)
			}
		}
	}
	var mn, mx float64
	if areaH >= 0 {
		// fit-content in a known area: percentage heights inside the
		// item resolve against the area height (an image capped by
		// max-height: 100% of a height: 100% item is narrower)
		cw := areaW
		if !it.pctPad {
			cw = fc.Indefinite
		}
		mn, mx = fc.ContentWidthsH(it.it, cw, areaH)
		mn = math.Max(0, fc.Clamp(mn))
		mx = math.Max(mn, fc.Clamp(mx))
	} else {
		mn, mx = g.contentWidths(it, areaW)
	}
	return fc.ClampSize(math.Min(mx, math.Max(mn, avail)), lo, hi)
}

func (g *grid) layoutItem(it *gItem, colPos, rowPos []float64) {
	cs := it.cs
	x0 := colPos[it.c0]
	areaW := areaSize(g.cols, colPos, it.c0, it.c1)
	y0 := rowPos[it.r0]
	areaH := areaSize(g.rows, rowPos, it.r0, it.r1)
	it.areaY, it.areaH = y0, areaH

	w := g.itemWidth(it, areaW, areaH)
	m, auto := fc.Margins(cs, areaW)
	it.m, it.autoM = m, auto
	bpV := fc.BorderPadding(cs, areaW).V()
	h := fc.Indefinite
	if it.subRows {
		h = math.Max(0, areaH-m.V()) // stretched (§9)
	} else if it.ak == alStretch && !auto[0] && !auto[2] {
		if _, ok := fc.Height(cs, areaH, bpV); !ok && cs.Height.IsAuto() {
			lo, hi := fc.MinMaxHeight(cs, areaH, bpV)
			h = fc.ClampSize(math.Max(0, areaH-m.V()), lo, hi)
		}
	}
	g.setSubgrid(it, colPos, rowPos)
	res := it.it.Layout(w, h, areaW, areaH)
	res.Height = math.Max(0, fc.Clamp(res.Height))
	if h >= 0 {
		res.Height = h
	}
	res.Baseline = finiteOr(res.Baseline, math.NaN())
	res.LastBaseline = finiteOr(res.LastBaseline, math.NaN())
	res.Baseline, res.LastBaseline = synthBaselines(it.ak, res.Baseline, res.LastBaseline, res.Height, g.c.CentralBaseline)
	it.res, it.w, it.h = res, w, res.Height

	// Inline axis (logical: start = left in ltr, right in rtl).
	mS, mE, aS, aE := m.Left, m.Right, auto[3], auto[1]
	if g.rtl {
		mS, mE, aS, aE = mE, mS, aE, aS
	}
	free := areaW - w - mS - mE
	off := alignOffset(it.jk, free, it.jSafe, aS, aE)
	lx := x0 + mS + off
	if g.rtl {
		it.x = g.c.ContentW - lx - w
	} else {
		it.x = lx
	}

	// Block axis (baselines are adjusted later).
	freeV := areaH - it.h - m.Top - m.Bottom
	k := it.ak
	if (k == alBaseline && math.IsNaN(res.Baseline)) || k == alStretch {
		k = alStart
	} else if k == alLastBaseline {
		k = alEnd
	}
	it.y = y0 + m.Top + alignOffset(k, freeV, it.aSafe, auto[0], auto[2])
}

// alignBaselines applies baseline self-alignment within baseline-sharing
// groups (items sharing their first / last row).
func (g *grid) alignBaselines() {
	type key struct {
		row  int
		last bool
	}
	maxv := map[key]float64{}
	part := func(it *gItem) (key, float64, bool) {
		if it.autoM[0] || it.autoM[2] {
			return key{}, 0, false
		}
		switch it.ak {
		case alBaseline:
			if !math.IsNaN(it.res.Baseline) {
				return key{it.r0, false}, it.m.Top + it.res.Baseline, true
			}
		case alLastBaseline:
			if !math.IsNaN(it.res.LastBaseline) {
				return key{it.r1, true}, it.h - it.res.LastBaseline + it.m.Bottom, true
			}
		}
		return key{}, 0, false
	}
	for _, it := range g.items {
		if k, v, ok := part(it); ok {
			if old, have := maxv[k]; !have || v > old {
				maxv[k] = v
			}
		}
	}
	if len(maxv) == 0 {
		return
	}
	// groups shared with subgrid items or with the parent grid
	for bk, v := range g.baseMax {
		k := key{bk.row, bk.last}
		if bk.last {
			k.row++ // keyed by the end line here
		}
		if old, have := maxv[k]; have && v > old {
			maxv[k] = v
		}
	}
	for _, it := range g.items {
		k, _, ok := part(it)
		if !ok {
			continue
		}
		if !k.last {
			it.y = it.areaY + maxv[k] - it.res.Baseline
		} else {
			it.y = it.areaY + it.areaH - maxv[k] - it.res.LastBaseline
		}
	}
}

// containerBaselines computes the first/last baselines of the grid
// container from its first/last non-empty rows (CSS Grid §10.7).
func (g *grid) containerBaselines() (float64, float64) {
	nan := math.NaN()
	if len(g.items) == 0 {
		return nan, nan
	}
	firstRow, lastRow := math.MaxInt, -1
	for _, it := range g.items {
		firstRow = min(firstRow, it.r0)
		lastRow = max(lastRow, it.r1)
	}
	itemFirstBase := func(it *gItem) float64 {
		if !math.IsNaN(it.res.Baseline) {
			return it.y + it.res.Baseline
		}
		if it.ak == alLastBaseline && !math.IsNaN(it.res.LastBaseline) {
			return it.y + it.res.LastBaseline
		}
		return nan
	}
	itemLastBase := func(it *gItem) float64 {
		if !math.IsNaN(it.res.LastBaseline) {
			return it.y + it.res.LastBaseline
		}
		if it.ak == alBaseline && !math.IsNaN(it.res.Baseline) {
			return it.y + it.res.Baseline
		}
		return nan
	}
	// First baseline: prefer items in the first row participating in
	// baseline alignment (first baseline, then last baseline), otherwise
	// the first item in grid order that has a baseline.
	var fbFirst, fbLast, fo *gItem
	for _, it := range g.items {
		if it.r0 == firstRow && !it.autoM[0] && !it.autoM[2] {
			if it.ak == alBaseline && fbFirst == nil && !math.IsNaN(itemFirstBase(it)) {
				fbFirst = it
			} else if it.ak == alLastBaseline && fbLast == nil && !math.IsNaN(itemFirstBase(it)) {
				fbLast = it
			}
		}
		if !math.IsNaN(it.res.Baseline) {
			if fo == nil || it.r0 < fo.r0 || (it.r0 == fo.r0 && it.c0 < fo.c0) {
				fo = it
			}
		}
	}
	first := nan
	switch {
	case fbFirst != nil:
		first = itemFirstBase(fbFirst)
	case fbLast != nil:
		first = itemFirstBase(fbLast)
	case fo != nil:
		first = fo.y + fo.res.Baseline
	}

	// Last baseline: prefer items in the last row participating in
	// baseline alignment (last baseline, then first baseline), otherwise
	// the last item in grid order that has a baseline.
	var lbLast, lbFirst, lo *gItem
	for _, it := range g.items {
		if it.r1 == lastRow && !it.autoM[0] && !it.autoM[2] {
			if it.ak == alLastBaseline && lbLast == nil && !math.IsNaN(itemLastBase(it)) {
				lbLast = it
			} else if it.ak == alBaseline && lbFirst == nil && !math.IsNaN(itemLastBase(it)) {
				lbFirst = it
			}
		}
		if !math.IsNaN(it.res.LastBaseline) {
			if lo == nil || it.r1 > lo.r1 || (it.r1 == lo.r1 && it.c0 >= lo.c0) {
				lo = it
			}
		}
	}
	last := nan
	switch {
	case lbLast != nil:
		last = itemLastBase(lbLast)
	case lbFirst != nil:
		last = itemLastBase(lbFirst)
	case lo != nil:
		last = lo.y + lo.res.LastBaseline
	}
	return first, last
}
