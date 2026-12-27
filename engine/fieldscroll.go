package engine

import (
	"math"

	"browser/dom"
)

// revealFieldCaret scrolls textarea n, the field being edited, so that
// its caret is visible: after typing, caret keys and while selecting with
// the mouse. Other fields do not scroll.
func (ds *docState) revealFieldCaret(n *dom.Node) {
	if n == nil || n != ds.in.editNode || !n.IsHTMLElement("textarea") || !ds.current() {
		return
	}
	g, ok := ds.fieldGeometry(n)
	if !ok {
		return
	}
	t := ds.layoutTree()
	if t == nil || !t.IsScrollContainer(n) {
		return
	}
	cr := ds.caretRect(n, g, ds.syncEdit(n), ds.in.caret)
	// the whole line, which may be higher than the caret
	top := cr.Min.Y - (g.lineH-(g.asc+g.desc))/2
	dx := revealDelta(cr.Min.X, cr.Min.X+1, g.content.Min.X, g.content.Max.X)
	dy := revealDelta(top, top+g.lineH, g.content.Min.Y, g.content.Max.Y)
	if dx == 0 && dy == 0 {
		return
	}
	x, y := t.ScrollPosition(n)
	ds.setElementScroll(n, x+dx, y+dy) // (clamped)
}

// revealDelta returns how far to scroll so that [a, b) lies in [lo, hi);
// its start wins if it does not fit. Differences below half a pixel are
// rounding.
func revealDelta(a, b, lo, hi float64) float64 {
	const eps = 0.5
	switch {
	case a < lo-eps:
		return a - lo
	case b > hi+eps:
		return math.Max(0, math.Min(b-hi, a-lo))
	}
	return 0
}
