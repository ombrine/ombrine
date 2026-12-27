package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout/fc"
)

// computeOverflow computes the scrollable overflow of every box, the scroll
// sizes of scroll containers and the document size.
func (t *Tree) computeOverflow() {
	root := t.Root
	if root == nil {
		t.docW, t.docH = t.vp.W, t.vp.H
		return
	}
	vpos := ovPos{x: root.X, y: root.Y, ckX: root.Style.Direction != css.DirectionRtl && root.vert == vertNone, ckY: root.vert == vertNone,
		ax: root.X, ay: root.Y, absOK: root.vert == vertNone}
	t.ovEsc = t.ovEsc[:0]
	ov := t.overflowOf(root, 0, vpos)
	// abspos boxes of the initial containing block that escaped a
	// scroll container or clipper (document coordinates)
	for _, e := range t.ovEsc {
		if e.cb == nil && !(ovPos{ckX: vpos.ckX, ckY: vpos.ckY}).unreachable(e.r) {
			ov = ov.union(geom4{e.r.x0 - root.X, e.r.y0 - root.Y, e.r.x1 - root.X, e.r.y1 - root.Y})
		}
	}
	t.ovEsc = t.ovEsc[:0]
	cvw, cvh := t.clientVP()
	t.docW = math.Max(cvw, root.X+ov.x1)
	if root.Style.Direction == css.DirectionRtl && root.vert == vertNone {
		// an RTL viewport scrolls towards the left: overflow past its
		// right (start) edge is unreachable, not scrollable (TODO: left
		// overflow, negative scroll offsets)
		t.docW = cvw
	}
	t.docH = math.Max(cvh, root.Y+ov.y1)
	t.docW = math.Min(t.docW, fc.MaxSize)
	t.docH = math.Min(t.docH, fc.MaxSize)
	t.clampViewportScroll()
}

// ovPos is the position of a box's border-box origin in the coordinates
// of its scroll container sc's scrollable overflow (sc nil: the viewport,
// in document coordinates), and which unreachable sides can be tested
// there: the top (ckY) and the left (ckX) of a horizontal LTR scroller.
// Both are off below a transform or a writing-mode rotation.
//
// ax, ay is the box's position in document coordinates, valid (absOK)
// when no transform or writing-mode rotation lies above it: escaping
// abspos boxes are placed with it.
type ovPos struct {
	sc       *Box
	x, y     float64
	ckX, ckY bool
	ax, ay   float64
	absOK    bool
}

// ovEscape is the overflow rect (document coordinates) of an abspos box
// whose containing block cb (nil: the initial containing block) lies
// outside a scroll container or clipper above it: it neither scrolls
// with that box nor counts in its overflow, but in cb's.
type ovEscape struct {
	cb *Box
	r  geom4
}

// escapesClip reports whether abspos box c has a scroll container or an
// overflow clipper between it and its containing block cb.
func escapesClip(c, cb *Box) bool {
	for p := c.Parent; p != nil && p != cb; p = p.Parent {
		if p.clipsOverflow() {
			return true
		}
	}
	return false
}

// unreachable reports whether rect r (border-box coordinates of a box at
// pos) reaches into the unreachable scrollable overflow region (above or
// left of the scroll origin) and lies wholly in it. Such an abspos box
// with all its overflow does not count when its containing block is the
// scroller (CSS Overflow 3 §2.2; Blink drops an out-of-flow child's
// overflow that clipping to the scroll origin leaves empty; overflow
// nested in other boxes stays unclipped), e.g. a skip link moved above the
// page with translateY(-100%).
func (pos ovPos) unreachable(r geom4) bool {
	const eps = 1.0 / 64
	return pos.ckY && pos.y+r.y1 <= eps && pos.y+r.y0 < -eps ||
		pos.ckX && pos.x+r.x1 <= eps && pos.x+r.x0 < -eps
}

// overflowOf returns the overflow rect of b (relative to its border-box
// origin) as seen by its parent and records scroll sizes. A subtree that
// the layout pass did not change (cleanRoot) keeps what an earlier call
// recorded, unless that depended on its position (ovUnreach) or on
// whether a transform or writing-mode rotation lies above it (absOK:
// escaped abspos boxes count where they escape to only below none). So
// does one whose escaping abspos boxes did not change either
// (cleanEscRoot), with their overflow given to their containing blocks
// again (replayOvEsc).
func (t *Tree) overflowOf(b *Box, depth int, pos ovPos) geom4 {
	if t.cleanRoot(b) && !b.ovUnreach && b.ovAbsOK == pos.absOK {
		return b.ovfl
	}
	if pos.absOK && b.ovAbsOK && !b.ovUnreach && t.cleanEscRoot(b) && t.replayOvEsc(b, pos) {
		return b.ovfl
	}
	b.ovSeq = assignSeq.Load()
	b.ovUnreach, b.ovEscP, b.ovAbsOK = false, false, pos.absOK
	escFrom := len(t.ovEsc)
	own := geom4{0, 0, b.W, b.H}
	if b.kind == kindInline || b.kind == kindText {
		own = geom4{}
	}
	if depth > maxBoxDepth+64 {
		b.ovfl = own
		return own
	}
	// the kids' positions: b's own, or b's padding box origin when b
	// scrolls them
	kpos := pos
	if b.isScrollContainer() && b.Parent != nil {
		kpos = ovPos{sc: b, x: -b.border.Left, y: -b.border.Top, ckX: b.Style.Direction != css.DirectionRtl && b.vert == vertNone, ckY: b.vert == vertNone,
			ax: pos.ax, ay: pos.ay, absOK: pos.absOK}
	}
	if b.vert != vertNone {
		kpos.ckX, kpos.ckY = false, false
	}
	if b.vert != vertNone || (hasTransform(b.Style) && b.kind != kindInline && b.kind != kindText) {
		kpos.absOK = false
	}
	var content geom4
	for _, c := range b.Kids {
		cpos := ovPos{sc: kpos.sc, x: kpos.x + c.X, y: kpos.y + c.Y, ckX: kpos.ckX, ckY: kpos.ckY,
			ax: kpos.ax + c.X, ay: kpos.ay + c.Y, absOK: kpos.absOK}
		transformed := hasTransform(c.Style) && c.kind != kindInline && c.kind != kindText
		if transformed {
			cpos.ckX, cpos.ckY = false, false
		}
		var cb *Box
		escapes := false
		if c.abspos && !(c.fixed && absCB(c) == nil) {
			cb = absCB(c)
			if escapes = kpos.absOK && escapesClip(c, cb); escapes {
				// its subtree's scroller is not ours
				cpos.ckX, cpos.ckY = false, false
			}
		}
		if c.abspos && c.lc != nil {
			// what replayOvEsc checks
			dec := ovDecSet
			if c.fixed && cb == nil {
				dec |= ovDecFixed
			}
			if escapes {
				dec |= ovDecEsc
			}
			c.lc.ovCB, c.lc.ovDec = cb, dec
		}
		if c.fixed && absCB(c) == nil {
			// fixed boxes scroll with the viewport, not the document, but
			// their own (scroll) overflow is still needed
			t.overflowOf(c, depth+1, cpos)
			continue
		}
		co := t.overflowOf(c, depth+1, cpos)
		b.ovUnreach = b.ovUnreach || c.ovUnreach
		b.ovEscP = b.ovEscP || c.ovEscP
		if co.empty() {
			continue
		}
		if transformed {
			m := localTransform(c)
			r := m.TransformRect(geom.Rect{Min: geom.Pt(co.x0, co.y0), Max: geom.Pt(co.x1, co.y1)})
			co = geom4{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}
		}
		if escapes {
			// counted in its containing block's overflow (below)
			b.ovEscP = true
			t.ovEsc = append(t.ovEsc, ovEscape{cb: cb, r: geom4{co.x0 + cpos.ax, co.y0 + cpos.ay, co.x1 + cpos.ax, co.y1 + cpos.ay}})
			continue
		}
		// abspos boxes the scroller contains (the initial containing
		// block, for the viewport): their overflow goes straight to it
		// (Blink; in-flow content keeps its unreachable overflow there)
		if c.abspos && (kpos.ckX || kpos.ckY) && cb == kpos.sc && (ovPos{x: kpos.x + c.X, y: kpos.y + c.Y, ckX: kpos.ckX, ckY: kpos.ckY}).unreachable(co) {
			b.ovUnreach = true
			continue
		}
		content = content.union(geom4{co.x0 + c.X, co.y0 + c.Y, co.x1 + c.X, co.y1 + c.Y})
	}
	if b.ovEscP && pos.absOK && len(t.ovEsc) > escFrom {
		// escaped abspos boxes b contains (recorded by its descendants;
		// the records before escFrom are of boxes outside b)
		k := escFrom
		for _, e := range t.ovEsc[escFrom:] {
			if e.cb != b {
				t.ovEsc[k] = e
				k++
				continue
			}
			r := geom4{e.r.x0 - pos.ax, e.r.y0 - pos.ay, e.r.x1 - pos.ax, e.r.y1 - pos.ay}
			if b.isScrollContainer() && b.Parent != nil && (ovPos{x: -b.border.Left, y: -b.border.Top, ckX: b.Style.Direction != css.DirectionRtl && b.vert == vertNone, ckY: b.vert == vertNone}).unreachable(r) {
				continue
			}
			content = content.union(r)
		}
		t.ovEsc = t.ovEsc[:k]
	}
	b.ovEscP = len(t.ovEsc) > escFrom // records left for a containing block above
	if b.marker() != nil {
		m := b.marker()
		content = content.union(geom4{m.X, m.Y, m.X + m.W, m.Y + m.H})
	}
	for _, ln := range b.lines {
		for _, fr := range ln.frags {
			if fr.kind == fragText || fr.kind == fragBox {
				content = content.union(geom4{fr.x, fr.y, fr.x + fr.w, fr.y + fr.h})
			}
		}
		if ln.hasContent && !content.empty() {
			// line boxes (including the strut below the baseline) take
			// part in the scrollable overflow's block extent
			content.y0 = math.Min(content.y0, ln.y)
			content.y1 = math.Max(content.y1, ln.y+ln.h)
		}
		if ln.ellX1 > ln.x {
			// text-overflow only changes painting: the truncated content
			// still counts as scrollable overflow
			content = content.union(geom4{ln.x, ln.y, ln.ellX1, ln.y + ln.h})
		}
	}
	if b.kind == kindGrid && (b.isScrollContainer() || b.clipsOverflow()) {
		if g := b.grid(); g != nil && (g.gridW > 0 || g.gridH > 0) {
			// The grid itself (all tracks and gutters) contributes to the
			// grid container's scrollable overflow area (CSS Grid §6.1).
			if b.vert == vertLR {
				// vertLR mirrors logical y into [cw-y1, cw-y0] before vmat.
				cw := b.contentW()
				content = content.union(geom4{0, cw - g.gridH, g.gridW, cw})
			} else {
				cx, cy := b.contentX(), b.contentY()
				if b.vert != vertNone {
					cx, cy = 0, 0
				}
				content = content.union(geom4{cx, cy, cx + g.gridW, cy + g.gridH})
			}
		}
	}
	if b.vert != vertNone && !content.empty() {
		r := b.vmat().TransformRect(geom.Rect{Min: geom.Pt(content.x0, content.y0), Max: geom.Pt(content.x1, content.y1)})
		content = geom4{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}
	}
	if r, ok := t.fieldOverflow(b); ok { // a textarea's text (fieldtext.go)
		if b.clipsOverflow() {
			content = content.union(r)
		} else {
			// overflow: visible: painting clips the text all the same, so
			// it is not overflow of the ancestors; only ScrollInfo has it
			b.setScrollSize(clampf(r.x1-b.border.Left+b.padding.Right), clampf(r.y1-b.border.Top+b.padding.Bottom))
		}
	}
	if b.isScrollContainer() && b.Parent != nil {
		// scrollable area: content plus the end padding, from the padding
		// box origin (extending in the scrollable overflow direction on each
		// axis: negative X/Y for RTL, reversed flex, or vertical writing modes)
		px, py := b.border.Left, b.border.Top
		cw, ch := b.clientSize()
		sw, sh := cw, ch
		if !content.empty() {
			negX, negY := scrollOverflowNeg(b)
			if negX {
				sw = math.Max(sw, px+cw-content.x0+b.padding.Left)
			} else {
				sw = math.Max(sw, content.x1-px+b.padding.Right-b.sbW())
			}
			if negY {
				sh = math.Max(sh, py+ch-content.y0+b.padding.Top)
			} else {
				sh = math.Max(sh, content.y1-py+b.padding.Bottom-b.sbH())
			}
		}
		sw, sh = clampf(sw), clampf(sh)
		if sw != b.scrollW() || sh != b.scrollH() {
			t.ovScroll = true
		}
		b.setScrollSize(sw, sh)
		b.clampScroll()
		b.ovfl = own
		return own
	}
	if b.clipsOverflow() && b.Parent != nil {
		// overflow: clip is not a scroll container, but its scroll size
		// (scrollWidth/Height) still covers the clipped content
		cw, ch := b.clientSize()
		sw, sh := cw, ch
		if !content.empty() {
			sw = math.Max(sw, content.x1-b.border.Left+b.padding.Right)
			sh = math.Max(sh, content.y1-b.border.Top+b.padding.Bottom)
		}
		sw, sh = clampf(sw), clampf(sh)
		if sw != b.scrollW() || sh != b.scrollH() {
			t.ovScroll = true
		}
		b.setScrollSize(sw, sh)
		cx, cy := b.clipAxes()
		if cx {
			content.x0, content.x1 = math.Max(content.x0, 0), math.Min(content.x1, b.W)
		}
		if cy {
			content.y0, content.y1 = math.Max(content.y0, 0), math.Min(content.y1, b.H)
		}
	}
	b.ovfl = own.union(content)
	return b.ovfl
}

// cleanEscRoot is cleanRoot for a box whose layout queued escaping
// abspos descendants (layoutEntry.esc): its subtree is unchanged since
// its overflow was computed if, beside cleanRoot's conditions, none of
// those boxes was laid out again in this pass or moved since then
// (layoutEntry.moved: their containing block places them after b's
// layout, possibly elsewhere relative to b). b's overflow, which holds
// those of them that no clipper separates from b, is then still valid;
// replayOvEsc gives the others to their containing blocks.
func (t *Tree) cleanEscRoot(b *Box) bool {
	e := b.lc
	pass := t.geo
	if pass == 0 || e == nil || !e.valid || e.made == pass || len(e.esc) == 0 || b.inLay != 0 || b.swapAt > b.ovSeq {
		return false
	}
	if len(e.esc) > maxEscReplay {
		return false
	}
	for _, c := range e.esc {
		ce := c.lc
		if ce == nil || !ce.valid || ce.made == pass || ce.moved > b.ovSeq || c.inLay != 0 {
			return false
		}
	}
	return true
}

// maxEscReplay bounds the escaping boxes replayOvEsc walks for one box
// (each walk is linear in the depth): beyond it the subtree is visited.
const maxEscReplay = 64

// replayOvEsc records, for a subtree that cleanEscRoot found unchanged,
// the overflow of its escaping abspos boxes as overflowOf would (b at
// pos): those with a scroll container or clipper between them and their
// containing block, reached from b through boxes without transforms or
// writing-mode rotations. It reports false, recording nothing, when a
// box is not in b's subtree.
func (t *Tree) replayOvEsc(b *Box, pos ovPos) bool {
	start := len(t.ovEsc)
	fail := func() bool {
		t.ovEsc = t.ovEsc[:start]
		return false
	}
	for _, c := range b.lc.esc {
		x, y := 0.0, 0.0
		absOK := true
		p := c
		for n := 0; p != b; n++ {
			if p == nil || n > maxBoxDepth+64 {
				return fail()
			}
			x, y = x+p.X, y+p.Y
			p = p.Parent
			if p != nil && (p.vert != vertNone || hasTransform(p.Style) && p.kind != kindInline && p.kind != kindText) {
				absOK = false // (b included: the kids' positions)
			}
		}
		// counted as the last computation did (an ancestor outside b
		// may have become its containing block, or one for fixed
		// boxes, as filters do)
		cb := absCB(c)
		dec := ovDecSet
		fixed := c.fixed && cb == nil
		if fixed {
			dec |= ovDecFixed
		}
		esc := !fixed && absOK && escapesClip(c, cb)
		if esc {
			dec |= ovDecEsc
		}
		if c.lc.ovDec != dec || c.lc.ovCB != cb {
			return fail()
		}
		if !esc {
			continue // in b's overflow (in its parent's, transformed), or in none
		}
		co := c.ovfl
		if co.empty() {
			continue
		}
		if hasTransform(c.Style) && c.kind != kindInline && c.kind != kindText {
			m := localTransform(c)
			r := m.TransformRect(geom.Rect{Min: geom.Pt(co.x0, co.y0), Max: geom.Pt(co.x1, co.y1)})
			co = geom4{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}
		}
		t.ovEsc = append(t.ovEsc, ovEscape{cb: cb, r: geom4{co.x0 + pos.ax + x, co.y0 + pos.ay + y, co.x1 + pos.ax + x, co.y1 + pos.ay + y}})
	}
	b.ovEscP = len(t.ovEsc) > start
	return true
}

// localTransform returns c's transform in its own border-box coordinates.
func localTransform(c *Box) geom.Matrix {
	cs := c.Style
	w, h := c.W, c.H
	ox := fc.LengthOr(cs.TransformOrigin.X, w, w/2)
	oy := fc.LengthOr(cs.TransformOrigin.Y, h, h/2)
	m := cs.EffectiveTransform().Matrix(w, h)
	if !finite(m.A) || !finite(m.B) || !finite(m.C) || !finite(m.D) || !finite(m.E) || !finite(m.F) {
		return geom.Identity
	}
	return geom.Translate(ox, oy).Mul(m).Mul(geom.Translate(-ox, -oy))
}

// clientSize returns the padding box size without scrollbar gutters.
func (b *Box) clientSize() (float64, float64) {
	return math.Max(0, b.W-b.border.H()-b.sbW()), math.Max(0, b.H-b.border.V()-b.sbH())
}

// clientVP returns the viewport size without the viewport scrollbar.
func (t *Tree) clientVP() (float64, float64) {
	return math.Max(0, t.vp.W-t.vsb), t.vp.H
}

func (b *Box) clampScroll() {
	cw, ch := b.clientSize()
	maxX := math.Max(0, b.scrollW()-cw)
	maxY := math.Max(0, b.scrollH()-ch)
	x := clampRange(b.scrollX(), 0, maxX)
	y := clampRange(b.scrollY(), 0, maxY)
	if b.Style.OverflowX == css.OverflowClip || b.Style.OverflowX == css.OverflowVisible {
		x = 0
	}
	if b.Style.OverflowY == css.OverflowClip || b.Style.OverflowY == css.OverflowVisible {
		y = 0
	}
	b.setScrollPos(x, y)
}

func clampRange(v, lo, hi float64) float64 {
	if !(v > lo) {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (t *Tree) clampViewportScroll() {
	cvw, cvh := t.clientVP()
	t.scrollX = clampRange(t.scrollX, 0, math.Max(0, t.docW-cvw))
	t.scrollY = clampRange(t.scrollY, 0, math.Max(0, t.docH-cvh))
}

// SetScroll sets the scroll offset of element n's scroll container (nil:
// the viewport). Offsets are clamped to the scrollable range. Painting and
// queries pick the new offsets up without a relayout.
func (t *Tree) SetScroll(n *dom.Node, x, y float64) {
	if t == nil {
		return
	}
	t.scrollGen++ // hit results may change (HitState)
	b := t.boxOf[n]
	if n == nil || (t.doc != nil && (n == t.doc.DocumentElement() ||
		// quirks mode: body is the scrolling element, unless it is its
		// own scroll container (its overflow was not propagated)
		n == t.doc.Body() && t.doc.Mode == dom.Quirks && (b == nil || !b.isScrollContainer()))) {
		t.scrollX, t.scrollY = x, y
		t.clampViewportScroll()
		return
	}
	t.dropBandMemo()              // items under the scroller moved (bandmemo.go)
	if t.setListBoxScroll(n, y) { // listbox.go
		return
	}
	if b == nil || !b.isScrollContainer() || b.Parent == nil {
		return
	}
	b.setScrollPos(x, y)
	b.clampScroll()
}

// IsScrollContainer reports whether n's box is a scroll container of its
// own (false for the root and for a body whose overflow was propagated to
// the viewport).
func (t *Tree) IsScrollContainer(n *dom.Node) bool {
	if t == nil || n == nil {
		return false
	}
	b := t.boxOf[n]
	return b != nil && b.Parent != nil && b.isScrollContainer()
}

// ScrollPosition returns the current scroll offset of n (nil: viewport).
func (t *Tree) ScrollPosition(n *dom.Node) (x, y float64) {
	if t == nil {
		return 0, 0
	}
	if n == nil || (t.doc != nil && n == t.doc.DocumentElement()) {
		return t.scrollX, t.scrollY
	}
	if b := t.boxOf[n]; b != nil {
		return b.scrollX(), b.scrollY()
	}
	return 0, 0
}

// ScrollInfo returns the scroll size and client size of n (nil: viewport).
func (t *Tree) ScrollInfo(n *dom.Node) (scrollW, scrollH, clientW, clientH float64) {
	if t == nil {
		return
	}
	if n == nil || (t.doc != nil && n == t.doc.DocumentElement()) {
		cvw, cvh := t.clientVP()
		return t.docW, t.docH, cvw, cvh
	}
	if sw, sh, cw, ch, ok := t.listBoxScrollInfo(n); ok { // listbox.go
		return sw, sh, cw, ch
	}
	b := t.boxOf[n]
	if b == nil {
		return t.foreignScrollInfo(n)
	}
	if b.kind == kindInline || b.kind == kindText {
		return
	}
	cw, ch := b.clientSize()
	if b.isScrollContainer() && b.Parent != nil {
		return math.Max(b.scrollW(), cw), math.Max(b.scrollH(), ch), cw, ch
	}
	sw, sh := cw, ch
	if !b.ovfl.empty() {
		sw = math.Max(sw, b.ovfl.x1-b.border.Left)
		sh = math.Max(sh, b.ovfl.y1-b.border.Top)
	}
	if (b.clipsOverflow() || isTextarea(b)) && b.Parent != nil {
		sw, sh = math.Max(sw, b.scrollW()), math.Max(sh, b.scrollH())
	}
	return sw, sh, cw, ch
}

// stickyOffset returns the sticky-position shift of b for the current
// scroll offsets (basic implementation: nearest scroll container or the
// viewport, constrained by the containing block).
func (t *Tree) stickyOffset(b *Box) (float64, float64) {
	cs := b.Style
	var sc *Box
	for p := b.Parent; p != nil; p = p.Parent {
		if p.isScrollContainer() && p.Parent != nil {
			sc = p
			break
		}
	}
	var vx, vy, vw, vh float64
	if sc == nil {
		cvw, cvh := t.clientVP()
		vx, vy, vw, vh = t.scrollX, t.scrollY, cvw, cvh
		if t.print != nil {
			// printing: the viewport is not scrolled to each page (that
			// is for position: fixed only), so a sticky header is printed
			// once, in place, as in Chromium
			vx, vy = 0, 0
		}
	} else {
		cw, ch := sc.clientSize()
		vx, vy, vw, vh = sc.ax+sc.border.Left+sc.scrollX(), sc.ay+sc.border.Top+sc.scrollY(), cw, ch
	}
	x, y := b.ax, b.ay
	if sc != nil {
		// b.ax/ay are unscrolled; the visible rect is expressed in the same
		// (unscrolled) space via the scroll offset added above
	}
	dx, dy := 0.0, 0.0
	p := b.Parent
	if p == nil {
		return 0, 0
	}
	switch b.kind {
	case kindRow, kindRowGroup, kindCell:
		// table-internal boxes: the containing block is the table grid
		// box, so a sticky header row stays for the whole table
		for i := 0; p != nil && p.kind != kindTable && i < 4; i++ {
			p = p.Parent
		}
		if p == nil {
			return 0, 0
		}
	}
	// containing block content box (absolute)
	cbx0, cby0 := p.ax+p.contentX(), p.ay+p.contentY()
	cbx1, cby1 := cbx0+p.contentW(), cby0+p.contentH()
	if p == sc {
		// the scroll container's content area extends over its whole
		// scrollable overflow
		cbx1 = math.Max(cbx1, p.ax+p.border.Left+p.scrollW()-p.padding.Right)
		cby1 = math.Max(cby1, p.ay+p.border.Top+p.scrollH()-p.padding.Bottom)
	}
	if v, ok := fc.Length(cs.Top, vh); ok {
		if y < vy+v { // the border box, not the margin box, sticks
			dy = vy + v - y
			dy = math.Min(dy, math.Max(0, cby1-(y+b.H+b.margin.Bottom)))
		}
	}
	if v, ok := fc.Length(cs.Bottom, vh); ok && dy == 0 {
		if y+b.H > vy+vh-v {
			dy = vy + vh - v - (y + b.H)
			dy = math.Max(dy, math.Min(0, cby0-(y-b.margin.Top)))
		}
	}
	if v, ok := fc.Length(cs.Left, vw); ok {
		if x < vx+v {
			dx = vx + v - x
			dx = math.Min(dx, math.Max(0, cbx1-(x+b.W+b.margin.Right)))
		}
	}
	if v, ok := fc.Length(cs.Right, vw); ok && dx == 0 {
		if x+b.W > vx+vw-v {
			dx = vx + vw - v - (x + b.W)
			dx = math.Max(dx, math.Min(0, cbx0-(x-b.margin.Left)))
		}
	}
	return dx, dy
}

// scrollOverflowNeg reports whether the scrollable overflow direction of scroll
// container b extends in the negative physical X / Y direction (CSS Overflow 3
// §2.2, CSS Flexbox §5.1). Scoped to flex containers so non-flex scroll
// behavior stays unchanged.
func scrollOverflowNeg(b *Box) (negX, negY bool) {
	cs := b.Style
	if cs == nil || b.kind != kindFlex {
		return false, false
	}
	rtl := cs.Direction == css.DirectionRtl
	row := cs.FlexDirection == css.FlexDirectionRow || cs.FlexDirection == css.FlexDirectionRowReverse
	dirRev := cs.FlexDirection == css.FlexDirectionRowReverse || cs.FlexDirection == css.FlexDirectionColumnReverse
	wrapRev := cs.FlexWrap == css.FlexWrapWrapReverse
	var logNegX, logNegY bool
	if row {
		logNegX = rtl != dirRev
		logNegY = wrapRev
	} else {
		logNegX = rtl != wrapRev
		logNegY = dirRev
	}
	switch b.vert {
	case vertRL:
		return !logNegY, logNegX
	case vertLR:
		return logNegY, logNegX
	case vertSLR:
		return logNegY, !logNegX
	default:
		return logNegX, logNegY
	}
}
