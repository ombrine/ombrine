package layout

import (
	"math"

	"browser/css"
	"browser/layout/fc"
)

// marginPair accumulates collapsing margins: the largest positive and the
// largest absolute negative margin.
type marginPair struct{ pos, neg float64 }

func (m marginPair) add(v float64) marginPair {
	if v > 0 {
		m.pos = math.Max(m.pos, v)
	} else if v < 0 {
		m.neg = math.Max(m.neg, -v)
	}
	return m
}

func (m marginPair) join(o marginPair) marginPair {
	return marginPair{math.Max(m.pos, o.pos), math.Max(m.neg, o.neg)}
}

func (m marginPair) val() float64 { return m.pos - m.neg }

// blockResult describes a laid-out block-level box to its parent flow.
type blockResult struct {
	top, bottom  marginPair // collapsed margins including the box's own
	selfCollapse bool       // top and bottom margins collapse through (top holds all)
	// topOnly holds, for a self-collapsing box, the margins collapsing
	// through its top alone: its border edge is placed as if it had a
	// bottom border (CSS2 §8.3.1).
	topOnly marginPair
}

// layoutInside lays out b's contents and sets b.H. b.W, margins, borders
// and paddings must be resolved. f and (bx, by) give the block formatting
// context and b's border-box origin in it (used when b does not establish
// its own BFC). cbH is the containing block height (for b's percentage
// heights; < 0 indefinite); forcedH >= 0 forces the border-box height.
func (l *lctx) layoutInside(b *Box, f *bfc, bx, by, cbH, forcedH float64) blockResult {
	l.depth++
	defer func() { l.depth-- }()
	if r, ok := l.cachedLayout(b, f, by, cbH, forcedH); ok {
		return r // same inputs as the last layout of this subtree (incremental.go)
	}
	var res blockResult
	if l.clamp != nil && !l.clampFlows(b) {
		// floats, atomic inlines, independent formatting contexts: their
		// lines do not count towards an enclosing -webkit-line-clamp
		saved := l.clamp
		l.clamp = nil
		defer func() { l.clamp = saved }()
	}
	if b.memo != nil {
		b.memo.cur = 0
	}
	b.mirrored = false
	b.autoH = -1      // set by usedHeight
	b.setCellShift(0) // content is positioned anew (unshifted)
	l.work++
	l.t.tick()
	if l.depth > maxLayoutDepth || l.work > l.budget {
		l.degraded++
		if b.lc != nil {
			b.lc.valid = false
		}
		b.H = l.usedHeight(b, 0, cbH, forcedH)
		res.top = marginPair{}.add(b.margin.Top)
		res.bottom = marginPair{}.add(b.margin.Bottom)
		return res
	}
	mark := l.layoutStart(b, f, by)
	if b.vert != vertNone || isVerticalRoot(b) || isMulticol(b) {
		// the layout moves content after the fact: nothing inside is
		// reused (incremental.go)
		l.noCache++
		defer func() { l.noCache-- }()
	}
	defer func() { l.layoutDone(b, f, cbH, forcedH, res, mark) }()
	b.hasBase, b.lastOff = false, 0
	switch b.kind {
	case kindBlock, kindCell:
		if b.vert != vertNone || isVerticalRoot(b) {
			res = l.layoutVertical(b, cbH, forcedH)
			break
		}
		res = l.layoutBlockContainer(b, f, bx, by, cbH, forcedH)
	case kindFlex:
		if b.vert != vertNone || isVerticalRoot(b) {
			res = l.layoutVertical(b, cbH, forcedH)
			break
		}
		l.layoutFlex(b, cbH, forcedH)
		res = simpleMargins(b)
	case kindGrid:
		if b.vert != vertNone || isVerticalRoot(b) {
			res = l.layoutVertical(b, cbH, forcedH) // vertical.go
			break
		}
		l.layoutGrid(b, cbH, forcedH)
		res = simpleMargins(b)
	case kindTableWrapper:
		l.layoutTableWrapper(b, cbH, forcedH)
		res = simpleMargins(b)
	case kindReplaced:
		_, h := l.replacedSize(b, b.lastCBW, cbH)
		if forcedH >= 0 {
			h = forcedH
		}
		b.H = h
		if b.repl != nil {
			switch b.repl.kind {
			case replTextInput, replButton, replSelect, replFile:
				// text controls: baseline of the vertically centered label
				f := l.font(b.Style)
				ch := math.Max(0, h-b.border.V()-b.padding.V())
				b.baseline = b.border.Top + b.padding.Top + (ch-(f.ascent+f.descent))/2 + f.ascent
				b.hasBase = true
			}
		}
		res = simpleMargins(b)
	default:
		b.H = l.usedHeight(b, 0, cbH, forcedH)
		res = simpleMargins(b)
	}
	if l.isAbsCB(b) {
		l.layoutAbsFor(b)
	}
	return res
}

// linesHaveContent reports whether any line box is not a phantom line
// (CSS2 §9.4.2: lines with no text, no preserved white space, no inline
// with non-zero margins/padding/borders and no atomic inline are treated
// as zero-height for margin collapsing).
func linesHaveContent(lines []*lineBox) bool {
	for _, ln := range lines {
		if ln.hasContent {
			return true
		}
	}
	return false
}

func simpleMargins(b *Box) blockResult {
	return blockResult{top: marginPair{}.add(b.margin.Top), bottom: marginPair{}.add(b.margin.Bottom)}
}

// hasInlineContent reports whether b's in-flow children are inline-level.
func hasInlineContent(b *Box) bool {
	for _, c := range b.Kids {
		if c.inFlow() {
			return isInlineLevel(c)
		}
	}
	// only out-of-flow children (or none): use the inline path when any
	// text exists so static positions work; block path otherwise
	for _, c := range b.Kids {
		if c.kind == kindText {
			return true
		}
	}
	return false
}

// anonBlockFlow reports an anonymous block box in block flow: it is
// ignored when its content resolves percentage heights (CSS 2.1 §10.1),
// which then use its containing block's height.
func anonBlockFlow(b *Box) bool {
	return b.anon && b.pseudo == css.PseudoNone && b.kind == kindBlock && b.Parent != nil &&
		(b.Parent.kind == kindBlock || b.Parent.kind == kindCell)
}

func (l *lctx) layoutBlockContainer(b *Box, f *bfc, bx, by, cbH, forcedH float64) blockResult {
	own := b.establishesBFC()
	if own || f == nil {
		f = &bfc{}
		bx, by = 0, 0
	}
	defH, hasDef := l.definiteContentH(b, cbH, forcedH)
	childCBH := -1.0
	if hasDef {
		childCBH = defH
	} else if l.quirksPercentCB(b) || anonBlockFlow(b) {
		childCBH = cbH
	}
	var contentH float64
	var topM, botM marginPair
	selfCollapse := false
	topCollapsible := !own && b.border.Top == 0 && b.padding.Top == 0 && b.Parent != nil
	b.lines = nil
	b.setMC(l.setupMulticol(b))
	clamp := lineClampBox(b.Style) && b.mc() == nil
	var savedClamp *clampState
	if clamp {
		savedClamp = l.beginClamp(b)
	}
	if hasInlineContent(b) {
		contentH = l.layoutInlineContent(b, f, bx, by, childCBH)
		if contentH == 0 && !linesHaveContent(b.lines) {
			// only phantom line boxes (empty inlines, collapsed spaces)
			selfCollapse = true
		}
	} else {
		var allCollapse bool
		contentH, topM, botM, allCollapse = l.layoutFlowChildren(b, f, bx, by, childCBH, topCollapsible)
		selfCollapse = allCollapse
	}
	if _, spec := l.specH(b, cbH); own && !spec && forcedH < 0 {
		// BFC roots contain their floats (auto heights, including
		// percentages against an indefinite containing block)
		fb := f.bottom(css.ClearBoth) - b.contentY()
		if fb > contentH {
			contentH = fb
		}
	}
	if l.clamp != nil {
		contentH = l.clampContentH(b, contentH)
	}
	if clamp {
		l.endClamp(savedClamp)
	}
	if b.mc() != nil {
		contentH = l.fragmentColumns(b, b.mc(), contentH, hasDef, defH)
	}
	if b.kind == kindCell && forcedH < 0 {
		// cells: content height only; the table sets the final height
	}
	b.H = l.usedHeight(b, contentH, cbH, forcedH)
	if b.marker() != nil {
		l.layoutMarker(b)
	}
	if b.Node != nil && b.Node.IsHTMLElement("button") && b.mc() == nil && !clamp {
		// button content is centred vertically in a taller content box
		// (Blink lays it out in a centred anonymous block, also when
		// the height is forced by flex/grid stretching); the baseline
		// moves with it. Overflowing content stays at the top.
		if free := b.H - b.border.V() - b.padding.V() - contentH; free > 0.01 {
			shiftContent(b, free/2)
		}
	}

	res := blockResult{}
	ownTop := marginPair{}.add(b.margin.Top)
	ownBot := marginPair{}.add(b.margin.Bottom)
	if b.Parent == nil {
		return blockResult{top: ownTop, bottom: ownBot}
	}
	bp := b.border.V() + b.padding.V()
	heightAuto := b.Style.Height.IsAuto() || (b.Style.Height.HasPercent() && cbH < 0)
	if own {
		return blockResult{top: ownTop, bottom: ownBot}
	}
	if topCollapsible {
		res.top = ownTop.join(topM)
	} else {
		res.top = ownTop
	}
	bottomCollapsible := b.border.Bottom == 0 && b.padding.Bottom == 0 && heightAuto && forcedH < 0 && math.Abs(b.H-(contentH+bp)) < 0.01
	if bottomCollapsible {
		res.bottom = ownBot.join(botM)
	} else {
		res.bottom = ownBot
	}
	// self-collapsing: zero or auto height, zero min-height, no content
	zeroH := heightAuto || (b.H == 0 && !b.Style.Height.HasPercent())
	if selfCollapse && topCollapsible && b.H == 0 && bp == 0 && forcedH < 0 && zeroH {
		res.selfCollapse = true
		res.topOnly = res.top
		res.top = res.top.join(ownBot.join(botM))
		res.bottom = marginPair{}
	}
	return res
}

// layoutFlowChildren lays out the block-level children of b (block flow).
// It returns the content height, the margins collapsing through b's top
// (from its first children) and bottom, and whether every child collapsed
// through (b has no content separating its margins).
func (l *lctx) layoutFlowChildren(b *Box, f *bfc, bx, by, cbH float64, topCollapsible bool) (float64, marginPair, marginPair, bool) {
	cx, cy := b.contentX(), b.contentY()
	cw := b.contentW()
	atTop := topCollapsible
	var topM, pending marginPair
	y := 0.0
	allCollapse := true
	quirky := l.quirkyContainer(b)
	firstIF, lastIF := -1, -1
	if quirky {
		for i, c := range b.Kids {
			if c.inFlow() {
				if firstIF < 0 {
					firstIF = i
				}
				lastIF = i
			}
		}
	}
	for ci, c := range b.Kids {
		c.lastCBW = cw
		if c.abspos {
			sx, sy := cx, cy+y
			if b.Style.Direction == css.DirectionRtl {
				sx = cx + cw // inline-start edge
			}
			if !atTop {
				sy += pending.val()
			}
			c.setStatic(sx, sy)
			l.registerAbs(c)
			continue
		}
		if c.float != css.FloatNone {
			minY := by + cy + y
			if !atTop {
				minY += pending.val()
			}
			l.layoutFloat(c, f, bx, by, cx, cw, minY, cbH)
			continue
		}
		cw := cw
		if b.mc() != nil && c.Style.ColumnSpan == css.ColumnSpanAll {
			cw = b.mc().full // column-span: all spans the container's full width
		}
		quirkTop := quirky && ci == firstIF && y == 0 && quirkyMargin(c, true)
		quirkBot := quirky && ci == lastIF && quirkyMargin(c, false)
		resolve := func() {
			l.resolveEdges(c, cw)
			if quirkTop {
				c.margin.Top = 0
			}
			if quirkBot {
				c.margin.Bottom = 0
			}
		}
		resolve()
		ownMT := marginPair{}.add(c.margin.Top)
		est := y
		if !atTop {
			est = y + pending.join(ownMT).val()
		}
		cleared := false
		clearY := 0.0
		if c.Style.Clear != css.ClearNone || c.establishesBFC() {
			f.noteQuery(by + cy + est) // clearance, float avoidance (incremental.go)
		}
		if cl := c.Style.Clear; cl != css.ClearNone && len(f.floats) > 0 {
			cl = physicalClear(cl, b.Style.Direction)
			fb := f.bottom(cl)
			if !math.IsInf(fb, -1) {
				local := fb - by - cy
				if est < local {
					cleared = true
					clearY = local
					est = local
				}
			}
		}
		avoid := c.establishesBFC() && len(f.floats) > 0
		nf := len(f.floats)
		var r blockResult
		placeX := func(avail, left float64) {
			c.W = l.blockWidthCB(c, cw, avail, cbH)
			c.X = left + c.margin.Left
		}
		// placeBand places c in the band [lft, rgt] beside floats (a band
		// without floats exactly as without any: cached layouts reuse it)
		placeBand := func(lft, rgt float64) {
			if lft == bx+cx && rgt == bx+cx+cw {
				placeX(cw, cx)
				return
			}
			placeX(rgt-lft, lft-bx)
		}
		layoutAt := func(yy float64) {
			c.Y = cy + yy
			r = l.layoutInside(c, f, bx+c.X, by+c.Y, cbH, -1)
		}
		if avoid {
			yy := est
			for i := 0; i < len(f.floats)+2; i++ {
				// width available beside floats at this position
				lft, rgt := f.band(by+cy+yy, math.Max(c.H, 1), bx+cx, bx+cx+cw)
				resolve()
				placeBand(lft, rgt)
				layoutAt(yy)
				lft2, rgt2 := f.band(by+cy+yy, math.Max(c.H, 1), bx+cx, bx+cx+cw)
				if c.W+c.margin.H() <= rgt2-lft2+0.01 || (lft2 == bx+cx && rgt2 == bx+cx+cw) {
					if lft2 != lft {
						placeBand(lft2, rgt2)
						layoutAt(yy)
					}
					break
				}
				ny := f.nextEdge(by + cy + yy)
				if math.IsInf(ny, 1) {
					break
				}
				yy = ny - by - cy
				if yy > est {
					cleared = true
					clearY = yy
				}
			}
		} else {
			placeX(cw, cx)
			layoutAt(est)
		}
		var final float64
		switch {
		case r.selfCollapse && !cleared:
			if atTop {
				topM = topM.join(r.top)
				final = 0
			} else {
				final = y + pending.join(r.topOnly).val()
				pending = pending.join(r.top)
			}
			c.Y = cy + final
			l.applyRelative(c, cw, cbH)
			continue
		case cleared:
			if atTop {
				atTop = false
			}
			final = clearY
		case atTop:
			topM = topM.join(r.top)
			atTop = false
			final = 0
		default:
			final = y + pending.join(r.top).val()
		}
		if math.Abs(final-est) > 0.01 && (len(f.floats) > 0 || f.hasFloatsBelow(by+cy+math.Min(final, est))) {
			f.truncate(nf)
			c.Y = cy + final
			resolve()
			if avoid {
				lft, rgt := f.band(by+cy+final, math.Max(c.H, 1), bx+cx, bx+cx+cw)
				placeBand(lft, rgt)
			} else {
				placeX(cw, cx)
			}
			r = l.layoutInside(c, f, bx+c.X, by+c.Y, cbH, -1)
		}
		c.Y = cy + final
		y = final + c.H
		pending = r.bottom
		allCollapse = false
		l.applyRelative(c, cw, cbH)
	}
	if atTop {
		// nothing separated the margins: everything collapsed through the top
		return 0, topM, marginPair{}, allCollapse
	}
	// caller decides whether pending collapses through the bottom
	contentH := y
	heightAuto := b.Style.Height.IsAuto() || (b.Style.Height.HasPercent() && cbH < 0)
	minZero := b.Style.MinHeight.IsZero() || b.Style.MinHeight.IsAuto()
	bottomCollapsible := !b.establishesBFC() && b.Parent != nil && b.border.Bottom == 0 && b.padding.Bottom == 0 &&
		heightAuto && minZero
	if !bottomCollapsible {
		contentH += pending.val()
		pending = marginPair{}
	}
	return math.Max(0, contentH), topM, pending, allCollapse
}

// quirkyContainer reports body and table cells in quirks mode, whose
// first and last children's UA default ("quirky") margins are ignored
// (quirks spec / Blink's quirky margins).
func (l *lctx) quirkyContainer(b *Box) bool {
	if !l.quirks {
		return false
	}
	return b.kind == kindCell || (b.Node != nil && b.pseudo == css.PseudoNone && b.Node.IsHTMLElement("body"))
}

// quirkyMargin reports whether c's top (or bottom) margin is the UA
// stylesheet's default em margin of a quirky element (the "1__qem"
// margins of p, headings, lists, blockquote, figure, pre...). The cascade
// origin is not recorded, so the UA value is recognized by its size.
func quirkyMargin(c *Box, top bool) bool {
	n := c.Node
	if n == nil || c.pseudo != css.PseudoNone || !n.IsHTML() {
		return false
	}
	var em float64
	switch n.LocalName {
	case "p", "ul", "ol", "dl", "menu", "dir", "blockquote", "figure", "pre", "listing", "xmp", "plaintext", "h3":
		em = 1
	case "h1":
		em = 0.67
	case "h2":
		em = 0.83
	case "h4":
		em = 1.33
	case "h5":
		em = 1.67
	case "h6":
		em = 2.33
	default:
		return false
	}
	m := c.Style.MarginTop
	if !top {
		m = c.Style.MarginBottom
	}
	if m.HasPercent() || m.IsAuto() {
		return false
	}
	v, ok := fc.Length(m, 0)
	return ok && v > 0 && math.Abs(v-em*c.Style.FontSize) < 0.05
}

func physicalClear(c css.Clear, dir css.Direction) css.Clear {
	switch c {
	case css.ClearInlineStart:
		if dir == css.DirectionRtl {
			return css.ClearRight
		}
		return css.ClearLeft
	case css.ClearInlineEnd:
		if dir == css.DirectionRtl {
			return css.ClearLeft
		}
		return css.ClearRight
	}
	return c
}

// layoutFloat lays out and places float c inside container b's content box
// [cx, cx+cw] (b at (bx,by) in BFC coordinates).
func (l *lctx) layoutFloat(c *Box, f *bfc, bx, by, cx, cw, minY, cbH float64) {
	l.resolveEdges(c, cw)
	c.W = l.shrinkWidthCB(c, cw, cw, cbH)
	l.layoutInside(c, nil, 0, 0, cbH, -1)
	if cl := c.Style.Clear; cl != css.ClearNone {
		fb := f.bottom(physicalClear(cl, c.Style.Direction))
		if fb > minY {
			minY = fb
		}
	}
	mw, mh := c.W+c.margin.H(), c.H+c.margin.V()
	fx, fy := f.place(mw, mh, c.float == css.FloatLeft, minY, bx+cx, bx+cx+cw)
	c.X = fx - bx + c.margin.Left
	c.Y = fy - by + c.margin.Top
	l.applyRelative(c, cw, cbH)
}

// applyRelative applies position: relative offsets (sticky is handled at
// paint time).
func (l *lctx) applyRelative(c *Box, cbW, cbH float64) {
	c.setRel(0, 0)
	if c.Style.Position != css.PositionRelative {
		return
	}
	cs := c.Style
	dx, dy := 0.0, 0.0
	if v, ok := fc.Length(cs.Left, cbW); ok {
		dx = v
	} else if v, ok := fc.Length(cs.Right, cbW); ok {
		dx = -v
	}
	if v, ok := fc.Length(cs.Top, cbH); ok {
		dy = v
	} else if v, ok := fc.Length(cs.Bottom, cbH); ok {
		dy = -v
	}
	if cs.Direction == css.DirectionRtl && !cs.Right.IsAuto() {
		if v, ok := fc.Length(cs.Right, cbW); ok {
			dx = -v
		}
	}
	c.setRel(dx, dy)
	c.X += dx
	c.Y += dy
}

// layoutMarker lays out an outside list marker next to the first line of
// list item b.
func (l *lctx) layoutMarker(b *Box) {
	m := b.marker()
	m.W = 1e6
	m.border, m.padding, m.margin = fc.Edges{}, fc.Edges{}, fc.Edges{}
	m.lines = nil
	m.ifc = nil
	l.layoutInlineContent(m, &bfc{}, 0, 0, -1)
	w := 0.0
	base := 0.0
	if len(m.lines) > 0 {
		w = m.lines[0].width
		base = m.lines[0].baseline
	}
	m.H = 0
	for _, ln := range m.lines {
		m.H = math.Max(m.H, ln.y+ln.h)
	}
	m.W = w
	// first line baseline of the list item
	fy, ok := firstBaseline(b)
	if !ok {
		f := l.font(b.Style)
		fy = b.contentY() + f.ascent + (l.lineHeight(b.Style, f)-f.ascent-f.descent)/2
	}
	if b.Style.Direction == css.DirectionRtl {
		m.X = b.contentX() + b.contentW()
	} else {
		m.X = b.contentX() - w
	}
	if off, ok := l.symbolMarkerOffset(m); ok {
		// Blink: an outside disc/circle/square starts ascent*2/3 + 8px
		// before the content edge, whatever its width
		if b.Style.Direction == css.DirectionRtl {
			m.X = b.contentX() + b.contentW() + off - w
		} else {
			m.X = b.contentX() - off
		}
	}
	m.Y = fy - base
	// align line fragments to the left of the line box: the marker was
	// laid out in a huge box, where right / centred / RTL start alignment
	// put its text far away
	leftAligned := markerLeftAligned(m.Style)
	for _, ln := range m.lines {
		shift := ln.x
		if !leftAligned && len(ln.frags) > 0 {
			shift = ln.frags[0].x
			for _, fr := range ln.frags[1:] {
				shift = math.Min(shift, fr.x)
			}
		}
		for _, fr := range ln.frags {
			fr.x -= shift
		}
		ln.x = 0
	}
}

// markerLeftAligned reports whether an outside marker's lines start at
// the left edge of its line box (where text-indent still applies).
func markerLeftAligned(cs *css.ComputedStyle) bool {
	rtl := cs.Direction == css.DirectionRtl
	switch cs.TextAlign {
	case css.TextAlignLeft, css.TextAlignWebkitLeft:
		return true
	case css.TextAlignStart, css.TextAlignMatchParent, css.TextAlignJustify:
		return !rtl
	case css.TextAlignEnd:
		return rtl
	}
	return false
}

// firstBaseline returns the y of the first line box baseline in b (b's
// border-box coordinates), searching in-flow block descendants.
func firstBaseline(b *Box) (float64, bool) {
	return firstBaselineMode(b, false)
}

func firstBaselineMode(b *Box, central bool) (float64, bool) {
	y := 0.0
	for depth := 0; b != nil && depth < 1000; depth++ {
		if len(b.lines) > 0 {
			for _, ln := range b.lines {
				if ln.hasContent {
					if central {
						return y + ln.y + ln.h/2, true
					}
					return y + ln.baseline, true
				}
			}
			if central {
				return y + b.lines[0].y + b.lines[0].h/2, true
			}
			return y + b.lines[0].baseline, true
		}
		if b.kind == kindFlex || b.kind == kindGrid || b.kind == kindTableWrapper {
			if b.hasBase {
				return y + b.baseline, true
			}
			return 0, false
		}
		var next *Box
		for _, c := range b.Kids {
			if c.inFlow() && !isInlineLevel(c) && c.kind != kindReplaced {
				next = c
				break
			}
		}
		if next == nil {
			return 0, false
		}
		y += next.Y
		b = next
	}
	return 0, false
}

// lastBaseline returns the last line box baseline of block container b.
func lastBaseline(b *Box) (float64, bool) {
	return lastBaselineMode(b, false)
}

func lastBaselineMode(b *Box, central bool) (float64, bool) {
	y := 0.0
	for depth := 0; b != nil && depth < 1000; depth++ {
		if len(b.lines) > 0 {
			ln := b.lines[len(b.lines)-1]
			if central {
				return y + ln.y + ln.h/2, true
			}
			return y + ln.baseline, true
		}
		if b.kind == kindFlex || b.kind == kindGrid || b.kind == kindTableWrapper {
			if b.hasBase {
				if b.kind != kindTableWrapper {
					y += b.lastOff
				}
				return y + b.baseline, true
			}
			return 0, false
		}
		var next *Box
		for i := len(b.Kids) - 1; i >= 0; i-- {
			c := b.Kids[i]
			if c.inFlow() && !isInlineLevel(c) && c.kind != kindReplaced {
				next = c
				break
			}
		}
		if next == nil {
			return 0, false
		}
		_, ry := next.rel()
		y += next.Y - ry
		b = next
	}
	return 0, false
}
