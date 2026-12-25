package pdfrender

import (
	"math"

	"browser/internal/geom"
	"browser/pdfread"
)

// Annotation appearances (PDF 32000-1 12.5.5): the normal appearance
// stream of each visible annotation is drawn as a form whose BBox
// (transformed by its Matrix) is mapped onto the annotation rectangle.

func (r *Renderer) drawAnnotations(in *interp, p *pdfread.Page, print bool, override func(pdfread.Ref) *pdfread.Stream) error {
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
		if override != nil && a.Subtype == "Widget" && a.Ref.Num != 0 {
			if s := override(a.Ref); s != nil {
				if err := in.drawAppearance(s, a.Rect, a.Flags); err != nil {
					return err
				}
				continue
			}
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
		if err := in.drawAppearance(s, a.Rect, a.Flags); err != nil {
			return err
		}
	}
	return nil
}

// drawAppearance maps the appearance form's transformed BBox onto rect.
// A NoRotate annotation stays upright on a rotated page (or view): it is
// turned back about the rectangle's top-left corner (12.5.3).
func (in *interp) drawAppearance(s *pdfread.Stream, rect pdfread.Rect, flags int) error {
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
	if !(tb.W() > 0) || !(tb.H() > 0) || math.IsInf(tb.W(), 0) || math.IsInf(tb.H(), 0) || math.IsInf(tb.Min.X, 0) || math.IsInf(tb.Min.Y, 0) {
		return nil
	}
	// A maps the transformed box onto the annotation rectangle
	a := geom.Translate(rect.X0, rect.Y0).Mul(geom.Scale(rect.W()/tb.W(), rect.H()/tb.H())).Mul(geom.Translate(-tb.Min.X, -tb.Min.Y))
	if flags&pdfread.AnnotNoRotate != 0 {
		if rot := deviceRotation(in.base); rot != 0 {
			x0, y1 := math.Min(rect.X0, rect.X1), math.Max(rect.Y0, rect.Y1)
			turn := geom.Translate(x0, y1).Mul(geom.Rotate(float64(rot) * math.Pi / 180)).Mul(geom.Translate(-x0, -y1))
			a = turn.Mul(a)
		}
	}
	in.save()
	in.gs.ctm = in.base.Mul(a)
	in.drawForm(s, nil)
	in.restore()
	if in.err != nil {
		return in.err
	}
	return nil
}

// deviceRotation returns the clockwise rotation (0, 90, 180, 270) with
// which m (user space, y up, to device space, y down) shows a page: the
// direction user space's up vector takes on the device.
func deviceRotation(m geom.Matrix) int {
	c, d := m.C, m.D // image of (0, 1)
	if math.Abs(c) > math.Abs(d) {
		if c > 0 {
			return 90
		}
		return 270
	}
	if d > 0 {
		return 180
	}
	return 0
}
