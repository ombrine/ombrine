package layout

import (
	"math"

	"browser/css"
	"browser/layout/fc"
)

// establishesFixedCB reports properties that make a box the
// containing block of fixed-position descendants.
func establishesFixedCB(b *Box) bool {
	cs := b.Style
	// transforms and perspective apply to transformable boxes only, not
	// to non-atomic inlines (CSS Transforms 1 §1; Chromium), and so does
	// layout/paint containment; filters apply to every box
	inline := b.kind == kindInline
	if !inline && (len(cs.Transform) > 0 || !cs.Translate.None || !cs.Rotate.None || !cs.Scale.None) {
		return true
	}
	if len(cs.Filter) > 0 || len(cs.BackdropFilter) > 0 {
		return true
	}
	if !inline && !cs.Perspective.IsNone() && cs.Perspective.Unit != 0 && cs.Perspective.Unit != css.UnitNone {
		return true
	}
	if (cs.Contain&(css.ContainLayout|css.ContainPaint) != 0 || cs.ContentVisibility != css.ContentVisibilityVisible) && !inline {
		return true // layout/paint containment (content-visibility implies both)
	}
	for _, w := range cs.WillChange {
		switch w {
		case "filter", "backdrop-filter":
			return true
		case "transform", "translate", "rotate", "scale", "perspective":
			if !inline {
				return true
			}
		}
	}
	return false
}

// absCB returns the containing block box of abspos box c (nil = initial
// containing block / viewport).
func absCB(c *Box) *Box {
	for p := c.Parent; p != nil; p = p.Parent {
		if establishesFixedCB(p) {
			return p
		}
		if !c.fixed && p.isPositioned() {
			return p
		}
	}
	return nil
}

func (l *lctx) registerAbs(c *Box) {
	l.absLog = append(l.absLog, c) // incremental.go: escaping abspos of cached subtrees
	cb := absCB(c)
	// duplicate check by set, not by a scan of the queue: N abspos
	// siblings would make every pass O(N^2)
	if l.absIn == nil {
		l.absIn = map[*Box]*Box{}
	}
	if x, ok := l.absIn[c]; ok && x == cb {
		return
	}
	l.absIn[c] = cb
	l.absq[cb] = append(l.absq[cb], c)
}

func (l *lctx) isAbsCB(b *Box) bool { return len(l.absq[b]) > 0 }

// absBlockStatic reports whether an abspos box in inline content was
// originally block-level (static position at the start of the next line).
// Its computed display is always blockified; the display before
// blockification decides, as in browsers.
func (l *lctx) absBlockStatic(c *Box) bool {
	return c.Style != nil && !c.Style.OriginalDisplayInline()
}

// layoutAbsFor lays out the abspos boxes whose containing block is cb.
func (l *lctx) layoutAbsFor(cb *Box) {
	l.settleBeforeAbs(cb) // incremental.go
	for guard := 0; guard < 64; guard++ {
		q := l.absq[cb]
		if len(q) == 0 {
			return
		}
		delete(l.absq, cb)
		for _, c := range q {
			if l.absIn[c] == cb {
				delete(l.absIn, c)
			}
		}
		l.sortAnchored(q) // anchor.go: anchors before the boxes they place
		for _, c := range q {
			l.layoutAbs(c, cb)
		}
	}
}

// cbRect returns the containing block rectangle (padding box) of cb in cb's
// own coordinate space; for cb == nil the initial containing block in
// document coordinates.
func (l *lctx) cbRect(cb *Box) (x, y, w, h float64) {
	if cb == nil {
		return 0, 0, l.vp.W, l.vp.H
	}
	if cb == l.vertCB {
		return -l.vertPad.Left, -l.vertPad.Top, cb.W + l.vertPad.H(), cb.H + l.vertPad.V()
	}
	if cb.kind == kindInline {
		var g geom4
		root := cb.ifcRoot
		if root != nil {
			for _, ln := range root.lines {
				for _, fr := range ln.frags {
					if fr.kind == fragBox && fr.box == cb {
						g = g.union(geom4{fr.x, fr.y, fr.x + fr.w, fr.y + fr.h})
					}
				}
			}
		}
		l.resolveEdges(cb, 0)
		return g.x0 + cb.border.Left, g.y0 + cb.border.Top, math.Max(0, g.x1-g.x0-cb.border.H()), math.Max(0, g.y1-g.y0-cb.border.V())
	}
	return cb.border.Left, cb.border.Top, math.Max(0, cb.W-cb.border.H()), math.Max(0, cb.H-cb.border.V())
}

// offsetTo returns the offset of box p's origin relative to ancestor a's
// origin (a == nil: document).
func offsetTo(p, a *Box) (float64, float64) {
	x, y := 0.0, 0.0
	for b := p; b != nil && b != a; b = b.Parent {
		x += b.X
		y += b.Y
	}
	return x, y
}

// layoutAbs lays out absolutely positioned box c (CSS 2.1 §10.3.7, §10.6.4).
func (l *lctx) layoutAbs(c *Box, cb *Box) {
	if anchorRelevant(c.Style) {
		l.layoutAnchored(c, cb) // anchor.go
		return
	}
	c.setAnc(nil)
	l.layoutAbsBox(c, cb, nil)
}

// layoutAbsBox is layoutAbs; ap, when set, places an anchored box
// (anchor.go): position-area, anchor functions, self-alignment and
// anchor-center, and it receives whether the box overflows its
// inset-modified containing block.
func (l *lctx) layoutAbsBox(c *Box, cb *Box, ap *anchorPlace) {
	ox, oy, ow, oh := c.X, c.Y, c.W, c.H
	defer func() {
		if e := c.lc; e != nil && (c.X != ox || c.Y != oy || c.W != ow || c.H != oh) {
			e.moved = assignSeq.Add(1) // overflow.go cleanEscRoot
		}
	}()
	rx, ry, cbW, cbH := l.cbRect(cb)
	prx, pry, pcbW := rx, ry, cbW // the padding box origin and width
	if cb != nil && cb.kind == kindGrid && cb.gridAbs() != nil {
		// the grid area named by the box's placement is its containing
		// block, also for descendants that are not grid items (CSS Grid
		// §9.1: the containing block is generated by the grid container)
		a := cb.gridAbs()(c.Style)
		x0, y0, x1, y1 := rx, ry, rx+cbW, ry+cbH
		cx, cy := cb.contentX(), cb.contentY()
		if a.HasX0 {
			x0 = cx + a.X0
		}
		if a.HasX1 {
			x1 = cx + a.X1
		}
		if a.HasY0 {
			y0 = cy + a.Y0
		}
		if a.HasY1 {
			y1 = cy + a.Y1
		}
		rx, ry, cbW, cbH = x0, y0, math.Max(0, x1-x0), math.Max(0, y1-y0)
	}
	ocx0, ocx1, ocy0, ocy1 := rx, rx+cbW, ry, ry+cbH // before position-area
	if ap != nil {
		rx, ry, cbW, cbH = ap.setCB(rx, ry, cbW, cbH)
		c.Style = ap.zeroAutos(ap.resolveStyle(c.Style))
		ap.eff = c.Style
	}
	px, py := offsetTo(c.Parent, cb)
	stx, sty := c.static()
	sx := px + stx - rx // static position relative to the CB padding box
	sy := py + sty - ry
	// an abspos child of a grid container has its static position in its
	// grid area when the grid container is its containing block, or in
	// the grid container's content box otherwise, aligned by justify-self
	// and align-self (CSS Grid §9.4, as in Blink and Gecko)
	gridStaticCB := cb != nil && cb.kind == kindGrid && c.Parent == cb && cb.gridAbs() != nil
	gridStaticParent := c.Parent != nil && c.Parent.kind == kindGrid && c.Parent != cb
	gridStatic := gridStaticCB || gridStaticParent
	if gridStaticCB {
		sx, sy = 0, 0
	}
	cs := c.Style
	c.lastCBW = cbW
	l.resolveEdges(c, cbW)
	_, autoMR, _, autoML := autoMargins(cs)
	autoMT, _, autoMB, _ := autoMargins(cs)
	left, okL := fc.Length(cs.Left, cbW)
	right, okR := fc.Length(cs.Right, cbW)
	top, okT := fc.Length(cs.Top, cbH)
	bottom, okB := fc.Length(cs.Bottom, cbH)
	rtl := c.Parent != nil && c.Parent.Style.Direction == css.DirectionRtl
	// anchored boxes: position-area and anchor-center make auto insets
	// and margins 0 and align the box in its inset-modified containing
	// block (alignedX/Y; acX/Y: anchor-center, within acLo..acHi)
	var alignedX, alignedY, acX, acY bool
	var fx, fy float64
	var acLoX, acHiX, acLoY, acHiY float64
	var acCX, acCY float64 // anchor-center: the anchor's center
	var imX0, imX1, imY0, imY1 float64
	if ap != nil {
		autoX := ap.area.on || ap.alignX.kind == alignAnchorCenter
		autoY := ap.area.on || ap.alignY.kind == alignAnchorCenter
		if autoX {
			if !okL {
				left, okL = 0, true
			}
			if !okR {
				right, okR = 0, true
			}
			autoML, autoMR = false, false
		}
		if autoY {
			if !okT {
				top, okT = 0, true
			}
			if !okB {
				bottom, okB = 0, true
			}
			autoMT, autoMB = false, false
		}
		imX0, imX1, imY0, imY1 = 0, cbW, 0, cbH
		if okL {
			imX0 = left
		}
		if okR {
			imX1 = cbW - right
		}
		if okT {
			imY0 = top
		}
		if okB {
			imY1 = cbH - bottom
		}
		if okL && okR {
			switch ap.alignX.kind {
			case alignFactor:
				alignedX, fx = true, ap.alignX.f
			case alignAnchorCenter:
				alignedX, acX = true, true
				acCX = ap.anchorCenter(true)
				acLoX, acHiX = left, cbW-right
			}
		}
		if okT && okB {
			switch ap.alignY.kind {
			case alignFactor:
				alignedY, fy = true, ap.alignY.f
			case alignAnchorCenter:
				alignedY, acY = true, true
				acCY = ap.anchorCenter(false)
				acLoY, acHiY = top, cbH-bottom
			}
		}
	}
	// keep clamps an aligned margin box of size sz at offset v inside
	// its inset-modified containing block when it overflows it: within
	// the anchor-center range, or the containing block before
	// position-area (as Chromium does: safe alignment)
	keep := func(v, sz, imLo, imHi float64, ac bool, acLo, acHi, oLo, oHi float64, unsafe bool) float64 {
		lo, hi := imLo, imHi
		if ac {
			lo, hi = acLo, acHi
		} else if ap.area.on && !unsafe {
			lo, hi = oLo, oHi
		} else {
			return v
		}
		if v >= imLo && v+sz <= imHi || sz > hi-lo {
			return v
		}
		return math.Max(lo, math.Min(v, hi-sz))
	}

	// horizontal
	var w float64
	specW, okW := l.specW(c, cbW)
	if !okW && cs.Width.Unit == css.UnitStretch && cbW >= 0 {
		// width: stretch fills the inset-modified containing block
		a := cbW - c.margin.H()
		if okL {
			a -= left
		}
		if okR {
			a -= right
		}
		specW, okW = math.Max(a, c.border.H()+c.padding.H()), true
	}
	if c.kind == kindReplaced {
		w, _ = l.replacedSize(c, cbW, cbH)
		okW = true
		specW = w
	}
	if c.kind == kindTableWrapper {
		avail := cbW
		if okL {
			avail -= left
		}
		if okR {
			avail -= right
		}
		w = l.tableWrapperWidth(c, cbW, avail)
		okW = true
		specW = w
	}
	lo, hi := l.minMaxW(c, cbW)
	if okW && c.kind != kindReplaced && c.kind != kindTableWrapper {
		specW = fc.ClampSize(specW, lo, hi)
	}
	mh := c.margin.H()
	switch {
	case !okL && !okR:
		if rtl && !gridStatic {
			// static position from the right
			if !okW {
				w = l.shrinkWidth(c, cbW, math.Max(0, sx))
			} else {
				w = specW
			}
			left = sx - w - mh
		} else {
			left = sx
			if !okW {
				w = l.shrinkWidth(c, cbW, math.Max(0, cbW-left))
			} else {
				w = specW
			}
		}
	case !okW && okL && okR && alignedX:
		w = l.shrinkWidth(c, cbW, math.Max(0, cbW-left-right))
	case !okW && okL && okR:
		w = cbW - left - right - mh
		w = math.Max(w, c.border.H()+c.padding.H())
		if autoML || autoMR {
			// auto margins are 0 when width is auto
		}
		w = fc.ClampSize(w, lo, hi)
	case !okW && okL:
		w = l.shrinkWidth(c, cbW, math.Max(0, cbW-left))
	case !okW && okR:
		w = l.shrinkWidth(c, cbW, math.Max(0, cbW-right))
		left = cbW - right - w - mh
	default:
		w = specW
		switch {
		case !okL:
			left = cbW - right - w - mh
		case !okR:
		default:
			free := cbW - left - right - w - mh
			switch {
			case alignedX && !autoML && !autoMR:
				// aligned below
			case autoML && autoMR:
				if free < 0 && !rtl {
					c.margin.Right += free
				} else {
					c.margin.Left += free / 2
					c.margin.Right += free / 2
				}
			case autoML:
				c.margin.Left += free
			case autoMR:
				c.margin.Right += free
			default:
				if rtl {
					left += free
				}
			}
		}
	}
	c.W = clampf(w)
	if alignedX {
		free := cbW - left - right - c.W - c.margin.H()
		left += free * fx
		if acX {
			left = acCX - (c.W+c.margin.H())/2
		}
		left = keep(left, c.W+c.margin.H(), imX0, imX1, acX, acLoX, acHiX, ocx0-rx, ocx1-rx, ap.alignX.unsafe)
	}
	fax, fay, fcStatic := flexStaticAlign(c)
	var jSafe, aSafe bool
	var srw, srh float64 // static position rectangle
	if gridStatic {
		fax, fay, jSafe, aSafe = gridStaticAlign(c)
		fcStatic = true
		if gridStaticCB {
			srw, srh = cbW, cbH
		} else {
			srw, srh = c.Parent.contentW(), c.Parent.contentH()
		}
		if !okL && !okR {
			left = sx + fax*(srw-c.W-mh)
			if jSafe {
				if rtl {
					if rx+left+c.W+mh > prx+pcbW {
						left = prx + pcbW - rx - c.W - mh
					}
				} else if rx+left < prx {
					left = prx - rx // safe: do not overflow the padding box start
				}
			}
		}
	} else if fcStatic {
		srw, srh = c.Parent.contentW(), c.Parent.contentH()
		if !okL && !okR {
			left = sx + fax*(srw-c.W-mh)
		}
	}

	// vertical: lay out content first when the height depends on it
	forced := -1.0
	specH, okH := l.specH(c, cbH)
	if c.kind == kindReplaced {
		_, specH = l.replacedSize(c, cbW, cbH)
		okH = true
	}
	mv := c.margin.V()
	if !okH {
		switch c.Style.Height.Unit {
		case css.UnitMinContent, css.UnitMaxContent, css.UnitFitContent:
			// an intrinsic height keyword is the content height, not
			// the inset-modified containing block (easyjet's
			// top+bottom modal with height: -webkit-max-content)
			okH = true
		}
	}
	if !okH && okT && okB && !alignedY {
		forced = cbH - top - bottom - mv
		loH, hiH := l.minMaxH(c, cbH)
		forced = fc.ClampSize(math.Max(forced, c.border.V()+c.padding.V()), loH, hiH)
	}
	c.H = 0
	if forced >= 0 {
		c.H = forced
	}
	l.layoutInside(c, nil, 0, 0, cbH, forced)
	if c.vert != vertNone && !okW && !(okL && okR) {
		// an orthogonal flow root's width is its block size, known only
		// now: re-anchor the boxes positioned from the right
		switch {
		case !okL && !okR && fcStatic:
			left = sx + fax*(srw-c.W-mh)
		case !okL && !okR && rtl:
			left = sx - c.W - mh
		case !okL && okR:
			left = cbW - right - c.W - mh
		}
	}
	h := c.H
	if okH {
		_ = specH
	}
	switch {
	case !okT && !okB:
		top = sy
		if fcStatic {
			top = sy + fay*(srh-h-mv)
		}
		if gridStatic && aSafe && ry+top < pry {
			top = pry - ry
		}
	case !okT:
		top = cbH - bottom - h - mv
	case okT && okB && okH:
		free := cbH - top - bottom - h - mv
		switch {
		case autoMT && autoMB:
			c.margin.Top += free / 2
			c.margin.Bottom += free / 2
		case autoMT:
			c.margin.Top += free
		case autoMB:
			c.margin.Bottom += free
		}
	}
	if alignedY {
		free := cbH - top - bottom - h - c.margin.V()
		top += free * fy
		if acY {
			top = acCY - (h+c.margin.V())/2
		}
		top = keep(top, h+c.margin.V(), imY0, imY1, acY, acLoY, acHiY, ocy0-ry, ocy1-ry, ap.alignY.unsafe)
	}
	if ap != nil {
		const eps = 0.01
		x1, y1 := left+c.W+c.margin.H(), top+h+c.margin.V()
		ap.overflow = imX1 < imX0 || imY1 < imY0 || left < imX0-eps || x1 > imX1+eps || top < imY0-eps || y1 > imY1+eps
		ap.imcbW, ap.imcbH = math.Max(0, imX1-imX0), math.Max(0, imY1-imY0)
	}
	c.X = rx + left + c.margin.Left - px
	c.Y = ry + top + c.margin.Top - py
}

// flexStaticAlign returns where the static position of abspos box c,
// a child of a flex container, lies in the container's content box, as
// fractions (0 = left/top, 1 = right/bottom) of the free space on each
// physical axis: the box is aligned as the sole flex item (css-flexbox
// §4.1) by justify-content and align-self.
func flexStaticAlign(c *Box) (ax, ay float64, ok bool) {
	p := c.Parent
	if p == nil || p.kind != kindFlex || p.Style == nil || c.Style == nil {
		return 0, 0, false
	}
	ps := p.Style
	rtl := ps.Direction == css.DirectionRtl
	column := ps.FlexDirection == css.FlexDirectionColumn || ps.FlexDirection == css.FlexDirectionColumnReverse
	reverse := ps.FlexDirection == css.FlexDirectionRowReverse || ps.FlexDirection == css.FlexDirectionColumnReverse
	// main axis: position of main-start, as a physical fraction
	mainStart := 0.0
	if (!column && rtl) != reverse {
		mainStart = 1
	}
	inlineStart := 0.0 // writing-mode start on the main axis
	if !column && rtl {
		inlineStart = 1
	}
	vk := vertKind(ps.WritingMode)
	var main float64
	switch ps.JustifyContent.Keyword {
	case css.AlignKeywordFlexEnd:
		main = 1 - mainStart
	case css.AlignKeywordCenter, css.AlignKeywordSpaceAround, css.AlignKeywordSpaceEvenly:
		main = 0.5
	case css.AlignKeywordStart:
		main = inlineStart
	case css.AlignKeywordEnd:
		main = 1 - inlineStart
	case css.AlignKeywordLeft:
		if !column {
			main = 0
		} else if vk != vertNone {
			if vk == vertRL {
				main = 1 - inlineStart
			} else {
				main = inlineStart
			}
		} else {
			main = inlineStart
		}
	case css.AlignKeywordRight:
		if !column {
			main = 1
		} else if vk != vertNone {
			if vk == vertRL {
				main = inlineStart
			} else {
				main = 1 - inlineStart
			}
		} else {
			main = inlineStart
		}
	default:
		main = mainStart
	}
	// cross axis
	crossStart := 0.0
	if column && rtl {
		crossStart = 1
	}
	wmStart := crossStart // writing-mode start on the cross axis
	if ps.FlexWrap == css.FlexWrapWrapReverse {
		crossStart = 1 - crossStart
	}
	a := c.Style.AlignSelf
	if a.Keyword == css.AlignKeywordAuto {
		a = ps.AlignItems
	}
	if vk != vertNone && (a.Keyword == css.AlignKeywordSelfStart || a.Keyword == css.AlignKeywordSelfEnd) {
		a = mapChildSelfAlign(a, c.Style, ps, vk)
	}
	selfStart := 0.0
	if column && c.Style.Direction == css.DirectionRtl {
		selfStart = 1
	}
	var cross float64
	switch a.Keyword {
	case css.AlignKeywordFlexEnd:
		cross = 1 - crossStart
	case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
		cross = 0.5
	case css.AlignKeywordStart, css.AlignKeywordBaseline:
		cross = wmStart
	case css.AlignKeywordEnd, css.AlignKeywordLastBaseline:
		cross = 1 - wmStart
	case css.AlignKeywordSelfStart:
		cross = selfStart
	case css.AlignKeywordSelfEnd:
		cross = 1 - selfStart
	case css.AlignKeywordLeft:
		if column {
			cross = 0
		} else if vk != vertNone {
			if vk == vertRL {
				cross = 1 - wmStart
			} else {
				cross = wmStart
			}
		} else {
			cross = wmStart
		}
	case css.AlignKeywordRight:
		if column {
			cross = 1
		} else if vk != vertNone {
			if vk == vertRL {
				cross = wmStart
			} else {
				cross = 1 - wmStart
			}
		} else {
			cross = wmStart
		}
	default:
		cross = crossStart
	}
	lx, ly := main, cross
	if column {
		lx, ly = cross, main
	}
	switch vk {
	case vertRL:
		return 1 - ly, lx, true
	case vertLR:
		return ly, lx, true
	case vertSLR:
		return ly, 1 - lx, true
	}
	return lx, ly, true
}

// gridStaticAlign returns where the static position of abspos box c, a
// child of a grid container, lies in its static-position rectangle, as
// fractions of the free space on each physical axis, from justify-self
// and align-self (normal and stretch align to the start), along with
// their safe overflow flags.
func gridStaticAlign(c *Box) (ax, ay float64, jSafe, aSafe bool) {
	ps := c.Parent.Style
	j := c.Style.JustifySelf
	if j.Keyword == css.AlignKeywordAuto {
		j = ps.JustifyItems
		if j.Keyword == css.AlignKeywordLegacy || j.Keyword == css.AlignKeywordAuto {
			j.Keyword = css.AlignKeywordNormal
		}
	}
	a := c.Style.AlignSelf
	if a.Keyword == css.AlignKeywordAuto {
		a = ps.AlignItems
	}
	if vk := vertKind(ps.WritingMode); vk != vertNone {
		// Physical coordinates for an escaping abspos child of a vertical
		// grid container: align-* maps to physical X (block axis) and
		// justify-* maps to physical Y (inline axis).
		bStart := 0.0
		if vk == vertRL {
			bStart = 1
		}
		// Child's start along physical X (block axis for vertical, inline for horizontal).
		cBlockX := 0.0
		switch vertKind(c.Style.WritingMode) {
		case vertRL:
			cBlockX = 1
		case vertNone:
			if c.Style.Direction == css.DirectionRtl {
				cBlockX = 1
			}
		}
		switch a.Keyword {
		case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordLastBaseline:
			ax = 1 - bStart
		case css.AlignKeywordSelfStart:
			ax = cBlockX
		case css.AlignKeywordSelfEnd:
			ax = 1 - cBlockX
		case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
			ax = 0.5
		case css.AlignKeywordLeft:
			ax = 0
		case css.AlignKeywordRight:
			ax = 1
		default:
			ax = bStart
		}
		iStart := 0.0
		if (vk == vertSLR) != (ps.Direction == css.DirectionRtl) {
			iStart = 1
		}
		lineLeft := 0.0
		if vk == vertSLR {
			lineLeft = 1
		}
		cInlineY := 0.0
		switch vertKind(c.Style.WritingMode) {
		case vertRL, vertLR:
			if c.Style.Direction == css.DirectionRtl {
				cInlineY = 1
			}
		case vertSLR:
			if c.Style.Direction != css.DirectionRtl {
				cInlineY = 1
			}
		}
		switch j.Keyword {
		case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordLastBaseline:
			ay = 1 - iStart
		case css.AlignKeywordSelfStart:
			ay = cInlineY
		case css.AlignKeywordSelfEnd:
			ay = 1 - cInlineY
		case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
			ay = 0.5
		case css.AlignKeywordLeft:
			ay = lineLeft
		case css.AlignKeywordRight:
			ay = 1 - lineLeft
		default:
			ay = iStart
		}
		return ax, ay, a.Safe, j.Safe
	}
	start := 0.0
	if ps.Direction == css.DirectionRtl {
		start = 1
	}
	jSafe = j.Safe
	switch j.Keyword {
	case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordLastBaseline:
		ax = 1 - start
	case css.AlignKeywordSelfStart:
		if c.Style.Direction != ps.Direction {
			ax = 1 - start
		} else {
			ax = start
		}
	case css.AlignKeywordSelfEnd:
		if c.Style.Direction != ps.Direction {
			ax = start
		} else {
			ax = 1 - start
		}
	case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
		ax = 0.5
	case css.AlignKeywordLeft:
		ax = 0
	case css.AlignKeywordRight:
		ax = 1
	default:
		ax = start
	}
	aSafe = a.Safe
	switch a.Keyword {
	case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordSelfEnd, css.AlignKeywordLastBaseline:
		ay = 1
	case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
		ay = 0.5
	}
	return ax, ay, jSafe, aSafe
}

// processInlineCBs lays out abspos boxes whose containing block is an
// inline box of root's inline formatting context.
func (l *lctx) processInlineCBs(root *Box) {
	if root.ifc == nil || len(l.absq) == 0 {
		return
	}
	for _, it := range root.ifc.items {
		if it.kind == itOpen && len(l.absq[it.box]) > 0 {
			l.layoutAbsFor(it.box)
		}
	}
}
