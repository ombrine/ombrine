package ui

import (
	"math"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The unresponsive-page bar of the phone layout. On a desktop the status
// bubble says "Press Esc or the stop button" (hang.go); a phone has
// neither, so the phone layout shows a bar at the bottom of the page
// instead, as Chrome on Android does: "This page isn't responding" with
// Wait (hides the bar until the page responds again) and Stop (stops the
// script, engine.Page.StopScript). The system Back button is Wait.

const (
	hbBtnPad = 16.0 // a button's text padding
	hbMargin = 8.0  // around the bar
)

// hangBarShown reports whether the bar is on screen.
func (b *Browser) hangBarShown() bool {
	t := b.cur()
	return t != nil && t.hung && b.phoneLayout() && b.chromeShown() && b.ph.hangWait != t && !b.tabSwitcherOpen()
}

func hangBarText() string {
	return i18n.T("phone_hang.notice", "This page isn't responding")
}

// hangBarLabels are the buttons' labels.
func hangBarLabels() (wait, stop string) {
	return i18n.T("phone_hang.wait", "Wait"), i18n.T("phone_layout.stop", "Stop")
}

// hangBarParts lays the bar out: one row when the message and the
// buttons fit side by side, else the message above the buttons.
func (b *Browser) hangBarParts(p *painter) (bar, msg, wait, stop geom.Rect) {
	W, H := b.uiW(), b.uiH()
	lw, ls := hangBarLabels()
	ww, sw := p.measure(lw)+2*hbBtnPad, p.measure(ls)+2*hbBtnPad
	inner := W - 2*hbMargin
	tw := p.measure(hangBarText())
	h := phToolH
	twoRows := 16+tw+8+ww+sw+8 > inner
	if twoRows {
		h = phToolH + phBtnS
	}
	bar = geom.RectXYWH(hbMargin, H-hbMargin-h, inner, h)
	by := bar.Max.Y - (phToolH-phBtnS)/2 - phBtnS
	stop = geom.RectXYWH(bar.Max.X-8-sw, by, sw, phBtnS)
	wait = geom.RectXYWH(stop.Min.X-ww, by, ww, phBtnS)
	if twoRows {
		msg = geom.RectXYWH(bar.Min.X+16, bar.Min.Y, inner-32, phToolH)
	} else {
		msg = geom.RectXYWH(bar.Min.X+16, bar.Min.Y, math.Max(0, wait.Min.X-8-bar.Min.X-16), h)
	}
	return
}

// hangBarRect is the bar (chrome px), for the overlays (browse.go).
func (b *Browser) hangBarRect() (geom.Rect, bool) {
	if !b.hangBarShown() {
		return geom.Rect{}, false
	}
	bar, _, _, _ := b.hangBarParts(b.painter(nil))
	return bar, true
}

// paintHangBar draws the bar (paintBrowse).
func (b *Browser) paintHangBar(p *painter) {
	if !b.hangBarShown() {
		return
	}
	bar, msg, wait, stop := b.hangBarParts(p)
	p.round(bar, 8, colToast)
	p.text(hangBarText(), msg.Min.X, p.baseline(msg.Min.Y, msg.H()), msg.W(), colToastText)
	lw, ls := hangBarLabels()
	for _, x := range []struct {
		r geom.Rect
		s string
	}{{wait, lw}, {stop, ls}} {
		base := p.baseline(x.r.Min.Y, x.r.H())
		p.text(x.s, x.r.Min.X+hbBtnPad, base, 0, colToastText)
		p.text(x.s, x.r.Min.X+hbBtnPad+0.4, base, 0, colToastText) // faux bold
	}
}

// hangBarMouse handles a click (a tap) on the bar (browseMouse).
func (b *Browser) hangBarMouse(e platform.MouseEvent) bool {
	if !b.hangBarShown() {
		return false
	}
	bar, _, wait, stop := b.hangBarParts(b.painter(nil))
	pt := b.devPt(e.X, e.Y)
	if !bar.Contains(pt) {
		return false
	}
	if e.Kind == platform.MouseUp && e.Button == platform.ButtonLeft {
		switch {
		case wait.Contains(pt):
			b.hangWait()
		case stop.Contains(pt):
			b.stopHung(b.cur()) // hang.go
			b.hangWait()        // gone until the page hangs again
		}
	}
	return true
}

// hangWait hides the bar of the current tab until its page responds.
func (b *Browser) hangWait() {
	b.ph.hangWait = b.cur()
	b.dirtyCh = true
	b.fxDirty()
}
