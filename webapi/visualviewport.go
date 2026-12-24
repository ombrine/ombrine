package webapi

import "math"

// window.visualViewport on a mobile viewport (engine/viewport.go): a host
// implementing VisualViewportHost reports the pinch-zoomed visual
// viewport; without one (desktop) the visual viewport is the layout
// viewport at scale 1.

// VisualViewportHost is optionally implemented by a Host whose top-level
// document has a visual viewport distinct from its layout viewport: the
// offset in the layout viewport, the size (CSS px) and the page scale.
// ok false: the layout viewport is the visual viewport.
type VisualViewportHost interface {
	VisualViewportMetrics() (offsetLeft, offsetTop, width, height, scale float64, ok bool)
}

// visualViewportInfo is the visual viewport as visualViewport reports it.
type visualViewportInfo struct {
	offsetLeft, offsetTop, pageLeft, pageTop, width, height, scale float64
	pinch                                                          bool // the host reported a visual viewport
}

func (w *Window) visualViewportInfo() visualViewportInfo {
	sx, sy := w.host.Scroll()
	if vh, ok := w.host.(VisualViewportHost); ok {
		if ol, ot, vw, vhgt, sc, ok := vh.VisualViewportMetrics(); ok && finite(ol, ot, vw, vhgt, sc) && vw > 0 && vhgt > 0 && sc > 0 {
			return visualViewportInfo{ol, ot, sx + ol, sy + ot, vw, vhgt, sc, true}
		}
	}
	vw, vhgt := w.host.Viewport()
	return visualViewportInfo{pageLeft: sx, pageTop: sy, width: vw, height: vhgt, scale: 1}
}

func finite(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// VisualViewportChanged fires visualViewport's resize (the scale or size
// changed) and scroll (the offset changed) events. The host calls it on
// the window's goroutine.
func (w *Window) VisualViewportChanged(resized, scrolled bool) {
	if w.closed || w.visualViewport == nil {
		return
	}
	t, ok := w.visualViewport.Host().(*Target)
	if !ok {
		return
	}
	if resized {
		w.FireEvent(t, "resize", false, false)
	}
	if scrolled {
		w.FireEvent(t, "scroll", false, false)
	}
	w.PerformMicrotaskCheckpoint()
}
