package webapi

import "browser/dom"

// OffscreenLinkStatsForTest reports the buffers of a placeholder canvas'
// link (count, pixels), whether its page closed and its commit count.
func OffscreenLinkStatsForTest(w *Window, n *dom.Node) (nbuf int, px int64, dead bool, seq uint64) {
	s := w.surfaceOf(n, false)
	if s == nil || s.phLink == nil {
		return -1, -1, false, 0
	}
	l := s.phLink
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nbuf, l.px, l.dead, l.seq
}

// CanvasSharedPixelsForTest returns the pixels charged to the page canvas
// budget w belongs to.
func CanvasSharedPixelsForTest(w *Window) int64 {
	if w.cv == nil || w.cv.shared == nil {
		return -1
	}
	return w.cv.shared.px.Load()
}
