package engine

import (
	"browser/dom"
)

// Pointer capture (Pointer Events §10). The only active pointer is the
// mouse (pointerId 1). setPointerCapture sets the pending capture target
// while a button is held; before each pointer event is fired the pending
// target is processed (lostpointercapture at the old target, or at the
// document if it was removed; gotpointercapture at the new one), and
// while a target holds the capture, pointer events and their
// compatibility mouse events (and the hover chain) are targeted at it.
// The capture is released implicitly after pointerup. Direct-manipulation
// pointers (pointerType "touch") are captured implicitly by their
// pointerdown target (touch.go).

const mousePointerID = 1

func (h *host) SetPointerCapture(el *dom.Node, id int) string {
	if res, _, ok := h.touchPointerCapture(el, id, 's'); ok { // touch.go
		return res
	}
	ds := h.editDoc(el)
	if id != mousePointerID || ds == nil || ds.unloaded {
		return "NotFoundError"
	}
	if !el.IsConnected() {
		return "InvalidStateError"
	}
	if ds.in.buttons == 0 {
		return "" // not in the active buttons state: no effect
	}
	ds.in.pendingCapture = el
	return ""
}

func (h *host) ReleasePointerCapture(el *dom.Node, id int) string {
	if res, _, ok := h.touchPointerCapture(el, id, 'r'); ok {
		return res
	}
	ds := h.editDoc(el)
	if id != mousePointerID || ds == nil || ds.unloaded {
		return "NotFoundError"
	}
	if ds.in.pendingCapture == el {
		ds.in.pendingCapture = nil
	}
	return ""
}

func (h *host) HasPointerCapture(el *dom.Node, id int) bool {
	if _, has, ok := h.touchPointerCapture(el, id, 'h'); ok {
		return has
	}
	ds := h.editDoc(el)
	return id == mousePointerID && ds != nil && ds.in.pendingCapture == el
}

// processPointerCapture applies a changed pending capture target.
func (ds *docState) processPointerCapture(d *MouseDetail) {
	in := &ds.in
	if pc := in.pendingCapture; pc != nil && (!pc.IsConnected() || pc.OwnerDocument != ds.doc) {
		in.pendingCapture = nil
	}
	for i := 0; i < 4 && in.pendingCapture != in.captureTarget; i++ {
		old := in.captureTarget
		in.captureTarget = in.pendingCapture
		if old != nil {
			t := old
			if !old.IsConnected() || old.OwnerDocument != ds.doc {
				t = &ds.doc.Node
			}
			ds.fireMouse(t, "lostpointercapture", true, false, d, nil)
			if !ds.current() {
				return
			}
		}
		if c := in.captureTarget; c != nil && c.IsConnected() {
			ds.fireMouse(c, "gotpointercapture", true, false, d, nil)
			if !ds.current() {
				return
			}
		}
	}
}

// captured returns the element holding the pointer capture (nil if none).
func (ds *docState) captured() *dom.Node {
	c := ds.in.captureTarget
	if c != nil && c.IsConnected() && c.OwnerDocument == ds.doc {
		return c
	}
	return nil
}
