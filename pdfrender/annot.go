package pdfrender

import (
	"math"

	"browser/internal/geom"
	"browser/pdfread"
)

// Annotation appearances (PDF 32000-1 12.5.5): the normal appearance
// stream of each visible annotation is drawn as a form whose BBox
// (transformed by its Matrix) is mapped onto the annotation rectangle.

func (r *Renderer) drawAnnotations(in *interp, p *pdfread.Page, print bool) error {
	d := r.doc
	for _, a := range d.Annotations(p) {
		if a.Flags&pdfread.AnnotHidden != 0 {
			continue
		}
		if print && a.Flags&pdfread.AnnotPrint == 0 {
			continue
		}
		if !print && a.Flags&pdfread.AnnotNoView != 0 {
			continue
		}
		switch a.Subtype {
		case "Popup", "Link":
			continue
		}
		if oc, ok := a.Dict["OC"]; ok && !r.ocVisible(oc) {
			continue
		}
		ap := d.Dict(a.Dict["AP"])
		if ap == nil {
			continue
		}
		n := d.Resolve(ap["N"])
		var s *pdfread.Stream
		switch v := n.(type) {
		case *pdfread.Stream:
			s = v
		case pdfread.Dict:
			state := d.Name(a.Dict["AS"])
			if state == "" {
				// widgets: pick the "on" state matching the field value
				state = d.Name(a.Dict["V"])
			}
			s = d.Stream(v[state])
			if s == nil && state == "" && len(v) == 1 {
				for _, st := range v {
					s = d.Stream(st)
				}
			}
		}
		if s == nil {
			continue
		}
		if err := in.drawAppearance(s, a.Rect); err != nil {
			return err
		}
	}
	return nil
}

// drawAppearance maps the appearance form's transformed BBox onto rect.
func (in *interp) drawAppearance(s *pdfread.Stream, rect pdfread.Rect) error {
	d := in.r.doc
	bbox, ok := d.Rect(s.Dict["BBox"])
	if !ok {
		return nil
	}
	m := geom.Identity
	if mm, ok := matrixFromObj(d, s.Dict["Matrix"]); ok {
		m = mm
	}
	tb := m.TransformRect(geom.Rect{Min: geom.Pt(bbox.X0, bbox.Y0), Max: geom.Pt(bbox.X1, bbox.Y1)})
	if tb.W() <= 0 || tb.H() <= 0 || math.IsNaN(tb.W()) {
		return nil
	}
	// A maps the transformed box onto the annotation rectangle
	a := geom.Translate(rect.X0, rect.Y0).Mul(geom.Scale(rect.W()/tb.W(), rect.H()/tb.H())).Mul(geom.Translate(-tb.Min.X, -tb.Min.Y))
	in.save()
	in.gs.ctm = in.base.Mul(a)
	in.drawForm(s, nil)
	in.restore()
	if in.err != nil {
		return in.err
	}
	return nil
}
