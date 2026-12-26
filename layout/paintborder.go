package layout

import (
	"image"
	"math"

	"browser/css"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
)

type side struct {
	w     float64
	style css.BorderStyle
	color css.Color
}

func borderSides(cs *css.ComputedStyle, bw fc.Edges) [4]side {
	return [4]side{
		{bw.Top, cs.BorderTopStyle, cs.BorderTopColor},
		{bw.Right, cs.BorderRightStyle, cs.BorderRightColor},
		{bw.Bottom, cs.BorderBottomStyle, cs.BorderBottomColor},
		{bw.Left, cs.BorderLeftStyle, cs.BorderLeftColor},
	}
}

func (s side) visible() bool {
	return s.w > 0 && s.style != css.BorderStyleNone && s.style != css.BorderStyleHidden && !s.color.IsTransparent()
}

// paintBorder paints the border of a box with geometry g.
func (p *painter) paintBorder(cs *css.ComputedStyle, g boxGeom) {
	sides := borderSides(cs, g.bw)
	any := false
	uniform := true
	for i, s := range sides {
		if s.visible() {
			any = true
		}
		if i > 0 && (s.w != sides[0].w || s.style != sides[0].style || s.color != sides[0].color) {
			uniform = false
		}
	}
	if !any {
		return
	}
	if uniform && (sides[0].style == css.BorderStyleSolid) {
		p.ring(g.border, g.rBorder, g.padding, g.rPadding, solid(sides[0].color))
		return
	}
	st := sides[0].style
	is3D := st == css.BorderStyleInset || st == css.BorderStyleOutset || st == css.BorderStyleGroove || st == css.BorderStyleRidge
	square := !uniform && g.rBorder.IsZero() && g.rPadding.IsZero()
	for i := 0; i < 4; i++ {
		s := sides[i]
		if !s.visible() {
			continue
		}
		if square && s.style == css.BorderStyleSolid {
			if sides[(i+1)%4].w == 0 && sides[(i+3)%4].w == 0 {
				// a solid side whose neighbors have no width (a separator
				// line): its trapezoid is a rectangle
				p.c.FillRect(sideRect(g, i), solid(s.color))
				continue
			}
			if !g.border.Empty() && g.padding.Min.X <= g.border.Max.X && g.padding.Min.Y <= g.border.Max.Y {
				// square solid side with non-zero neighbors: fill its
				// exact trapezoid directly without a clip mask
				p.c.Fill(sideTrapezoid(g, i), gfx.NonZero, solid(s.color))
				continue
			}
		}
		p.c.Save()
		if !uniform || is3D {
			p.c.ClipPath(sideClip(g, i), gfx.NonZero)
		}
		p.paintSide(g, i, s)
		p.c.Restore()
		if uniform && (s.style == css.BorderStyleDotted || s.style == css.BorderStyleDashed) {
			break // one stroke covers all sides
		}
		if uniform && !is3D {
			break
		}
	}
}

// sideRect returns the band of side i (0 top, 1 right, 2 bottom, 3 left)
// between the border and padding edges, across the whole border box.
func sideRect(g boxGeom, i int) geom.Rect {
	o, in := g.border, g.padding
	switch i {
	case 0:
		return geom.Rect{Min: o.Min, Max: geom.Pt(o.Max.X, in.Min.Y)}
	case 1:
		return geom.Rect{Min: geom.Pt(in.Max.X, o.Min.Y), Max: o.Max}
	case 2:
		return geom.Rect{Min: geom.Pt(o.Min.X, in.Max.Y), Max: o.Max}
	}
	return geom.Rect{Min: o.Min, Max: geom.Pt(in.Min.X, o.Max.Y)}
}

// sideTrapezoid returns the exact border trapezoid of square side i
// (0 top, 1 right, 2 bottom, 3 left) between the border and padding edges.
func sideTrapezoid(g boxGeom, i int) *gfx.Path {
	o, in := g.border, g.padding
	p := gfx.NewPath()
	switch i {
	case 0:
		p.MoveTo(o.Min.X, o.Min.Y)
		p.LineTo(o.Max.X, o.Min.Y)
		p.LineTo(in.Max.X, in.Min.Y)
		p.LineTo(in.Min.X, in.Min.Y)
	case 1:
		p.MoveTo(o.Max.X, o.Min.Y)
		p.LineTo(o.Max.X, o.Max.Y)
		p.LineTo(in.Max.X, in.Max.Y)
		p.LineTo(in.Max.X, in.Min.Y)
	case 2:
		p.MoveTo(o.Max.X, o.Max.Y)
		p.LineTo(o.Min.X, o.Max.Y)
		p.LineTo(in.Min.X, in.Max.Y)
		p.LineTo(in.Max.X, in.Max.Y)
	default:
		p.MoveTo(o.Min.X, o.Max.Y)
		p.LineTo(o.Min.X, o.Min.Y)
		p.LineTo(in.Min.X, in.Min.Y)
		p.LineTo(in.Min.X, in.Max.Y)
	}
	p.Close()
	return p
}

// sideClip returns the trapezoid of side i (0 top, 1 right, 2 bottom,
// 3 left) between the outer corners and the inner corners.
func sideClip(g boxGeom, i int) *gfx.Path {
	o, in := g.border, g.padding
	// extend the outer corners outward along the diagonals so that
	// anti-aliasing at the outer edge is not clipped
	const e = 2
	ox0, oy0, ox1, oy1 := o.Min.X-e, o.Min.Y-e, o.Max.X+e, o.Max.Y+e
	ix0, iy0, ix1, iy1 := in.Min.X, in.Min.Y, in.Max.X, in.Max.Y
	p := gfx.NewPath()
	switch i {
	case 0:
		p.MoveTo(ox0, oy0)
		p.LineTo(ox1, oy0)
		p.LineTo(ix1, iy0)
		p.LineTo(ix0, iy0)
	case 1:
		p.MoveTo(ox1, oy0)
		p.LineTo(ox1, oy1)
		p.LineTo(ix1, iy1)
		p.LineTo(ix1, iy0)
	case 2:
		p.MoveTo(ox1, oy1)
		p.LineTo(ox0, oy1)
		p.LineTo(ix0, iy1)
		p.LineTo(ix1, iy1)
	default:
		p.MoveTo(ox0, oy1)
		p.LineTo(ox0, oy0)
		p.LineTo(ix0, iy0)
		p.LineTo(ix0, iy1)
	}
	p.Close()
	return p
}

// ring fills the area between an outer and an inner rounded rectangle
// (gfx.FillRing: the even-odd fill of both, with the straight parts
// covered without the path rasterizer).
func (p *painter) ring(outer geom.Rect, ro gfx.CornerRadii, inner geom.Rect, ri gfx.CornerRadii, paint gfx.Paint) {
	if outer.Empty() {
		return
	}
	p.c.FillRing(outer, ro, inner, ri, paint)
}

// insetGeom returns the rect/radii of the border box inset by fractions of
// the border widths (f=0 outer edge, f=1 inner edge).
func insetGeom(g boxGeom, f float64) (geom.Rect, gfx.CornerRadii) {
	e := fc.Edges{Top: g.bw.Top * f, Right: g.bw.Right * f, Bottom: g.bw.Bottom * f, Left: g.bw.Left * f}
	return insetRect(g.border, e), insetRadii(g.rBorder, e)
}

func shade(c css.Color, f float64) css.Color {
	m := func(v uint8) uint8 { return uint8(math.Max(0, math.Min(255, math.Round(float64(v)*f)))) }
	if f > 1 {
		// lighten black/dark colors visibly
		m = func(v uint8) uint8 {
			return uint8(math.Min(255, math.Round(float64(v)+(255-float64(v))*(f-1))))
		}
	}
	return css.Color{R: m(c.R), G: m(c.G), B: m(c.B), A: c.A}
}

// border3D returns the color of the dark or light half of an inset,
// outset, groove or ridge border of color c, following Blink
// (BoxBorderPainter::CalculateBorderStyleColor with Color::Dark/Light): a
// currentColor border uses #eeeeee as its base; colors too dark to darken
// (within #202020 of black) use Light() for the dark half and Light()
// twice for the light half; colors within #ebebeb of white are not
// lightened.
func border3D(c css.Color, dark bool) css.Color {
	if c.Current {
		c = css.Color{R: 238, G: 238, B: 238, A: 255}
	}
	diff := func(c css.Color, v int) int {
		r, g, b := int(c.R)-v, int(c.G)-v, int(c.B)-v
		return r*r + g*g + b*b
	}
	tooDark := diff(c, 0) <= 3*0x20*0x20
	if dark {
		if tooDark {
			return blinkLight(c)
		}
		return blinkDark(c)
	}
	if tooDark {
		return blinkLight(blinkLight(c))
	}
	if diff(c, 255) > 3*(255-0xeb)*(255-0xeb) {
		return blinkLight(c)
	}
	return c
}

// blinkScale is Blink's nextafterf(256, 0) channel scale.
const blinkScale = 255.99998474121094

func blinkDark(c css.Color) css.Color {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	v := math.Max(r, math.Max(g, b))
	if v == 0 {
		return css.Color{A: c.A}
	}
	m := math.Max(0, (v-0.33)/v)
	return css.Color{R: chan8(m * r), G: chan8(m * g), B: chan8(m * b), A: c.A}
}

func blinkLight(c css.Color) css.Color {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	v := math.Max(r, math.Max(g, b))
	if v == 0 {
		return css.Color{R: 0x54, G: 0x54, B: 0x54, A: c.A}
	}
	m := math.Min(1, v+0.33) / v
	return css.Color{R: chan8(m * r), G: chan8(m * g), B: chan8(m * b), A: c.A}
}

func chan8(f float64) uint8 {
	return uint8(math.Max(0, math.Min(255, math.Floor(f*blinkScale))))
}

func (p *painter) paintSide(g boxGeom, i int, s side) {
	col := s.color
	switch s.style {
	case css.BorderStyleSolid:
		p.ring(g.border, g.rBorder, g.padding, g.rPadding, solid(col))
	case css.BorderStyleDouble:
		if s.w < 3 {
			p.ring(g.border, g.rBorder, g.padding, g.rPadding, solid(col))
			return
		}
		r1, rr1 := insetGeom(g, 1.0/3)
		r2, rr2 := insetGeom(g, 2.0/3)
		p.ring(g.border, g.rBorder, r1, rr1, solid(col))
		p.ring(r2, rr2, g.padding, g.rPadding, solid(col))
	case css.BorderStyleGroove, css.BorderStyleRidge:
		dark, light := border3D(col, true), border3D(col, false)
		if s.style == css.BorderStyleRidge {
			dark, light = light, dark
		}
		a, b := dark, light
		if i == 1 || i == 2 {
			a, b = light, dark
		}
		mid, rm := insetGeom(g, 0.5)
		p.ring(g.border, g.rBorder, mid, rm, solid(a))
		p.ring(mid, rm, g.padding, g.rPadding, solid(b))
	case css.BorderStyleInset, css.BorderStyleOutset:
		dark := (s.style == css.BorderStyleInset) == (i == 0 || i == 3)
		c := border3D(col, dark)
		p.ring(g.border, g.rBorder, g.padding, g.rPadding, solid(c))
	case css.BorderStyleDotted, css.BorderStyleDashed:
		mid, rm := insetGeom(g, 0.5)
		path := roundRectPath(mid, rm)
		w := s.w
		st := gfx.StrokeStyle{Width: w, Join: gfx.MiterJoin, MiterLimit: 10}
		if s.style == css.BorderStyleDotted {
			st.Cap = gfx.RoundCap
			if w < 2 {
				st.Cap = gfx.SquareCap
				st.Dash = []float64{0.001, 2 * w}
				st.Cap = gfx.ButtCap
				st.Dash = []float64{w, w}
			} else {
				st.Dash = []float64{0, 2 * w}
			}
		} else {
			d := math.Max(3*w, 3)
			st.Dash = []float64{d, d}
		}
		p.c.Stroke(path, st, solid(col))
	default:
		p.ring(g.border, g.rBorder, g.padding, g.rPadding, solid(col))
	}
}

// paintOutline paints the outline of b around rect r (border box).
func (p *painter) paintOutline(b *Box, r geom.Rect) {
	cs := b.Style
	w := cs.OutlineWidth
	if !(w > 0) {
		return
	}
	style := cs.OutlineStyle
	col := cs.OutlineColor
	if style == css.BorderStyleAuto {
		style = css.BorderStyleSolid
		if col.Current {
			col = css.Color{R: 16, G: 16, B: 16, A: 255}
		}
	}
	if col.IsTransparent() {
		return
	}
	rects := []geom.Rect{r}
	if b.kind == kindInline {
		// fragments sit at fractional x; Blink pixel-snaps each one
		// (PixelSnappedIntRect) before drawing its outline
		rects = inlineRects(b)
		sc := p.deviceScale()
		snap := func(v float64) float64 { return math.Round(v*sc) / sc }
		for i, rr := range rects {
			rects[i] = geom.Rect{Min: geom.Pt(snap(rr.Min.X), snap(rr.Min.Y)), Max: geom.Pt(snap(rr.Max.X), snap(rr.Max.Y))}
		}
	}
	for _, rr := range rects {
		off := cs.OutlineOffset + w
		outer := geom.Rect{Min: geom.Pt(rr.Min.X-off, rr.Min.Y-off), Max: geom.Pt(rr.Max.X+off, rr.Max.Y+off)}
		radii := borderRadii(cs, rr.W(), rr.H())
		ro := growRadii(radii, off)
		g := boxGeom{border: outer, rBorder: ro, bw: fc.Edges{Top: w, Right: w, Bottom: w, Left: w}}
		g.padding = insetRect(outer, g.bw)
		g.rPadding = insetRadii(ro, g.bw)
		p.paintSide(g, 0, side{w: w, style: style, color: col})
	}
}

func growRadii(r gfx.CornerRadii, d float64) gfx.CornerRadii {
	if r.IsZero() {
		return r
	}
	for i := range r {
		if r[i].X > 0 {
			r[i].X = math.Max(0, r[i].X+d)
		}
		if r[i].Y > 0 {
			r[i].Y = math.Max(0, r[i].Y+d)
		}
	}
	return r
}

// inlineRects returns the border rects (absolute) of an inline box's
// fragments.
func inlineRects(b *Box) []geom.Rect {
	var out []geom.Rect
	root := b.ifcRoot
	if root == nil {
		return nil
	}
	for _, ln := range root.lines {
		for _, fr := range ln.frags {
			if fr.kind == fragBox && fr.box == b {
				out = append(out, geom.RectXYWH(b.ax+fr.x, b.ay+fr.y, fr.w, fr.h))
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// shadows

// blurredFill fills path (user space) blurred by sigma (CSS px), optionally
// excluding (even-odd) a hole path, with color col.
func (p *painter) blurredFill(path *gfx.Path, rule gfx.FillRule, sigma float64, col css.Color) {
	if sigma <= 0.01 {
		p.c.Fill(path, rule, solid(col))
		return
	}
	m := p.c.Transform()
	s := p.deviceScale()
	ds := sigma * s
	// the blur radius and the transformed path come from CSS (blur under
	// any transform): the mask bounds are computed in float64, clipped to
	// the clip box grown by the blur reach, before any int conversion
	padf := math.Ceil(ds*3) + 2
	cb := p.c.ClipBounds()
	pb := m.TransformRect(path.Bounds())
	if !(padf < 1<<24) || !finiteRect(pb) {
		return // a reach beyond any raster
	}
	fb := geom.Rect{Min: geom.Pt(math.Floor(cb.Min.X)-padf, math.Floor(cb.Min.Y)-padf), Max: geom.Pt(math.Ceil(cb.Max.X)+padf, math.Ceil(cb.Max.Y)+padf)}
	fb = fb.Intersect(geom.Rect{Min: geom.Pt(math.Floor(pb.Min.X)-padf, math.Floor(pb.Min.Y)-padf), Max: geom.Pt(math.Ceil(pb.Max.X)+padf, math.Ceil(pb.Max.Y)+padf)})
	if fb.Empty() || fb.W()*fb.H() > 16<<20 {
		return
	}
	bounds := image.Rect(int(fb.Min.X), int(fb.Min.Y), int(fb.Max.X), int(fb.Max.Y))
	mask := gfx.RasterizeMask(path, m, rule, bounds)
	if mask == nil {
		return
	}
	gfx.BlurAlpha(mask, ds)
	p.c.FillMask(mask, 0, 0, solid(col))
}

// boundShadowHole bounds the outer-shadow clip hole by the shadow extent
// (tests turn it off to compare against the unbounded hole).
var boundShadowHole = true

func (p *painter) paintOuterShadows(cs *css.ComputedStyle, g boxGeom) {
	shadows := cs.BoxShadow
	has := false
	for _, s := range shadows {
		if !s.Inset && !s.Color.IsTransparent() {
			has = true
		}
	}
	if !has {
		return
	}
	p.c.Save()
	// The shadow is not drawn below the border box. The even-odd hole's
	// outer rectangle only needs to reach as far as any shadow can paint:
	// blurredFill's blur (σ = blur/2, scaled by deviceScale) reaches at
	// most 3σ + 2 device px beyond the shadow rect, which is at most
	// |offset| + spread from the border box. Distances shrink by at most
	// the transform's smallest singular value. A huge rectangle would make
	// ClipPath rasterize a mask over the whole clip box for every
	// shadowed box.
	far := 1e5
	if boundShadowHole {
		m := p.c.Transform()
		ds, smin := p.deviceScale(), minScale(m)
		if smin > 1e-3 {
			f := 0.0
			for _, s := range shadows {
				if !s.Inset {
					reach := (math.Max(0, s.Blur)*1.5*ds + 4) / smin
					f = math.Max(f, math.Abs(s.OffsetX)+math.Abs(s.OffsetY)+math.Max(0, s.Spread)+reach)
				}
			}
			if f+4 < far { // also NaN
				far = f + 4
			}
		}
	}
	hole := gfx.NewPath()
	hole.Rect(g.border.Min.X-far, g.border.Min.Y-far, g.border.W()+2*far, g.border.H()+2*far)
	hole.Append(roundRectPath(g.border, g.rBorder), geom.Identity)
	p.c.ClipPath(hole, gfx.EvenOdd)
	for i := len(shadows) - 1; i >= 0; i-- {
		s := shadows[i]
		if s.Inset || s.Color.IsTransparent() {
			continue
		}
		r := g.border
		r = geom.Rect{Min: geom.Pt(r.Min.X-s.Spread+s.OffsetX, r.Min.Y-s.Spread+s.OffsetY), Max: geom.Pt(r.Max.X+s.Spread+s.OffsetX, r.Max.Y+s.Spread+s.OffsetY)}
		if r.Empty() {
			continue
		}
		radii := spreadRadii(g.rBorder, s.Spread)
		p.blurredRRect(r, radii, s.Blur/2, s.Color)
	}
	p.c.Restore()
}

// minScale returns the smallest singular value of m's linear part: the
// least factor by which m shrinks a distance.
func minScale(m geom.Matrix) float64 {
	t := m.A*m.A + m.B*m.B + m.C*m.C + m.D*m.D
	det := m.A*m.D - m.B*m.C
	d := t*t - 4*det*det
	if d < 0 {
		d = 0
	}
	v := (t - math.Sqrt(d)) / 2
	if !(v > 0) || math.IsInf(v, 0) {
		return 0
	}
	return math.Sqrt(v)
}

// spreadRadii adjusts radii for a shadow spread (CSS Backgrounds 3 §7.2).
func spreadRadii(r gfx.CornerRadii, spread float64) gfx.CornerRadii {
	if r.IsZero() || spread == 0 {
		return r
	}
	f := func(v float64) float64 {
		if v <= 0 {
			return 0
		}
		if spread >= 0 && v < spread {
			ratio := v / spread
			return v + spread*(1+(ratio-1)*(ratio-1)*(ratio-1))
		}
		return math.Max(0, v+spread)
	}
	for i := range r {
		r[i].X, r[i].Y = f(r[i].X), f(r[i].Y)
	}
	return r
}

func (p *painter) paintInsetShadows(cs *css.ComputedStyle, g boxGeom) {
	shadows := cs.BoxShadow
	has := false
	for _, s := range shadows {
		if s.Inset && !s.Color.IsTransparent() {
			has = true
		}
	}
	if !has || g.padding.Empty() {
		return
	}
	p.c.Save()
	p.c.ClipPath(roundRectPath(g.padding, g.rPadding), gfx.NonZero)
	for i := len(shadows) - 1; i >= 0; i-- {
		s := shadows[i]
		if !s.Inset || s.Color.IsTransparent() {
			continue
		}
		in := g.padding
		in = geom.Rect{Min: geom.Pt(in.Min.X+s.Spread+s.OffsetX, in.Min.Y+s.Spread+s.OffsetY), Max: geom.Pt(in.Max.X-s.Spread+s.OffsetX, in.Max.Y-s.Spread+s.OffsetY)}
		pad := s.Blur*2 + math.Abs(s.OffsetX) + math.Abs(s.OffsetY) + math.Abs(s.Spread) + 10
		outer := geom.Rect{Min: geom.Pt(g.padding.Min.X-pad, g.padding.Min.Y-pad), Max: geom.Pt(g.padding.Max.X+pad, g.padding.Max.Y+pad)}
		path := gfx.NewPath()
		path.Rect(outer.Min.X, outer.Min.Y, outer.W(), outer.H())
		if !in.Empty() {
			path.Append(roundRectPath(in, spreadRadii(g.rPadding, -s.Spread)), geom.Identity)
		}
		p.blurredFill(path, gfx.EvenOdd, s.Blur/2, s.Color)
	}
	p.c.Restore()
}

// ---------------------------------------------------------------------------
// inline boxes

// paintInlineBox paints the background, border and shadows of one inline
// box fragment. Edges are only drawn on the start/end fragments
// (box-decoration-break: slice).
func (p *painter) paintInlineBox(it *ditem) {
	b, fr := it.box, it.fr
	cs := b.Style
	r := geom.RectXYWH(it.ox+fr.x, it.oy+fr.y, fr.w, fr.h)
	bw, pad := b.border, b.padding
	if !fr.startEdge {
		bw.Left, pad.Left = 0, 0
	}
	if !fr.endEdge {
		bw.Right, pad.Right = 0, 0
	}
	if cs.Direction == css.DirectionRtl {
		// start edge is on the right
		bw, pad = b.border, b.padding
		if !fr.startEdge {
			bw.Right, pad.Right = 0, 0
		}
		if !fr.endEdge {
			bw.Left, pad.Left = 0, 0
		}
	}
	g := makeGeom(cs, r, bw, pad)
	if !fr.startEdge || !fr.endEdge {
		// no rounding on sliced edges
		if bw.Left == 0 && pad.Left == 0 {
			g.rBorder[0], g.rBorder[3] = geom.Point{}, geom.Point{}
			g.rPadding[0], g.rPadding[3] = geom.Point{}, geom.Point{}
		}
		if bw.Right == 0 && pad.Right == 0 {
			g.rBorder[1], g.rBorder[2] = geom.Point{}, geom.Point{}
			g.rPadding[1], g.rPadding[2] = geom.Point{}, geom.Point{}
		}
	}
	p.paintOuterShadows(cs, g)
	p.paintBackground(b, cs, g, g, nil)
	p.paintInsetShadows(cs, g)
	p.paintBorder(cs, g)
}

// ---------------------------------------------------------------------------
// tables

func (p *painter) paintTableBorders(b *Box) {
	res := b.tableRes().res
	for _, s := range res.Borders {
		if s.Width <= 0 || s.Color.IsTransparent() || s.Style == css.BorderStyleNone || s.Style == css.BorderStyleHidden {
			continue
		}
		x0, y0, x1, y1 := b.ax+s.X0, b.ay+s.Y0, b.ax+s.X1, b.ay+s.Y1
		horiz := y0 == y1
		var r geom.Rect
		if horiz {
			r = geom.Rect{Min: geom.Pt(math.Min(x0, x1), y0-s.Width/2), Max: geom.Pt(math.Max(x0, x1), y0+s.Width/2)}
		} else {
			r = geom.Rect{Min: geom.Pt(x0-s.Width/2, math.Min(y0, y1)), Max: geom.Pt(x0+s.Width/2, math.Max(y0, y1))}
		}
		switch s.Style {
		case css.BorderStyleDotted, css.BorderStyleDashed:
			path := gfx.NewPath()
			path.MoveTo(x0, y0)
			path.LineTo(x1, y1)
			st := gfx.StrokeStyle{Width: s.Width}
			if s.Style == css.BorderStyleDotted {
				st.Dash = []float64{s.Width, s.Width}
			} else {
				d := math.Max(3*s.Width, 3)
				st.Dash = []float64{d, d}
			}
			p.c.Stroke(path, st, solid(s.Color))
		case css.BorderStyleDouble:
			if s.Width >= 3 {
				t := s.Width / 3
				if horiz {
					p.c.FillRect(geom.Rect{Min: r.Min, Max: geom.Pt(r.Max.X, r.Min.Y+t)}, solid(s.Color))
					p.c.FillRect(geom.Rect{Min: geom.Pt(r.Min.X, r.Max.Y-t), Max: r.Max}, solid(s.Color))
				} else {
					p.c.FillRect(geom.Rect{Min: r.Min, Max: geom.Pt(r.Min.X+t, r.Max.Y)}, solid(s.Color))
					p.c.FillRect(geom.Rect{Min: geom.Pt(r.Max.X-t, r.Min.Y), Max: r.Max}, solid(s.Color))
				}
				continue
			}
			p.c.FillRect(r, solid(s.Color))
		case css.BorderStyleInset, css.BorderStyleGroove:
			p.c.FillRect(r, solid(border3D(s.Color, true)))
		default:
			p.c.FillRect(r, solid(s.Color))
		}
	}
}
