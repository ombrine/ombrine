package ui

import (
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
)

// Painting of the touch overlay (touchsel.go): selection handles and
// toolbar, overlay scroll indicators, picker sheets (touchsheet.go). It
// is drawn over the page frame right after the page is copied to the
// window (render). Whatever it drew is first restored from the page
// frame (paintPageRect), so its translucent parts never blend twice;
// touchOverlayChanged marks the old and new areas for the next render.

// tovLayout is what the overlay draws (chrome px).
type tovLayout struct {
	handle   [2]bool
	hc       [2]geom.Point // round part's centre
	caret    [2]geom.Point // the end's caret bottom
	bar      geom.Rect
	btns     []tselButton
	vbar     geom.Rect
	hbar     geom.Rect
	indAlpha float64
}

func (b *Browser) touchOverlayLayout() tovLayout {
	var l tovLayout
	ov := &b.tch.ov
	if b.scale <= 0 || b.w <= 0 {
		return l
	}
	top := float64(b.ch) / b.scale
	px := float64(b.pageX()) / b.scale
	W, H := b.uiW(), b.uiH()
	if b.tselShown() {
		s := &ov.sel
		o := b.pageOrigin()
		for h := 0; h < 2; h++ {
			if c, ok := b.tselHandleCenter(h); ok {
				r := s.Start
				if h == 1 {
					r = s.End
				}
				l.handle[h], l.hc[h] = true, c
				l.caret[h] = geom.Pt(float64(r.Min.X+o.X)/b.scale, float64(r.Max.Y+o.Y)/b.scale)
			}
		}
		if !b.tselDragging() {
			p := b.painter(nil)
			btns := b.tselButtons()
			w := 0.0
			ws := make([]float64, len(btns))
			for i, bt := range btns {
				ws[i] = p.measure(tselLabel(bt.id)) + 2*tselBarPad
				w += ws[i]
			}
			if maxW := math.Min(tselBarMaxW, W-px-8); w > maxW && w > 0 {
				k := maxW / w
				for i := range ws {
					ws[i] *= k
				}
				w = maxW
			}
			r0 := chromeRectOf(s.Start, o, b.scale)
			r1 := chromeRectOf(s.End, o, b.scale)
			cx := px + (W-px)/2
			if math.Abs(r0.Min.Y-r1.Min.Y) < 4 {
				cx = (r0.Min.X + r1.Max.X) / 2
			}
			y := r0.Min.Y - tselBarGap - tselBarH
			if y < top+4 {
				y = r1.Max.Y + 2*tselHandleR + tselBarGap
				if s.Collapsed {
					y = r1.Max.Y + tselBarGap
				}
			}
			if y+tselBarH > H-4 || y < top+4 {
				y = top + (H-top-tselBarH)/2
			}
			x := math.Max(px+4, math.Min(cx-w/2, W-4-w))
			l.bar = geom.RectXYWH(x, y, w, tselBarH)
			bx := x
			for i, bt := range btns {
				bt.r = geom.RectXYWH(bx, y, ws[i], tselBarH)
				bx += ws[i]
				l.btns = append(l.btns, bt)
			}
		}
	}
	if a := b.tindAlpha(); a > 0 && ov.sheet == nil {
		in := &ov.ind
		o := b.pageOrigin()
		pw, ph := b.pageSize()
		area := chromeRectOf(image.Rect(0, 0, pw, ph), o, b.scale)
		r := chromeRectOf(in.s.Rect, o, b.scale).Intersect(area)
		if r.W() > 3*tindMinLen/2 && r.H() > 3*tindMinLen/2 {
			l.indAlpha = a
			if v := in.s.V; v[1] > v[0] {
				y0, y1 := thumbSpan(r.Min.Y, r.H(), v)
				l.vbar = geom.Rect{Min: geom.Pt(r.Max.X-tindMargin-tindThick, y0), Max: geom.Pt(r.Max.X-tindMargin, y1)}
			}
			if h := in.s.H; h[1] > h[0] {
				x0, x1 := thumbSpan(r.Min.X, r.W()-tindThick-tindMargin, h)
				l.hbar = geom.Rect{Min: geom.Pt(x0, r.Max.Y-tindMargin-tindThick), Max: geom.Pt(x1, r.Max.Y-tindMargin)}
			}
		}
	}
	return l
}

// thumbSpan places a thumb covering fractions f of a track at start
// with length n, at least tindMinLen long.
func thumbSpan(start, n float64, f [2]float64) (float64, float64) {
	a, z := start+f[0]*n, start+f[1]*n
	if z-a < tindMinLen {
		mid := (a + z) / 2
		a = math.Max(start, mid-tindMinLen/2)
		z = math.Min(start+n, a+tindMinLen)
		a = math.Max(start, z-tindMinLen)
	}
	return a, z
}

// chromeRectOf converts a page-area device rectangle to chrome px.
func chromeRectOf(r image.Rectangle, o image.Point, scale float64) geom.Rect {
	r = r.Add(o)
	return geom.Rect{Min: geom.Pt(float64(r.Min.X)/scale, float64(r.Min.Y)/scale),
		Max: geom.Pt(float64(r.Max.X)/scale, float64(r.Max.Y)/scale)}
}

// touchOverlayRects are the window device rectangles l paints.
func (b *Browser) touchOverlayRects(l tovLayout) []image.Rectangle {
	var out []image.Rectangle
	dev := func(r geom.Rect) {
		if r.Empty() {
			return
		}
		ir := image.Rect(int(math.Floor(r.Min.X*b.scale)), int(math.Floor(r.Min.Y*b.scale)),
			int(math.Ceil(r.Max.X*b.scale)), int(math.Ceil(r.Max.Y*b.scale)))
		if b.buf != nil {
			ir = ir.Intersect(b.buf.Rect)
		}
		if !ir.Empty() {
			out = append(out, ir)
		}
	}
	for h := 0; h < 2; h++ {
		if l.handle[h] {
			c := l.hc[h]
			e := tselHandleR + 2
			dev(geom.Rect{Min: geom.Pt(c.X-e, c.Y-tselHandleR-2-1), Max: geom.Pt(c.X+e, c.Y+e)})
		}
	}
	if !l.bar.Empty() {
		dev(l.bar.Inset(-6, -6, -6, -6))
	}
	if l.indAlpha > 0 {
		dev(l.vbar.Inset(-1, -1, -1, -1))
		dev(l.hbar.Inset(-1, -1, -1, -1))
	}
	return out
}

// touchOverlayChanged schedules a render of the overlay's old and new
// areas.
func (b *Browser) touchOverlayChanged() {
	ov := &b.tch.ov
	if ov.sheet != nil {
		b.sheetDirty() // touchsheet.go
		return
	}
	o := b.pageOrigin()
	for _, r := range ov.drawn {
		b.pgRect = b.pgRect.Union(r.Sub(o))
	}
	for _, r := range b.touchOverlayRects(b.touchOverlayLayout()) {
		b.pgRect = b.pgRect.Union(r.Sub(o))
	}
}

// paintTouchOverlay draws the overlay when dirty (window device px)
// touches it; it returns what it repainted.
func (b *Browser) paintTouchOverlay(dirty image.Rectangle) image.Rectangle {
	ov := &b.tch.ov
	if b.buf == nil {
		return image.Rectangle{}
	}
	if ov.sheet != nil {
		ov.drawn = nil
		return b.paintSheet(dirty) // touchsheet.go
	}
	l := b.touchOverlayLayout()
	rects := b.touchOverlayRects(l)
	if len(rects) == 0 && len(ov.drawn) == 0 {
		return image.Rectangle{}
	}
	need := false
	for _, r := range rects {
		need = need || r.Overlaps(dirty)
	}
	for _, r := range ov.drawn {
		need = need || r.Overlaps(dirty)
	}
	if !need {
		return image.Rectangle{}
	}
	var out image.Rectangle
	o := b.pageOrigin()
	for _, r := range ov.drawn {
		out = out.Union(b.paintPageRect(r.Sub(o)))
	}
	for _, r := range rects {
		out = out.Union(b.paintPageRect(r.Sub(o)))
		out = out.Union(r)
	}
	ov.drawn = rects
	ov.btns = l.btns
	p := b.painter(b.buf)
	if l.indAlpha > 0 {
		// the page's scheme, not the chrome's: the thumbs are over the page
		col := withAlpha(themeLight.Text, uint8(math.Round(110*l.indAlpha)))
		if b.pagesPreferDark() {
			col = withAlpha(themeDark.Text, uint8(math.Round(120*l.indAlpha)))
		}
		if !l.vbar.Empty() {
			p.round(l.vbar, tindThick/2, col)
		}
		if !l.hbar.Empty() {
			p.round(l.hbar, tindThick/2, col)
		}
	}
	for h := 0; h < 2; h++ {
		if l.handle[h] {
			b.paintTselHandle(p, h, l.hc[h], l.caret[h])
		}
	}
	if !l.bar.Empty() {
		p.round(l.bar.Inset(-1, -1, -2, -1), 9, colShadow)
		p.round(l.bar, 8, colPopup)
		for i, bt := range l.btns {
			if i > 0 {
				p.rect(geom.RectXYWH(bt.r.Min.X, bt.r.Min.Y+10, 1, bt.r.H()-20), colPopupLine)
			}
			lb := tselLabel(bt.id)
			tw := math.Min(p.measure(lb), bt.r.W()-8)
			p.text(lb, bt.r.Min.X+(bt.r.W()-tw)/2, p.baseline(bt.r.Min.Y, bt.r.H()), bt.r.W()-8, colText)
		}
	}
	return out
}

// paintTselHandle draws a teardrop selection handle: a disc under the
// caret with its corner at the caret, pointing up-right for the start
// and up-left for the end.
func (b *Browser) paintTselHandle(p *painter, h int, c, caret geom.Point) {
	col := colFocus
	var path gfx.Path
	path.Circle(c.X, c.Y, tselHandleR)
	p.c.Fill(&path, gfx.NonZero, col)
	sq := geom.Rect{Min: geom.Pt(c.X, c.Y-tselHandleR), Max: geom.Pt(c.X+tselHandleR, c.Y)}
	if h == 1 {
		sq = geom.Rect{Min: geom.Pt(c.X-tselHandleR, c.Y-tselHandleR), Max: geom.Pt(c.X, c.Y)}
	}
	p.rect(sq, col)
}
