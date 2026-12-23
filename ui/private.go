package ui

import (
	"browser/a11y"
	"browser/internal/geom"
)

// The "Private" label of a private window: right of the shield in the
// toolbar, as Chromium's "Incognito" chip (windows.go opens private
// windows; theme.go gives them the private theme). The window title
// says it too.

// privLabelW is the toolbar width the label takes (chrome px).
const privLabelW = 86.0

// privateLabelShown reports whether the window shows the label: every
// private window (Ctrl+Shift+N, or a -private run).
func (b *Browser) privateLabelShown() bool { return b.cfg.Private }

// privateLabelSpace is the toolbar width the label takes (0: none).
func (b *Browser) privateLabelSpace() float64 {
	if !b.privateLabelShown() {
		return 0
	}
	return privLabelW
}

// privateLabelRect is the label, right of the star and the shield.
func (b *Browser) privateLabelRect() geom.Rect {
	ar := b.addressRect()
	return geom.RectXYWH(ar.Max.X+starW+b.shieldSpace()+b.jsSpace()+2, tabH+(toolH-28)/2, privLabelW-6, 28)
}

// paintPrivateLabel draws the label: a glasses glyph and "Private".
func (b *Browser) paintPrivateLabel(p *painter) {
	if !b.privateLabelShown() || !b.chromeShown() {
		return
	}
	r := b.privateLabelRect()
	p.round(r, r.H()/2, colSurface)
	cx, cy := r.Min.X+16, r.Min.Y+r.H()/2
	// hat brim and crown over two lenses (Chromium's incognito glyph)
	p.round(geom.RectXYWH(cx-7, cy-4, 14, 1.6), 0.8, colText)
	p.round(geom.RectXYWH(cx-4.5, cy-8, 9, 4.5), 1.5, colText)
	p.strokeRound(geom.RectXYWH(cx-7, cy+0.5, 5.5, 5.5), 2.75, 1.4, colText)
	p.strokeRound(geom.RectXYWH(cx+1.5, cy+0.5, 5.5, 5.5), 2.75, 1.4, colText)
	p.line(cx-1.5, cy+3, cx+1.5, cy+3, 1.2, colText)
	p.text("Private", r.Min.X+29, p.baseline(r.Min.Y, r.H()), r.Max.X-r.Min.X-31, colText)
}

// windowTitleSuffix is appended to the window title.
func (b *Browser) windowTitleSuffix() string {
	if b.privateLabelShown() {
		return " — Browser (Private)"
	}
	return " — Browser"
}

// privateLabelAX is the label's accessibility node (static text).
func (b *Browser) privateLabelAX() a11y.Node {
	return a11y.Node{ID: axPrivate, Parent: axToolbar, Role: a11y.RoleStaticText, Name: "Private window",
		NameFrom: a11y.NameFromContents, Bounds: b.dev(b.privateLabelRect()), States: a11y.StateShowing}
}
