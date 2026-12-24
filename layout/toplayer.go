package layout

import (
	"browser/css"
	"browser/dom"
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
// ::backdrop is a viewport-sized box painting the pseudo-element's
// background (its borders, shadows and filters are not painted); hit
// testing it gives the dialog, as in Chromium. Ancestor transforms still
// apply to the dialog (layout/TODO.md).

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
			db.emit(ditem{kind: dBox, box: bd, sp: db.fixedSp, rect: borderRect(bd), hit: hittable(bd)})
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
	bd = &Box{Node: b.Node, Style: cs, kind: kindBlock, pseudo: css.PseudoBackdrop, W: t.vp.W, H: t.vp.H}
	bd.sp, bd.csp = t.fixedSp, t.fixedSp
	t.backdrops[b.Node] = bd
	return bd
}
