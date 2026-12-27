package engine

import (
	"hash/fnv"
	"image"
	"math"
	"slices"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Engine overlays in damage-tracked direct and stationary tiled frames
// (damage.go, vpcache.go).
//
// The text field caret, selection, IME preedit and spelling markers, the
// contenteditable caret and spelling markers, the caret-browsing caret,
// and open select/autofill popups are painted over the content by
// paintEditing and paintPopup; the display item hashes do not describe
// them. While one is shown (a focused text field: every keystroke and
// caret blink), a direct frame used to be painted whole, which on a page
// with costly backgrounds made typing lag (a large radial gradient behind
// a sign-up field re-shaded per key). Instead, overlayBounds bounds where
// the overlays may paint: the old and new bounds are repainted from the
// content like any damaged item, and the overlays are painted again
// clipped to the repainted rectangles, which contain them; the result is
// the pixels of a whole paint. Overlays that are not cheaply bounded (a
// composition outside the focused text field) still repaint the whole
// frame.

// overlayInk is the margin (CSS px) added around overlay bounds: the
// field overlays clip to the content box grown by at most 3 px, carets
// are 1 device pixel wide at their caret rectangle's left edge, and
// spelling squiggles extend ~2 px around their baseline.
const overlayInk = 4.0

// popupBounds returns the document-coordinate bounding rectangle of the
// open select or autofill popup, including its border and drop shadow.
func (ds *docState) popupBounds() (geom.Rect, bool) {
	pp := ds.in.popup
	if pp == nil {
		return geom.Rect{}, false
	}
	// Select popup uses Shadow{OffsetY:2, Blur:6} (sigma 3 -> pad 10 dev px);
	// autofill popup uses Shadow{OffsetY:2, Blur:8} (sigma 4 -> pad 13 dev px).
	dpr := max(ds.p.dpr, 0.25)
	pad := 16.0/dpr + 1.0
	r := geom.Rect{
		Min: geom.Pt(pp.rect.Min.X+ds.scrollX-pad, pp.rect.Min.Y+ds.scrollY-pad),
		Max: geom.Pt(pp.rect.Max.X+ds.scrollX+pad, pp.rect.Max.Y+ds.scrollY+pad),
	}
	if !finiteRectE(r) {
		return geom.Rect{}, false
	}
	return r, true
}

// spellCEBounds returns document-coordinate rectangles covering all
// spelling squiggles of contenteditable field f (matching paintSpellingCE).
func spellCEBounds(tree *layout.Tree, f *spellField) ([]geom.Rect, bool) {
	for _, s := range f.segs {
		if !s.node.IsConnected() || s.node.Data != s.data {
			return nil, true // stale: paintSpellingCE paints nothing
		}
	}
	var rs []geom.Rect
	for _, rg := range f.ranges {
		for _, s := range f.segs {
			end := s.start + len(s.data)
			if end <= rg[0] || s.start >= rg[1] {
				continue
			}
			a := max(rg[0], s.start) - s.start
			b := min(rg[1], end) - s.start
			ra := tree.CaretRect(s.node, byteToUTF16(s.data, a))
			rb := tree.CaretRect(s.node, byteToUTF16(s.data, b))
			if ra.H() <= 0 || rb.H() <= 0 || math.Abs(ra.Min.Y-rb.Min.Y) > 0.5 {
				continue
			}
			r := geom.Rect{
				Min: geom.Pt(math.Min(ra.Min.X, rb.Min.X)-overlayInk, ra.Max.Y-overlayInk),
				Max: geom.Pt(math.Max(ra.Min.X, rb.Min.X)+overlayInk, ra.Max.Y+overlayInk),
			}
			if !finiteRectE(r) {
				return nil, false
			}
			rs = append(rs, r)
		}
	}
	if len(rs) > 16 {
		u := rs[0]
		for _, r := range rs[1:] {
			u.Min.X = math.Min(u.Min.X, r.Min.X)
			u.Min.Y = math.Min(u.Min.Y, r.Min.Y)
			u.Max.X = math.Max(u.Max.X, r.Max.X)
			u.Max.Y = math.Max(u.Max.Y, r.Max.Y)
		}
		rs = []geom.Rect{u}
	}
	return rs, true
}

// overlayBounds returns document rectangles containing everything
// paintEditing and paintPopup may paint in this state, whatever the caret
// blink phase; ok is false when the overlays cannot be bounded (paint
// whole frames).
func (ds *docState) overlayBounds(tree *layout.Tree) (rs []geom.Rect, ok bool) {
	in := &ds.in
	if tree == nil {
		return nil, true
	}
	if im := &ds.p.plat.ime; im.active && (im.ds != ds || im.target == nil || im.target != in.editNode) {
		return nil, false
	}
	if r := ds.inspectMarkRect(); !r.Empty() {
		rs = append(rs, r.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
	}
	for n, f := range ds.spell.fields {
		if len(f.ranges) == 0 || !n.IsConnected() || n.OwnerDocument != ds.doc {
			continue
		}
		if f.ce {
			cr, ok := spellCEBounds(tree, f)
			if !ok {
				return nil, false
			}
			rs = append(rs, cr...)
			continue
		}
		if g, ok := ds.fieldGeometry(n); ok {
			if box := ds.validationRect(n, g.content); !box.Empty() {
				rs = append(rs, box)
			}
			rs = append(rs, g.content.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
		}
	}
	if n := in.editNode; n != nil && n.IsConnected() && ds.doc.Focused() == n {
		if g, ok := ds.fieldGeometry(n); ok {
			if box := ds.validationRect(n, g.content); !box.Empty() {
				rs = append(rs, box)
			}
			rs = append(rs, g.content.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
		}
	} else if in.ceHost != nil || in.cb {
		if r := ds.doc.Selection().Range(); r != nil && r.Collapsed() {
			if cr := tree.CaretRect(r.StartContainer(), r.StartOffset()); cr.H() > 0 && finiteRectE(cr) {
				cr.Max.X = cr.Min.X + 1
				rs = append(rs, cr.Inset(-overlayInk, -overlayInk, -overlayInk, -overlayInk))
			}
		}
	}
	if in.popup != nil {
		pr, ok := ds.popupBounds()
		if !ok {
			return nil, false
		}
		rs = append(rs, pr)
	}
	if len(rs) > 1 {
		slices.SortFunc(rs, func(a, b geom.Rect) int {
			for _, d := range [4]float64{a.Min.Y - b.Min.Y, a.Min.X - b.Min.X, a.Max.Y - b.Max.Y, a.Max.X - b.Max.X} {
				if d < 0 {
					return -1
				}
				if d > 0 {
					return 1
				}
			}
			return 0
		})
	}
	return rs, true
}

// overlayState is what the overlays paint from, besides their bounds and
// the blink phase (a restyle or relayout of the field changes its
// display item or its bounds, which repaints its box; web font arrivals
// repaint whole frames).
type overlayState struct {
	inspectMark       *inspectMark
	inspectItems      uint64
	focused, edit, ce *dom.Node
	cb, win           bool
	caret, anchor     int
	value, validation string
	scroll            [2]float64 // of the edited field
	ime               bool
	imeText           string
	imeCursor         int
	selNode           *dom.Node
	selOff            int
	spellN            int
	spellGen          uint64
	popup             bool
	popupHi           int
	popupFirst        int
	popupRows         int
	popupHash         uint64
}

func (ds *docState) overlayState() overlayState {
	in := &ds.in
	st := overlayState{focused: ds.doc.Focused(), edit: in.editNode, ce: in.ceHost, cb: in.cb, win: in.winFocused,
		caret: in.caret, anchor: in.anchor, inspectMark: ds.inspectMark, inspectItems: ds.inspectItemSignature()}
	if n := in.editNode; n != nil {
		st.value = n.EditText()
		st.validation = in.validation
		st.scroll = ds.elemScroll[n]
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
	if pp := in.popup; pp != nil {
		st.popup = true
		st.popupHi, st.popupFirst, st.popupRows = pp.hi, pp.first, pp.rows
		h := fnv.New64a()
		if pp.af != nil {
			h.Write([]byte{1})
			if ds.p.prefersDarkScheme() {
				h.Write([]byte{2})
			}
			for _, row := range pp.af.rows {
				h.Write([]byte{byte(row.kind)})
				if row.psl {
					h.Write([]byte{1})
				}
				h.Write([]byte(row.label))
				h.Write([]byte{0})
				h.Write([]byte(row.sub))
				h.Write([]byte{0})
			}
		} else {
			h.Write([]byte{3})
			for row := 0; row < pp.rows; row++ {
				i := pp.first + row
				if i >= len(pp.opts) {
					break
				}
				o := pp.opts[i]
				if o.IsDisabled() {
					h.Write([]byte{1})
				}
				h.Write([]byte(o.OptionText()))
				h.Write([]byte{0})
			}
		}
		st.popupHash = h.Sum64()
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
	if pr, ok := ds.popupBounds(); ok {
		dpr := p.dpr
		pd := image.Rect(
			int(math.Floor((pr.Min.X-ds.scrollX)*dpr))-1,
			int(math.Floor((pr.Min.Y-ds.scrollY)*dpr))-1,
			int(math.Ceil((pr.Max.X-ds.scrollX)*dpr))+1,
			int(math.Ceil((pr.Max.Y-ds.scrollY)*dpr))+1,
		)
		for _, d := range devs {
			if d.Overlaps(pd) {
				c.SetTransform(geom.Scale(dpr, dpr))
				ds.paintPopup(c)
				break
			}
		}
	}
}
