package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/layout/fc"
)

// Top layer (CSS Position 4 §3): the modal dialogs of the document
// (dom.Document.ModalDialogs, in top layer order) paint after everything
// else, each as its own stacking context above the root's content
// whatever the z-index of other boxes, its ::backdrop just below it.
//
// Only the paint order is handled here: the UA `dialog:modal` rule makes
// the dialog position: fixed, so it already is a stacking context laid
// out against the viewport. A top-layer box that is not a stacking
// context (author styles forcing position: static) paints in place. The
// ::backdrop is a viewport-sized stacking-context box painting its full
// decorations and effects (background, borders, shadows, opacity, filter,
// backdrop-filter, clip-path, mask); hit testing it gives the dialog, as
// in Chromium. Ancestor transforms still apply to the dialog
// (layout/TODO.md).

// topLayerBoxes returns the boxes of the rendered top-layer elements of
// t's document, in top layer order, and their set.
func (t *Tree) topLayerBoxes() ([]*Box, map[*Box]bool) {
	if t.doc == nil {
		return nil, nil
	}
	ms := t.doc.ModalDialogs()
	if len(ms) == 0 {
		return nil, nil
	}
	var out []*Box
	var set map[*Box]bool
	for _, m := range ms {
		b := t.boxOf[m]
		if b == nil || !b.sc || b.Parent == nil || b.pseudo != css.PseudoNone || set[b] {
			continue
		}
		if set == nil {
			set = map[*Box]bool{}
		}
		out = append(out, b)
		set[b] = true
	}
	return out, set
}

// paintTopLayer emits the top layer after the root stacking context:
// each element's ::backdrop, then the element as a stacking context.
func (db *dlBuilder) paintTopLayer(boxes []*Box) {
	for _, b := range boxes {
		if bd := db.t.backdropBox(b); bd != nil {
			eff := db.pushEffects(bd)
			db.emit(ditem{kind: dBox, box: bd, sp: bd.sp, clip: bd.clip, rect: borderRect(bd), hit: hittable(bd)})
			if hasOutline(bd) && visible(bd) {
				db.emit(ditem{kind: dOutline, box: bd, sp: bd.sp, clip: bd.clip, rect: borderRect(bd)})
			}
			if eff {
				db.emit(ditem{kind: dPop})
			}
		}
		db.paintSC(b)
	}
}

// backdropBox returns the ::backdrop box of top-layer box b: viewport
// sized, in viewport coordinates (the fixed spatial node), nil when the
// pseudo-element has no style or is display: none. The box is reused
// while its style and the viewport are unchanged (display list diffs
// compare boxes).
func (t *Tree) backdropBox(b *Box) *Box {
	if t.r == nil || b.Node == nil {
		return nil
	}
	cs := t.r.PseudoStyle(b.Node, css.PseudoBackdrop)
	if cs == nil || cs.Display.Outer == css.DisplayOuterNone {
		return nil
	}
	if t.backdrops == nil {
		t.backdrops = map[*dom.Node]*Box{}
	}
	bd := t.backdrops[b.Node]
	if bd != nil && bd.Style == cs && bd.W == t.vp.W && bd.H == t.vp.H && bd.sp == t.fixedSp {
		return bd
	}
	if len(t.backdrops) > 64 {
		clear(t.backdrops)
	}
	bd = &Box{
		Node:   b.Node,
		Style:  cs,
		kind:   kindBlock,
		pseudo: css.PseudoBackdrop,
		W:      t.vp.W,
		H:      t.vp.H,
		border: fc.Border(cs),
		padding: fc.Edges{
			Top:    math.Max(0, fc.LengthOr(cs.PaddingTop, t.vp.W, 0)),
			Right:  math.Max(0, fc.LengthOr(cs.PaddingRight, t.vp.W, 0)),
			Bottom: math.Max(0, fc.LengthOr(cs.PaddingBottom, t.vp.W, 0)),
			Left:   math.Max(0, fc.LengthOr(cs.PaddingLeft, t.vp.W, 0)),
		},
		sc: true,
	}
	bd.sp, bd.csp = t.fixedSp, t.fixedSp
	if cs.ClipPath.Kind != css.ShapeNone {
		if cn := clipPathNode(bd, nil, t.fixedSp); cn != nil {
			bd.clip = cn
			bd.cclip = cn
		}
	}
	t.backdrops[b.Node] = bd
	return bd
}
