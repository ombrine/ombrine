package ui

import (
	"math"
	"time"

	"browser/platform"
)

// Ctrl+wheel (Cmd+wheel on macOS; trackpad pinch arrives as Ctrl+wheel)
// zooms the page, but as in browsers the page sees the wheel event first:
// canvas editors, maps and PDF viewers cancel it to zoom their own
// content. The browser zooms only when the page did not cancel it, or
// did not answer within wheelZoomTimeout (a busy or hung page must not
// make browser zoom unresponsive; the late answer is then ignored).

// wheelZoomTimeout bounds the wait for the page's verdict on a zoom
// wheel event.
var wheelZoomTimeout = 300 * time.Millisecond

// wheelZoomStep is the accumulated wheel delta (chrome px) per zoom step:
// one mouse wheel notch (48 px) is one step; trackpad pinch and
// high-resolution wheels, which send many small deltas, step every
// wheelZoomStep px instead of on every event.
const wheelZoomStep = 20.0

// handleWheel routes a window wheel event: to the page, or to browser
// zoom (after asking the page) when the zoom modifier is held.
func (b *Browser) handleWheel(e platform.WheelEvent) {
	if b.saveDialogWheel(e) { // downloads.go
		return
	}
	if b.assistWheel(e) { // assistant_panel.go
		return
	}
	if b.vtabsWheel(e) { // vtabs.go: scrolls the vertical tab list
		return
	}
	zoomMods := e.Mods.Ctrl() || accelMods(e.Mods)
	if !zoomMods && b.tabWheel(e) { // tabstrip.go: scrolls an overflowing tab strip
		return
	}
	if e.Y < b.ch {
		if zoomMods {
			b.wheelZoom(e) // over the chrome: no page to ask
		}
		return
	}
	t := b.cur()
	if t == nil {
		return
	}
	if t.print != nil {
		b.printWheel(t, e) // print.go
		return
	}
	e.X -= b.pageX() // vtabs.go
	e.Y -= b.ch
	if !zoomMods {
		t.page.SendInput(e)
		return
	}
	resolved := false
	var timer *time.Timer
	finish := func(canceled bool) { // UI goroutine
		if resolved {
			return
		}
		resolved = true
		if timer != nil {
			timer.Stop()
		}
		if canceled {
			b.zoomAcc = 0
			return
		}
		if b.cur() == t {
			b.wheelZoom(e)
		}
	}
	t.page.SendZoomWheel(e, func(canceled bool) { b.postUser(func() { finish(canceled) }) })
	timer = time.AfterFunc(wheelZoomTimeout, func() { b.postUser(func() { finish(false) }) })
}

// wheelZoom turns a zoom wheel event the page did not cancel into a
// browser zoom step once enough delta has accumulated in one direction.
func (b *Browser) wheelZoom(e platform.WheelEvent) {
	dy := e.DY / b.scale
	switch e.DeltaMode {
	case platform.DeltaLine:
		dy = e.DY * 40
	case platform.DeltaPage:
		dy = math.Copysign(wheelZoomStep, e.DY)
	}
	if dy == 0 || math.IsNaN(dy) || math.IsInf(dy, 0) {
		return
	}
	if (b.zoomAcc < 0) != (dy < 0) {
		b.zoomAcc = 0
	}
	b.zoomAcc += dy
	if math.Abs(b.zoomAcc) < wheelZoomStep {
		return
	}
	b.zoomAcc = 0
	if dy < 0 {
		b.zoom(1)
	} else {
		b.zoom(-1)
	}
}
