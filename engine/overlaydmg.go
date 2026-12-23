package engine

import (
	"image"
	"slices"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Engine overlays in damage-tracked direct frames (damage.go).
//
// The text field caret, selection, IME preedit and spelling markers, the
// contenteditable caret and the caret-browsing caret are painted over the
// content by paintEditing; the display item hashes do not describe them.
// While one is shown (a focused text field: every keystroke and caret
// blink), a direct frame used to be painted whole, which on a page with
// costly backgrounds made typing lag (a large radial gradient behind a
// sign-up field re-shaded per key). Instead, overlayBounds bounds where
// the overlays may paint: the old and new bounds are repainted from the
// content like any damaged item, and the overlays are painted again
// clipped to the repainted rectangles, which contain them; the result is
// the pixels of a whole paint. Overlays that are not cheaply bounded
// (select popups, spelling markers in editing hosts, a composition
// outside the focused text field) still repaint the whole frame.

// overlayInk is the margin (CSS px) added around overlay bounds: the
// field overlays clip to the content box grown by at most 3 px, carets
// are 1 device pixel wide at their caret rectangle's left edge.
const overlayInk = 4.0

// overlayBounds returns document rectangles containing everything
// paintEditing may paint in this state, whatever the caret blink phase;
// ok is false when the overlays cannot be bounded (paint whole frames).
func (ds *docState) overlayBounds(tree *layout.Tree) (rs []geom.Rect, ok bool) {
	in := &ds.in
	if in.popup != nil {
		return nil, false
	}
	if tree == nil {
		return nil, true
	}
	if im := &ds.p.plat.ime; im.active && (im.ds != ds || im.target == nil || im.target != in.editNode) {
		return nil, false
	}
	for n, f := range ds.spell.fields {
		if len(f.ranges) == 0 || !n.IsConnected() || n.OwnerDocument != ds.doc {
			continue
		}
		if f.ce {
			return nil, false
		}
		if g, ok := ds.fieldGeometry(n); ok {
			rs = append(rs, g.content.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
		}
	}
	if n := in.editNode; n != nil && n.IsConnected() && ds.doc.Focused() == n {
		if g, ok := ds.fieldGeometry(n); ok {
			rs = append(rs, g.content.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
		}
		return rs, true
	}
	if in.ceHost != nil || in.cb {
		if r := ds.doc.Selection().Range(); r != nil && r.Collapsed() {
			if cr := tree.CaretRect(r.StartContainer(), r.StartOffset()); cr.H() > 0 && finiteRectE(cr) {
				cr.Max.X = cr.Min.X + 1
				rs = append(rs, cr.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
			}
		}
	}
	return rs, true
}

// overlayState is what the overlays paint from, besides their bounds and
// the blink phase (a restyle or relayout of the field changes its
// display item or its bounds, which repaints its box; web font arrivals
// repaint whole frames).
type overlayState struct {
	focused, edit, ce *dom.Node
	cb, win           bool
	caret, anchor     int
	value             string
	ime               bool
	imeText           string
	imeCursor         int
	selNode           *dom.Node
	selOff            int
	spellN            int
	spellGen          uint64
}

func (ds *docState) overlayState() overlayState {
	in := &ds.in
	st := overlayState{focused: ds.doc.Focused(), edit: in.editNode, ce: in.ceHost, cb: in.cb, win: in.winFocused,
		caret: in.caret, anchor: in.anchor}
	if n := in.editNode; n != nil {
		st.value = n.Value()
	}
	if im := &ds.p.plat.ime; im.active && im.ds == ds {
		st.ime, st.imeText, st.imeCursor = true, im.text, im.cursor
	}
	if in.ceHost != nil || in.cb {
		if r := ds.doc.Selection().Range(); r != nil && r.Collapsed() {
			st.selNode, st.selOff = r.StartContainer(), r.StartOffset()
		}
	}
	for _, f := range ds.spell.fields {
		st.spellN += len(f.ranges)
		st.spellGen += f.gen
	}
	return st
}

// overlayDamage returns the overlay rectangles a damaged frame repaints:
// the old and new bounds when the overlays may have changed (their
// state, the blink phase or the bounds), else none
// (paintOverlaysIn repaints them over whatever else is repainted, from
// the same state). Pages that render frames for other reasons
// (animations elsewhere) then repaint nothing for the caret.
func (dc *directCache) overlayDamage(ds *docState, ovl []geom.Rect) []geom.Rect {
	st := ds.overlayState()
	same := ds.in.blinkPhase() == dc.ovlPh && slices.Equal(ovl, dc.ovl) && st == dc.ovlSt
	dc.ovlSt = st
	if same {
		return nil
	}
	return append(slices.Clip(dc.ovl), ovl...)
}

// paintOverlaysIn paints the overlays over p.frame clipped to the device
// rectangles devs (repainted from the content just before).
func (p *Page) paintOverlaysIn(ds *docState, devs []image.Rectangle) {
	if len(devs) == 0 {
		return
	}
	c := gfx.NewCanvas(p.frame)
	if len(devs) == 1 {
		d := devs[0]
		c.ClipRect(geom.Rect{Min: geom.Pt(float64(d.Min.X), float64(d.Min.Y)), Max: geom.Pt(float64(d.Max.X), float64(d.Max.Y))})
	} else {
		var clip gfx.Path
		for _, d := range devs {
			clip.Rect(float64(d.Min.X), float64(d.Min.Y), float64(d.Dx()), float64(d.Dy()))
		}
		c.ClipPath(&clip, gfx.NonZero)
	}
	c.SetTransform(geom.Scale(p.dpr, p.dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY)))
	ds.paintEditing(c)
}
