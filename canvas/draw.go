package canvas

import (
	"image"
	"image/color"
	"math"

	"browser/gfx"
	"browser/internal/geom"
)

// FillRule is a CanvasFillRule.
type FillRule = gfx.FillRule

const (
	NonZero = gfx.NonZero
	EvenOdd = gfx.EvenOdd
)

// ParseFillRule maps "nonzero"/"evenodd" (the bindings throw TypeError on
// anything else).
func ParseFillRule(s string) (FillRule, bool) {
	switch s {
	case "nonzero":
		return NonZero, true
	case "evenodd":
		return EvenOdd, true
	}
	return NonZero, false
}

// maxShadowBlur caps the blur handed to gfx (σ = blur/2): gfx sizes its
// shadow buffers from the unclamped deviation.
const maxShadowBlur = 400

// syncGC copies the compositing state into the gfx canvas with transform m.
func (c *Context2D) syncGC(g *gfx.Canvas, m geom.Matrix, withEffects bool) {
	g.SetTransform(m)
	if withEffects {
		g.SetGlobalAlpha(c.st.globalAlpha)
		g.SetCompositeOp(c.st.op)
		if c.shadowActive() {
			sc := c.st.shadowColor
			g.SetShadow(gfx.Shadow{OffsetX: c.st.shadowX, OffsetY: c.st.shadowY, Blur: math.Min(c.st.shadowBlur, maxShadowBlur),
				Color: color.NRGBA{R: sc.R, G: sc.G, B: sc.B, A: sc.A}})
		} else {
			g.SetShadow(gfx.Shadow{})
		}
	} else {
		g.SetGlobalAlpha(1)
		g.SetCompositeOp(gfx.SourceOver)
		g.SetShadow(gfx.Shadow{})
	}
	g.SetImageSmoothing(c.st.smoothing, c.sampleFilter())
}

// paintFor returns the gfx paint of style s. prefix is prepended to the
// paint's own transform: it is used when the geometry is already in device
// space and the gfx canvas transform is identity.
func (c *Context2D) paintFor(s paintStyle, prefix geom.Matrix) gfx.Paint {
	p := s.paint()
	switch v := p.(type) {
	case *gfx.LinearGradient:
		v.Transform = prefix
	case *gfx.RadialGradient:
		v.Transform = prefix
	case *gfx.ConicGradient:
		v.Transform = prefix
	case *gfx.Pattern:
		v.Transform = prefix.Mul(matOrIdent(v.Transform))
		v.Filter = c.sampleFilter()
	}
	return p
}

func matOrIdent(m geom.Matrix) geom.Matrix {
	if m == (geom.Matrix{}) {
		return geom.Identity
	}
	return m
}

// render runs a drawing operation. draw receives a gfx canvas whose state
// (transform tr, alpha, operator, shadow, clip) is set up; when a filter is
// active it draws into an offscreen canvas that is then filtered and
// composited with shadow/alpha/operator/clip. dev is a conservative device
// bounding box of the drawn geometry (used for alpha:false fix-ups); ok=false
// means unknown.
func (c *Context2D) render(tr geom.Matrix, dev geom.Rect, devOK bool, draw func(g *gfx.Canvas)) {
	if c.img.Rect.Empty() {
		return
	}
	if devOK && !c.st.op.Unbounded() && !c.mayTouch(dev) {
		return // entirely outside the clip, including shadow and filter reach
	}
	if len(c.st.filters) > 0 {
		if c.renderFiltered(tr, dev, devOK, draw) {
			c.fixOpaque(geom.Rect{}, false)
		}
		return
	}
	if c.shadowActive() {
		release, ok := c.reserveTemp(c.shadowTempPixels(dev, devOK))
		if !ok {
			return
		}
		if release != nil {
			defer release()
		}
	}
	c.syncGC(c.gc, tr, true)
	draw(c.gc)
	c.fixOpaque(dev, devOK)
}

// rectPixels returns the area of r in pixels, avoiding 32-bit int overflow.
func rectPixels(r image.Rectangle) int64 {
	if r.Min.X >= r.Max.X || r.Min.Y >= r.Max.Y {
		return 0
	}
	return (int64(r.Max.X) - int64(r.Min.X)) * (int64(r.Max.Y) - int64(r.Min.Y))
}

// shadowTempPixels estimates the peak temporary RGBA-equivalent pixels
// that gfx.Canvas.paintWithShadow and compositeShadow allocate for a draw
// with conservative device bounds dev.
func (c *Context2D) shadowTempPixels(dev geom.Rect, devOK bool) int64 {
	cb := c.gc.ClipBounds()
	cbox := image.Rect(int(math.Floor(cb.Min.X)), int(math.Floor(cb.Min.Y)),
		int(math.Ceil(cb.Max.X)), int(math.Ceil(cb.Max.Y))).Intersect(c.img.Rect)
	if cbox.Empty() {
		return 0
	}
	sigma := math.Min(c.st.shadowBlur, maxShadowBlur) / 2
	reach := int(math.Ceil(sigma*3)) + 4
	ox, oy := int(math.Round(clampF(c.st.shadowX))), int(math.Round(clampF(c.st.shadowY)))
	shadowSrc := cbox.Add(image.Pt(-ox, -oy)).Inset(-reach)
	bounds := cbox.Union(shadowSrc)
	if devOK && allFinite(dev.Min.X, dev.Min.Y, dev.Max.X, dev.Max.Y) {
		bounds = image.Rect(int(math.Floor(clampF(dev.Min.X))), int(math.Floor(clampF(dev.Min.Y))),
			int(math.Ceil(clampF(dev.Max.X))), int(math.Ceil(clampF(dev.Max.Y)))).Inset(-2)
	}
	direct := bounds.Intersect(cbox)
	shadowArea := bounds.Intersect(shadowSrc)
	area := bounds.Intersect(cbox.Union(shadowSrc))
	if area.Empty() {
		return 0
	}
	aPx := rectPixels(area)
	dPx := rectPixels(direct)
	sPx := rectPixels(shadowArea)
	split := aPx > 2*(dPx+sPx)+4096
	var o image.Rectangle
	if !shadowArea.Empty() {
		o = cbox.Sub(image.Pt(ox, oy)).Intersect(shadowArea.Inset(-reach))
	}
	bPx := rectPixels(o)
	var blurPx int64
	if bPx > 0 {
		if sigma <= 32 {
			const bandPixels = 4 << 20
			pad := int(math.Ceil(sigma*3)) + 1
			band := int64(o.Dx()) * int64(o.Dy()+2*pad)
			if band > bandPixels {
				band = bandPixels
			}
			if sigma > 0 {
				blurPx = (band*5 + 3) / 4 // alpha (1B/px) + BlurAlpha buf+tmp (4B/px)
			} else {
				blurPx = (band + 3) / 4 // alpha (1B/px)
			}
		} else {
			f := int64(math.Ceil(sigma / 16))
			low := ((int64(o.Dx())+f-1)/f + 64) * ((int64(o.Dy())+f-1)/f + 64)
			blurPx = (low*5 + 3) / 4
		}
	}
	if split {
		return max(sPx+bPx+blurPx, dPx)
	}
	return aPx + bPx + blurPx
}

// mayTouch reports whether drawing geometry with device bounds dev can
// affect pixels inside the clip (directly, via the shadow or via filters).
func (c *Context2D) mayTouch(dev geom.Rect) bool {
	if !allFinite(dev.Min.X, dev.Min.Y, dev.Max.X, dev.Max.Y) {
		return true
	}
	grow := func(r geom.Rect, d float64) geom.Rect {
		return geom.Rect{Min: geom.Point{X: r.Min.X - d, Y: r.Min.Y - d}, Max: geom.Point{X: r.Max.X + d, Y: r.Max.Y + d}}
	}
	reach := grow(dev, 2)
	if len(c.st.filters) > 0 {
		reach = grow(reach, float64(filterMargin(c.st.filters))+2)
	}
	if c.shadowActive() {
		sh := grow(reach, math.Min(c.st.shadowBlur, maxShadowBlur)*1.5+2).Translate(c.st.shadowX, c.st.shadowY)
		reach = reach.Union(sh)
	}
	cb := c.gc.ClipBounds()
	return !reach.Intersect(cb).Empty()
}

// fixOpaque enforces alpha:false (an opaque canvas ignores attempts to
// change alpha: equivalent to compositing the result onto black).
func (c *Context2D) fixOpaque(dev geom.Rect, ok bool) {
	if c.opts.Alpha {
		return
	}
	box := c.gc.ClipBounds()
	if ok && !c.st.op.Unbounded() {
		if c.shadowActive() {
			pad := c.st.shadowBlur*1.5 + 2
			sh := dev.Translate(c.st.shadowX, c.st.shadowY)
			sh = geom.Rect{Min: geom.Point{X: sh.Min.X - pad, Y: sh.Min.Y - pad}, Max: geom.Point{X: sh.Max.X + pad, Y: sh.Max.Y + pad}}
			dev = dev.Union(sh)
		}
		dev = geom.Rect{Min: geom.Point{X: dev.Min.X - 2, Y: dev.Min.Y - 2}, Max: geom.Point{X: dev.Max.X + 2, Y: dev.Max.Y + 2}}
		box = box.Intersect(dev)
	}
	c.opaqueRegion(box)
}

// opaqueRegion sets alpha to 255 for the device pixels touching box.
func (c *Context2D) opaqueRegion(box geom.Rect) {
	r := image.Rect(int(math.Floor(clampF(box.Min.X))), int(math.Floor(clampF(box.Min.Y))),
		int(math.Ceil(clampF(box.Max.X))), int(math.Ceil(clampF(box.Max.Y)))).Intersect(c.img.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		o := c.img.PixOffset(r.Min.X, y)
		row := c.img.Pix[o : o+4*r.Dx()]
		for i := 3; i < len(row); i += 4 {
			row[i] = 255
		}
	}
}

func clampF(v float64) float64 {
	if v != v {
		return 0
	}
	return math.Max(-1<<30, math.Min(1<<30, v))
}

// ---- rectangles ----

// ClearRect clears the rectangle (within the clip) to transparent black
// (opaque black for alpha:false canvases).
func (c *Context2D) ClearRect(x, y, w, h float64) {
	if !allFinite(x, y, w, h) || w == 0 || h == 0 || c.img.Rect.Empty() {
		return
	}
	c.gc.SetTransform(c.st.ctm)
	c.gc.ClearRect(geom.RectXYWH(x, y, w, h))
	if !c.opts.Alpha {
		dev := c.st.ctm.TransformRect(normRect(x, y, w, h))
		c.opaqueRegion(c.gc.ClipBounds().Intersect(dev))
	}
}

func normRect(x, y, w, h float64) geom.Rect {
	if w < 0 {
		x, w = x+w, -w
	}
	if h < 0 {
		y, h = y+h, -h
	}
	return geom.RectXYWH(x, y, w, h)
}

// FillRect fills the rectangle with fillStyle (does not touch the path).
func (c *Context2D) FillRect(x, y, w, h float64) {
	if !allFinite(x, y, w, h) || w == 0 || h == 0 {
		return
	}
	r := normRect(x, y, w, h)
	paint := c.paintFor(c.st.fill, geom.Identity)
	c.render(c.st.ctm, c.st.ctm.TransformRect(r), true, func(g *gfx.Canvas) {
		g.FillRect(r, paint)
	})
}

// StrokeRect strokes the rectangle outline with strokeStyle and the line
// styles. With one zero dimension it strokes a line; with both zero it
// draws nothing.
func (c *Context2D) StrokeRect(x, y, w, h float64) {
	if !allFinite(x, y, w, h) || (w == 0 && h == 0) {
		return
	}
	p := &gfx.Path{}
	if w == 0 || h == 0 {
		p.MoveTo(x, y)
		p.LineTo(x+w, y+h)
	} else {
		p.Rect(x, y, w, h)
	}
	c.strokeUser(p)
}

// ---- paths ----

// Fill fills the current default path.
func (c *Context2D) Fill(rule FillRule) {
	if c.path.Empty() {
		if c.st.op.Unbounded() {
			c.fillDevice(&gfx.Path{}, rule)
		}
		return
	}
	c.fillDevice(&c.path, rule)
}

// fillDevice fills a device-space path; the paint follows the CTM.
func (c *Context2D) fillDevice(p *gfx.Path, rule FillRule) {
	paint := c.paintFor(c.st.fill, c.st.ctm)
	c.render(geom.Identity, p.ControlBounds(), !p.Empty(), func(g *gfx.Canvas) {
		g.Fill(p, rule, paint)
	})
}

// FillPath fills a Path2D (transformed by the CTM).
func (c *Context2D) FillPath(path *Path2D, rule FillRule) {
	if path == nil {
		return
	}
	p := &path.p
	paint := c.paintFor(c.st.fill, geom.Identity)
	c.render(c.st.ctm, c.st.ctm.TransformRect(p.ControlBounds()), !p.Empty(), func(g *gfx.Canvas) {
		g.Fill(p, rule, paint)
	})
}

// Stroke strokes the current default path.
func (c *Context2D) Stroke() {
	if c.path.Empty() {
		return
	}
	inv, ok := c.st.ctm.Invert()
	if !ok || !invertible(c.st.ctm) {
		return
	}
	c.strokeUser(c.path.Transformed(inv))
}

// StrokePath strokes a Path2D.
func (c *Context2D) StrokePath(path *Path2D) {
	if path == nil {
		return
	}
	c.strokeUser(&path.p)
}

// strokeUser strokes a user-space path under the CTM.
func (c *Context2D) strokeUser(p *gfx.Path) {
	if p.Empty() || !invertible(c.st.ctm) {
		return
	}
	c.strokeUnder(p, c.st.ctm, c.paintFor(c.st.stroke, geom.Identity))
}

// strokeUnder strokes p (in the space mapped to device space by m) with the
// current line styles.
func (c *Context2D) strokeUnder(p *gfx.Path, m geom.Matrix, paint gfx.Paint) {
	st := c.boundedStroke(p)
	b := p.ControlBounds()
	pad := c.st.lineWidth/2*math.Max(c.st.miterLimit, 1.5) + 1
	b = geom.Rect{Min: geom.Point{X: b.Min.X - pad, Y: b.Min.Y - pad}, Max: geom.Point{X: b.Max.X + pad, Y: b.Max.Y + pad}}
	tol := strokeTolerance(m, st.Width)
	c.render(m, m.TransformRect(b), true, func(g *gfx.Canvas) {
		out := gfx.StrokeToPathStop(c.cullForStroke(p, m, st, pad), st, tol, g.Interrupted)
		if out == nil {
			return // interrupted
		}
		g.Fill(out, NonZero, paint)
	})
}

// cullForStroke simplifies the parts of p (in the space m maps to device
// space) that cannot reach a visible pixel: geometry beyond the clip, the
// filter margin and the shadow's reach (pad is the stroke's reach in path
// units). Dashed strokes are left alone, as culling changes arc lengths.
func (c *Context2D) cullForStroke(p *gfx.Path, m geom.Matrix, st gfx.StrokeStyle, pad float64) *gfx.Path {
	if len(st.Dash) > 0 {
		return p
	}
	inv, ok := m.Invert()
	if !ok {
		return p
	}
	grow := func(r geom.Rect, d float64) geom.Rect {
		return geom.Rect{Min: geom.Point{X: r.Min.X - d, Y: r.Min.Y - d}, Max: geom.Point{X: r.Max.X + d, Y: r.Max.Y + d}}
	}
	vis := grow(c.gc.ClipBounds(), 2)
	if len(c.st.filters) > 0 {
		vis = grow(vis, float64(filterMargin(c.st.filters))+2)
	}
	if c.shadowActive() {
		sh := grow(vis, math.Min(c.st.shadowBlur, maxShadowBlur)*1.5+2).Translate(-c.st.shadowX, -c.st.shadowY)
		vis = vis.Union(sh)
	}
	return p.CullCurves(grow(inv.TransformRect(vis), pad))
}

// strokeTolerance returns the flattening tolerance (in path units) for
// stroking under m: DefaultTolerance device pixels, but never finer than
// 1e-4 of the half line width. The floor bounds the work under enormous
// zoom factors (gfx emits up to 1024 round-join points per flattened vertex
// when the tolerance is tiny relative to the width; see TODO.md).
func strokeTolerance(m geom.Matrix, width float64) float64 {
	a, b, cc, d := m.A, m.B, m.C, m.D
	s1 := a*a + b*b + cc*cc + d*d
	det := a*d - b*cc
	disc := math.Max(s1*s1-4*det*det, 0)
	sc := math.Sqrt((s1 + math.Sqrt(disc)) / 2)
	tol := gfx.DefaultTolerance
	if sc > 0 && allFinite(sc) {
		tol /= sc
	}
	if floor := width / 2 * 1e-4; tol < floor {
		tol = floor
	}
	return tol
}

// boundedStroke returns the stroke style, dropping dashes that would create
// an unreasonable number of dash segments for p.
func (c *Context2D) boundedStroke(p *gfx.Path) gfx.StrokeStyle {
	st := c.strokeStyle()
	if len(st.Dash) == 0 {
		return st
	}
	sum := 0.0
	for _, d := range st.Dash {
		sum += d
	}
	if !(sum > 0) || math.IsInf(sum, 0) {
		st.Dash = nil
		return st
	}
	b := p.ControlBounds()
	// Path length ≤ sum of control polygon lengths; estimate cheaply.
	length := 0.0
	var prev geom.Point
	p.Iterate(func(v gfx.Verb, pts []geom.Point) {
		for _, q := range pts {
			if v != gfx.VerbMoveTo {
				length += q.Sub(prev).Len()
			}
			prev = q
		}
	})
	_ = b
	if !(length/sum*float64(len(st.Dash)) < 4e6) {
		st.Dash = nil
	}
	return st
}

// Clip intersects the clipping region with the current default path.
func (c *Context2D) Clip(rule FillRule) {
	if c.img.Rect.Empty() {
		return
	}
	c.gc.SetTransform(geom.Identity)
	c.gc.ClipPath(&c.path, rule)
}

// ClipPath intersects the clipping region with a Path2D.
func (c *Context2D) ClipPath(path *Path2D, rule FillRule) {
	if path == nil || c.img.Rect.Empty() {
		return
	}
	c.gc.SetTransform(c.st.ctm)
	c.gc.ClipPath(&path.p, rule)
}

// IsPointInPath reports whether the canvas-space point (x, y) (unaffected by
// the CTM) is inside the current default path. Edges count as inside.
func (c *Context2D) IsPointInPath(x, y float64, rule FillRule) bool {
	if !allFinite(x, y) {
		return false
	}
	return c.path.Contains(geom.Point{X: x, Y: y}, rule)
}

// IsPointInPath2D is isPointInPath(path, x, y, rule): path is transformed by
// the CTM.
func (c *Context2D) IsPointInPath2D(path *Path2D, x, y float64, rule FillRule) bool {
	if path == nil || !allFinite(x, y) || !invertible(c.st.ctm) {
		return false
	}
	inv, _ := c.st.ctm.Invert()
	return path.p.Contains(inv.Apply(geom.Point{X: x, Y: y}), rule)
}

// IsPointInStroke reports whether (x, y) (canvas space) is inside the stroke
// of the current default path with the current line styles.
func (c *Context2D) IsPointInStroke(x, y float64) bool {
	if !allFinite(x, y) || c.path.Empty() || !invertible(c.st.ctm) {
		return false
	}
	inv, _ := c.st.ctm.Invert()
	return c.pointInStroke(c.path.Transformed(inv), inv.Apply(geom.Point{X: x, Y: y}))
}

// IsPointInStroke2D is isPointInStroke(path, x, y).
func (c *Context2D) IsPointInStroke2D(path *Path2D, x, y float64) bool {
	if path == nil || !allFinite(x, y) || !invertible(c.st.ctm) {
		return false
	}
	inv, _ := c.st.ctm.Invert()
	return c.pointInStroke(&path.p, inv.Apply(geom.Point{X: x, Y: y}))
}

func (c *Context2D) pointInStroke(p *gfx.Path, pt geom.Point) bool {
	if p.Empty() {
		return false
	}
	st := c.boundedStroke(p)
	out := gfx.StrokeToPathStop(p, st, strokeTolerance(c.st.ctm, st.Width), c.interrupted)
	if out == nil {
		return false // interrupted
	}
	return out.Contains(pt, NonZero)
}

// DrawFocusIfNeeded draws a focus ring around the current default path (or
// path, when non-nil) if focused is true (the bindings decide whether the
// element is focused). The ring ignores shadows, alpha and the operator.
func (c *Context2D) DrawFocusIfNeeded(focused bool, path *Path2D) {
	if !focused || c.img.Rect.Empty() {
		return
	}
	var p *gfx.Path
	if path != nil {
		p = path.p.Transformed(c.st.ctm)
	} else {
		p = &c.path
	}
	if p.Empty() {
		return
	}
	c.syncGC(c.gc, geom.Identity, false)
	c.gc.Stroke(p, gfx.StrokeStyle{Width: 2, Join: gfx.RoundJoin}, color.NRGBA{R: 0x10, G: 0x60, B: 0xd0, A: 255})
	c.fixOpaque(geom.Rect{}, false)
}
