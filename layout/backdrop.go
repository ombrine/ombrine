package layout

import (
	"image"
	"math"

	"browser/css"
	"browser/gfx/filter"
	"browser/internal/geom"
)

// backdrop-filter (Filter Effects 2 §3): the filters apply to what is
// painted below the element up to its backdrop root, the nearest
// ancestor effect group (its layer is the canvas target at the push),
// and the result replaces that backdrop inside the element's border box
// (rounded by border-radius) before the element itself paints. As in
// Blink, the backdrop is read from the border box only, its edge pixels
// extended (no content from outside the box bleeds into a blur).
//
// The result depends on pixels painted before the element: the display
// list then cannot be split into cached scrolling bands plus a viewport
// layer (computeSplit), and a damaged region touching the element
// repaints the whole element (viewItems).

// maxBackdropPixels bounds the pixels filtered per backdrop.
const maxBackdropPixels = 1 << 24

// hasBackdrop reports a box painting a backdrop-filter.
func hasBackdrop(b *Box) bool {
	return b != nil && b.Style != nil && len(b.Style.BackdropFilter) > 0 && b.kind != kindInline && b.kind != kindText
}

// itemBackdrop reports a dPush item whose box paints a backdrop-filter.
func itemBackdrop(it *ditem) bool {
	return it.kind == dPush && hasBackdrop(it.box)
}

// applyBackdrop filters the canvas target under item it's border box
// (the current clip applied) with its box's backdrop-filter
// (vpbackdrop.go applyBackdrop).
func (p *painter) applyBackdrop(it *ditem) {
	if p.c.VectorSink() != nil || it.opacity <= 0 || p.t.split.noBackdrop {
		return
	}
	b := it.box
	applyBackdrop(p.c, &Backdrop{box: it.rect, m: p.world(it.sp), opacity: it.opacity, filters: b.Style.BackdropFilter,
		radii: borderRadii(b.Style, it.rect.W(), it.rect.H())})
}

// backdropDevRect returns the device rect a dPush item with a backdrop
// paints into (its border box).
func (p *painter) backdropDevRect(it *ditem) (geom.Rect, bool) {
	d := p.world(it.sp).TransformRect(it.rect)
	if !finiteRect(d) || !(d.W() < 1e7) || !(d.H() < 1e7) {
		return geom.Rect{}, false
	}
	return d, true
}

// runFilters applies CSS filter functions to region r of img (world
// matrix m scales lengths), returning the result (img itself when no
// filter changed anything, nil on failure). edge is how blurs sample
// outside img.
func runFilters(img *image.RGBA, r image.Rectangle, fs []css.FilterFunc, m geom.Matrix, edge filter.EdgeMode) *image.RGBA {
	scale := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	if !(scale > 0) {
		scale = 1
	}
	cur := img
	for _, f := range fs {
		switch f.Kind {
		case css.FilterBlur:
			if f.Amount > 0 {
				cur = filter.GaussianBlur(cur, r, f.Amount*scale, f.Amount*scale, edge)
			}
		case css.FilterBrightness:
			cur = filter.ColorMatrix(cur, r, filter.Brightness(f.Amount))
		case css.FilterContrast:
			cur = filter.ColorMatrix(cur, r, filter.Contrast(f.Amount))
		case css.FilterGrayscale:
			cur = filter.ColorMatrix(cur, r, filter.Grayscale(math.Min(1, f.Amount)))
		case css.FilterSepia:
			cur = filter.ColorMatrix(cur, r, filter.Sepia(math.Min(1, f.Amount)))
		case css.FilterSaturate:
			cur = filter.ColorMatrix(cur, r, filter.Saturate(f.Amount))
		case css.FilterHueRotate:
			cur = filter.ColorMatrix(cur, r, filter.HueRotate(f.Amount))
		case css.FilterInvert:
			cur = filter.ColorMatrix(cur, r, filter.Invert(math.Min(1, f.Amount)))
		case css.FilterOpacity:
			cur = filter.ColorMatrix(cur, r, filter.Opacity(math.Min(1, f.Amount)))
		case css.FilterDropShadow:
			s := f.Shadow
			col := nrgba(s.Color)
			dx, dy := m.A*s.OffsetX+m.C*s.OffsetY, m.B*s.OffsetX+m.D*s.OffsetY
			cur = filter.DropShadow(cur, r, dx, dy, s.Blur/2*scale, col)
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}
