package engine

import (
	"math"

	"browser/platform"
)

// Ctrl+wheel (and trackpad pinch, which platforms deliver as Ctrl+wheel)
// goes to the page first, as in browsers: canvas editors, maps and PDF
// viewers zoom their own content and call preventDefault; the browser
// zooms the page only if the event was not canceled. Such a wheel event
// never scrolls.

// SendZoomWheel dispatches e as a cancelable wheel event at the element
// (in the innermost frame) under the pointer, without the scroll default
// action, and calls done once with whether the page canceled it: on the
// event loop goroutine after dispatch, or right away with false if the
// page is closed. The event is not coalesced with other wheel events.
// done may never be called if the page closes while the event is queued,
// and is called late when the page is busy: the caller should not wait
// for it indefinitely.
func (p *Page) SendZoomWheel(e platform.WheelEvent, done func(canceled bool)) {
	p.inputMu.Lock()
	// keep the order: a later move or wheel event must not be merged into
	// one queued before this event
	p.pendingMove = nil
	p.pendingWheel = nil
	posted := p.post("user-interaction", func() { done(p.handleZoomWheel(e)) })
	p.inputMu.Unlock()
	if !posted {
		done(false)
	}
}

// handleZoomWheel runs a SendZoomWheel event (loop goroutine) and
// reports whether the page canceled it.
func (p *Page) handleZoomWheel(e platform.WheelEvent) bool {
	if p.platInputPre(e) {
		return false
	}
	defer p.platInputPost(e)
	ds := p.cur
	if ds == nil || ds.unloaded {
		return false
	}
	ds.in.mods = e.Mods
	return ds.zoomWheel(e)
}

// zoomWheel dispatches a zoom wheel event (see SendZoomWheel) and
// reports whether it was canceled. It scrolls nothing and does not chain
// to the embedding document.
func (ds *docState) zoomWheel(e platform.WheelEvent) bool {
	in := &ds.in
	dpr := ds.p.dpr
	in.mx, in.my = float64(e.X)/dpr, float64(e.Y)/dpr
	if in.popup != nil {
		in.popup = nil
		ds.p.dirty = true
	}
	if child, r := ds.frameAt(in.mx, in.my); child != nil {
		ce := e
		ce.X = e.X - int(math.Round(r.Min.X*dpr))
		ce.Y = e.Y - int(math.Round(r.Min.Y*dpr))
		child.in.mods = e.Mods
		return child.zoomWheel(ce)
	}
	if ds.parent == nil && ds.pdf != nil && !ds.pdf.closed.Load() {
		ds.pdf.zoomWheel(e, in.mx, in.my)
		return true
	}
	target, local := ds.hit(in.mx, in.my)
	d := ds.mouseDetail(0, local)
	d.DeltaX, d.DeltaY, d.DeltaMode = e.DX, e.DY, e.DeltaMode
	return !ds.dispatch(target, mouseEvent("wheel", true, true, d, "WheelEvent"))
}
