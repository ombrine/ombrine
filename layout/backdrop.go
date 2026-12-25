package layout

import (
	"image"
	"image/color"
	"math"
	"weak"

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
		radii: borderRadii(b.Style, it.rect.W(), it.rect.H()), cache: weak.Make(paintCacheOf(p.t.doc))})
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

type filterStageKind uint8

const (
	stageColorMatrix filterStageKind = iota
	stageBlur
	stageDropShadow
)

type filterStage struct {
	kind   filterStageKind
	mat    [20]float64
	sigma  float64
	dx, dy float64
	col    color.NRGBA
}

// buildFilterStages converts CSS filter functions into normalized stages,
// skipping identity / no-op filters and fusing consecutive color matrices
// whenever the earlier matrix cannot clamp out of [0,1]^4.
func buildFilterStages(fs []css.FilterFunc, m geom.Matrix) []filterStage {
	if len(fs) == 0 {
		return nil
	}
	scale := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	if !(scale > 0) {
		scale = 1
	}
	var out []filterStage
	matrixFinite := func(mat [20]float64) bool {
		for _, v := range mat {
			if v != v || math.IsInf(v, 0) {
				return false
			}
		}
		return true
	}
	pushMat := func(mat [20]float64) {
		if filter.IsIdentityMatrix(mat) {
			return
		}
		if n := len(out); n > 0 && out[n-1].kind == stageColorMatrix && filter.MatrixInUnitCube(out[n-1].mat) && matrixFinite(mat) {
			comb := filter.MulColorMatrix(mat, out[n-1].mat)
			if filter.IsIdentityMatrix(comb) {
				out = out[:n-1]
			} else {
				out[n-1].mat = comb
			}
			return
		}
		out = append(out, filterStage{kind: stageColorMatrix, mat: mat})
	}
	for _, f := range fs {
		switch f.Kind {
		case css.FilterBlur:
			if f.Amount > 0 {
				sd := f.Amount * scale
				if sd > 0 {
					out = append(out, filterStage{kind: stageBlur, sigma: sd})
				}
			}
		case css.FilterBrightness:
			if math.Abs(f.Amount-1) > 1e-9 || f.Amount != f.Amount {
				pushMat(filter.Brightness(f.Amount))
			}
		case css.FilterContrast:
			if math.Abs(f.Amount-1) > 1e-9 || f.Amount != f.Amount {
				pushMat(filter.Contrast(f.Amount))
			}
		case css.FilterGrayscale:
			if f.Amount > 1e-9 {
				pushMat(filter.Grayscale(math.Min(1, f.Amount)))
			}
		case css.FilterSepia:
			if f.Amount > 1e-9 {
				pushMat(filter.Sepia(math.Min(1, f.Amount)))
			}
		case css.FilterSaturate:
			if math.Abs(f.Amount-1) > 1e-9 || f.Amount != f.Amount {
				pushMat(filter.Saturate(f.Amount))
			}
		case css.FilterHueRotate:
			rem := math.Mod(f.Amount, 360)
			if f.Amount != f.Amount || rem != rem || (math.Abs(rem) > 1e-9 && math.Abs(math.Abs(rem)-360) > 1e-9) {
				pushMat(filter.HueRotate(f.Amount))
			}
		case css.FilterInvert:
			if f.Amount > 1e-9 {
				pushMat(filter.Invert(math.Min(1, f.Amount)))
			}
		case css.FilterOpacity:
			if !(f.Amount >= 1-1e-9) {
				pushMat(filter.Opacity(math.Min(1, f.Amount)))
			}
		case css.FilterDropShadow:
			s := f.Shadow
			if s.Color.A == 0 {
				continue
			}
			col := nrgba(s.Color)
			dx, dy := m.A*s.OffsetX+m.C*s.OffsetY, m.B*s.OffsetX+m.D*s.OffsetY
			out = append(out, filterStage{kind: stageDropShadow, dx: dx, dy: dy, sigma: s.Blur / 2 * scale, col: col})
		}
	}
	return out
}

// stageInputRect returns the rectangle of input pixels that stage st reads to
// produce output rectangle outR, clamped to bound when clamp is true.
func stageInputRect(st filterStage, outR, bound image.Rectangle, clamp bool) image.Rectangle {
	var in image.Rectangle
	switch st.kind {
	case stageColorMatrix:
		in = outR
	case stageBlur:
		m := filter.BlurMargin(st.sigma)
		in = outR.Inset(-m)
	case stageDropShadow:
		m := filter.BlurMargin(st.sigma)
		var ox, oy int
		if !math.IsNaN(st.dx) && !math.IsInf(st.dx, 0) && math.Abs(st.dx) <= 1<<28 {
			ox = int(math.Round(st.dx))
		}
		if !math.IsNaN(st.dy) && !math.IsInf(st.dy, 0) && math.Abs(st.dy) <= 1<<28 {
			oy = int(math.Round(st.dy))
		}
		sh := outR.Sub(image.Pt(ox, oy)).Inset(-m)
		in = outR.Union(sh)
	}
	if clamp {
		in = in.Intersect(bound)
	}
	return in
}

// stageRects computes the output rectangle required of each stage in stages
// so the final stage produces outR identically to filtering all of bound.
func stageRects(stages []filterStage, outR, bound image.Rectangle, edge filter.EdgeMode) []image.Rectangle {
	n := len(stages)
	need := make([]image.Rectangle, n)
	need[n-1] = outR
	clamp := edge == filter.EdgeDuplicate
	for i := n - 1; i > 0; i-- {
		need[i-1] = stageInputRect(stages[i], need[i], bound, clamp)
		if !clamp {
			// EdgeNone: pixels outside bound are transparent, but intermediate
			// stages only need pixels inside bound when computing stage i-1 if
			// stage i-1 is ColorMatrix without alpha offset; bound conservatively
			// by keeping need[i-1] within bound for single-layer filters.
			need[i-1] = need[i-1].Intersect(bound)
		}
	}
	return need
}

// runFilterStages executes stages on img, producing output rectangle outR.
// When inPlace is true, img may be modified in place if no allocating stage
// runs first.
func runFilterStages(img *image.RGBA, outR image.Rectangle, stages []filterStage, edge filter.EdgeMode, inPlace bool) *image.RGBA {
	if len(stages) == 0 {
		return img
	}
	need := stageRects(stages, outR, img.Rect, edge)
	cur := img
	for i, st := range stages {
		r := need[i]
		if r.Empty() {
			return nil
		}
		switch st.kind {
		case stageColorMatrix:
			if (inPlace || cur != img) && cur.Rect == r {
				filter.ColorMatrixInPlace(cur, st.mat)
			} else {
				cur = filter.ColorMatrix(cur, r, st.mat)
			}
		case stageBlur:
			cur = filter.GaussianBlur(cur, r, st.sigma, st.sigma, edge)
		case stageDropShadow:
			cur = filter.DropShadow(cur, r, st.dx, st.dy, st.sigma, st.col)
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}

// runFilters applies CSS filter functions to region r of img (world
// matrix m scales lengths), returning the result (img itself when no
// filter changed anything, nil on failure). edge is how blurs sample
// outside img.
func runFilters(img *image.RGBA, r image.Rectangle, fs []css.FilterFunc, m geom.Matrix, edge filter.EdgeMode) *image.RGBA {
	return runFiltersOpt(img, r, fs, m, edge, false)
}

func runFiltersOpt(img *image.RGBA, r image.Rectangle, fs []css.FilterFunc, m geom.Matrix, edge filter.EdgeMode, inPlace bool) *image.RGBA {
	stages := buildFilterStages(fs, m)
	if len(stages) == 0 {
		return img
	}
	return runFilterStages(img, r, stages, edge, inPlace)
}
