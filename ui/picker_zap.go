package ui

import (
	"image"

	"browser/internal/geom"
	"browser/internal/i18n"
)

// Zap mode (uBlock Origin's element zapper): every click on the page
// hides the element under the pointer for this page only (no filter is
// saved, nothing in the DOM changes) and the mode stays on; Backspace or
// "Undo" shows the latest zapped element again; Esc, a right click or
// "Done" leave. The hover highlight and the panel are the picker's.

// startZap enters zap mode on tab t.
func (b *Browser) startZap(t *tab) {
	b.startEPick(t, image.Point{}, false)
	if b.epick.on {
		b.epick.zap = true
	}
}

// epickZapAt zaps the element at a page frame point.
func (b *Browser) epickZapAt(pt image.Point) {
	pk := &b.epick
	seq := pk.seq
	pk.hover.OK = false
	pk.t.page.PickerZap(pt.X, pt.Y, func(ok bool) {
		b.post(func() {
			if !b.epick.on || b.epick.seq != seq {
				return
			}
			if ok {
				b.epick.zapped++
				b.epick.msg = ""
			} else {
				b.epick.msg = i18n.T("picker_zap.nothing", "Nothing to zap here.")
			}
			b.epickHover(pt) // what is under the pointer now
			b.dirtyPg = true
		})
	})
}

// epickUnzap shows the latest zapped element again.
func (b *Browser) epickUnzap() {
	pk := &b.epick
	if pk.zapped == 0 {
		return
	}
	seq := pk.seq
	pk.t.page.PickerUnzap(func(ok bool) {
		b.post(func() {
			if b.epick.on && b.epick.seq == seq && ok && b.epick.zapped > 0 {
				b.epick.zapped--
				b.dirtyPg = true
			}
		})
	})
}

// paintZapPanel is the panel in zap mode.
func (b *Browser) paintZapPanel(p *painter, top float64) {
	pk := &b.epick
	w := min(pickPanelW, b.uiW()-24)
	inner := w - 28
	// long texts wrap: the panel grows rather than eliding them
	hint := i18n.T("picker_zap.hint", "Click an element to hide it on this page. Esc to leave.")
	if pk.hover.OK {
		hint = i18n.T("picker_zap.hint_hover", "Click to hide {element}", "element", pk.hover.Label)
	}
	hl := wrapLines(p, hint, inner, 3) // fitlayout.go
	n := i18n.T("picker_zap.count", "{n, plural, =0 {Nothing hidden yet} one {# element hidden until you leave the page} other {# elements hidden until you leave the page}}", "n", max(pk.zapped, 0))
	nl := wrapLines(p, n, inner, 2)
	h := 92.0 + 18*float64(len(hl)+len(nl)-2)
	if pk.msg != "" {
		h += 20
	}
	x, y := b.uiW()-w-24, b.uiH()-h-12
	if y < top+8 {
		y = top + 8
	}
	panel := geom.RectXYWH(x, y, w, h)
	if hr := pk.hover.Rect; pk.hover.OK {
		hr = hr.Add(image.Pt(b.pageX(), 0))
		c := geom.Rect{Min: geom.Pt(float64(hr.Min.X)/b.scale, float64(hr.Min.Y+b.ch)/b.scale),
			Max: geom.Pt(float64(hr.Max.X)/b.scale, float64(hr.Max.Y+b.ch)/b.scale)}
		if !c.Intersect(panel).Empty() && c.W() < b.uiW()/2 {
			panel = geom.RectXYWH(12, y, w, h)
		}
	}
	pk.panel = panel
	p.round(panel.Inset(-1, -1, -1, -1), 9, colPopupLine)
	p.round(panel, 8, colPopup)
	cx, cy := panel.Min.X+14, panel.Min.Y+10
	undo, done := i18n.T("common.undo", "Undo"), i18n.T("common.done", "Done")
	uw, dw := fitW(p, undo, 60, 10), fitW(p, done, 56, 10)
	p.text(i18n.T("picker_zap.title", "Zap elements"), cx, cy+13, inner-uw-8-dw-4, colText)
	b.epickButton(p, "undo", undo, geom.RectXYWH(panel.Max.X-14-dw-8-uw, cy-2, uw, 24), pk.zapped == 0)
	b.epickButton(p, "quit", done, geom.RectXYWH(panel.Max.X-14-dw, cy-2, dw, 24), false)
	cy += 30
	for _, s := range hl {
		p.text(s, cx, cy+13, inner, colTextDim)
		cy += 18
	}
	cy += 4
	for _, s := range nl {
		p.text(s, cx, cy+13, inner, colText)
		cy += 18
	}
	if pk.msg != "" {
		p.text(pk.msg, cx, cy+15, inner, colError)
	}
}
