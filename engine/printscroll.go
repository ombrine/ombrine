package engine

import (
	"math"

	"browser/dom"
	"browser/layout"
)

// Element scroll offsets in print layout.
//
// Chromium prints scroll containers at their current scroll offsets, and a
// scroll-snapped container (a carousel showing one slide) snaps again to
// the same slide when print layout resizes it. A fresh print layout would
// start every scroller at 0: carousels whose first child is an empty or
// cloned slide print blank. For each element scrolled on screen we look
// for a child starting at the scroll position on each axis (its anchor:
// scroll-snap-type is not kept in computed styles, so an offset at a
// child's start stands for a snapped one) and scroll the print tree so
// that the anchor starts the scrollport again; other offsets are kept.

// printScrollAnchor is the scroll state of one scrolled element.
type printScrollAnchor struct {
	n      *dom.Node
	x, y   float64   // screen scroll offsets
	ax, ay *dom.Node // anchor children (nil: keep the raw offset)
	rx, ry float64   // offset past the anchor's start
}

// maxPrintScrollKids bounds the children examined over all scrollers.
const maxPrintScrollKids = 20000

// childPos returns the position of element child c's border box in the
// coordinates of scroller n's scrollable content (its padding box at
// scroll offset 0).
func childPos(t *layout.Tree, n, c *dom.Node) (x, y float64, ok bool) {
	clip, ok := t.OwnClip(n)
	if !ok {
		return 0, 0, false
	}
	bb, ok := t.BorderBox(c)
	if !ok {
		return 0, 0, false
	}
	sx, sy := t.ScrollPosition(n)
	return bb.Min.X - clip.Rect.Min.X + sx, bb.Min.Y - clip.Rect.Min.Y + sy, true
}

// printScrollAnchors records the anchors of the elements scrolled in the
// screen tree t.
func (ds *docState) printScrollAnchors(t *layout.Tree) []printScrollAnchor {
	if t == nil {
		return nil
	}
	var out []printScrollAnchor
	budget := maxPrintScrollKids
	for n, s := range ds.elemScroll {
		if !n.IsConnected() || (s[0] == 0 && s[1] == 0) {
			continue
		}
		a := printScrollAnchor{n: n, x: s[0], y: s[1]}
		bestX, bestY := math.Inf(1), math.Inf(1)
		for c := n.FirstChild; c != nil && budget > 0; c = c.NextSibling {
			if c.Type != dom.ElementNode {
				continue
			}
			budget--
			cx, cy, ok := childPos(t, n, c)
			if !ok {
				continue
			}
			if d := math.Abs(cx - s[0]); s[0] != 0 && d < bestX {
				bestX, a.ax, a.rx = d, c, s[0]-cx
			}
			if d := math.Abs(cy - s[1]); s[1] != 0 && d < bestY {
				bestY, a.ay, a.ry = d, c, s[1]-cy
			}
		}
		// only an offset at a child's start is kept relative to it (a
		// snapped carousel); any other is kept as is, as Chromium does
		if math.Abs(a.rx) > 1 {
			a.ax = nil
		}
		if math.Abs(a.ry) > 1 {
			a.ay = nil
		}
		out = append(out, a)
	}
	return out
}

// applyPrintScroll scrolls the print tree t by the anchors (SetScroll
// clamps to the print layout's scroll range).
func applyPrintScroll(t *layout.Tree, anchors []printScrollAnchor) {
	for _, a := range anchors {
		x, y := a.x, a.y
		if a.ax != nil {
			if cx, _, ok := childPos(t, a.n, a.ax); ok {
				x = cx + a.rx
			}
		}
		if a.ay != nil {
			if _, cy, ok := childPos(t, a.n, a.ay); ok {
				y = cy + a.ry
			}
		}
		t.SetScroll(a.n, x, y)
	}
}
