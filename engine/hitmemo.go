package engine

import (
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
)

// One hit test per pointer move.
//
// A mouse move needs the element under the pointer (event target), the
// cursor and the link (status text), which used to be three hit tests of
// the layout tree, plus one more for frame routing. layout.HitInfo answers
// all of them at once, and the result is remembered for the next query at
// the same point while nothing it depends on has changed: the layout tree
// and its display list and scroll state (Tree.HitState), the DOM
// (Document.Version: event listeners that mutate the page or change :hover
// styles invalidate it), the viewport scroll offset and the frame (SMIL
// and CSS animations advance between frames).

type hitMemo struct {
	t      *layout.Tree
	st     [2]uint64
	ver    uint64
	frame  uint64
	x, y   float64 // document coordinates
	info   layout.HitInfo
	usable bool
}

// hitInfo returns the hit test results at viewport point (vx, vy).
func (ds *docState) hitInfo(t *layout.Tree, vx, vy float64) layout.HitInfo {
	x, y := vx+ds.scrollX, vy+ds.scrollY
	st, ok := t.HitState()
	m := &ds.in.hitMemo
	if ok && m.usable && m.t == t && m.st == st && m.ver == ds.doc.Version && m.frame == ds.p.frames && m.x == x && m.y == y {
		return m.info
	}
	info := t.HitInfo(x, y)
	// HitInfo may build the display list: take the state after it
	st, ok = t.HitState()
	*m = hitMemo{t: t, st: st, ver: ds.doc.Version, frame: ds.p.frames, x: x, y: y, info: info, usable: ok}
	return info
}

// hitNode is HitTest through hitInfo.
func (ds *docState) hitNode(t *layout.Tree, vx, vy float64) (*dom.Node, geom.Point) {
	h := ds.hitInfo(t, vx, vy)
	return h.Node, h.Local
}
