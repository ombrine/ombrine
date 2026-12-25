package pdf

import (
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
)

// Raster fallbacks: what PDF cannot express (conic gradients, repeating
// radial gradients, blurred shadows, ...) is rasterized for the operation
// concerned only, into an image XObject placed in device space.

const (
	maxRasterPixels    = 4096 * 4096
	maxDocRasterPixels = 1 << 26 // 64 Mpx (256 MiB) total raster fallback work per PDF
)

// rasterScale returns the raster pixels per CSS px for a w×h px area.
func (p *Page) rasterScale(w, h float64) float64 {
	k := p.d.opts.RasterDPI / 96
	if px := w * h * k * k; px > maxRasterPixels {
		k *= math.Sqrt(maxRasterPixels / px)
	}
	return k
}

// raster draws draw onto a transparent canvas covering device rectangle
// bounds and paints the result (with st's alpha and blend mode). draw
// receives a canvas whose transform maps device px to its pixels; it must
// compose its own transforms on top of it.
func (p *Page) raster(s *stream, bounds geom.Rect, st *gfx.VectorState, draw func(c *gfx.Canvas)) {
	p.rasterK(s, bounds, st, 0, draw)
}

// rasterK is raster at k raster pixels per device px (0: RasterDPI).
func (p *Page) rasterK(s *stream, bounds geom.Rect, st *gfx.VectorState, k float64, draw func(c *gfx.Canvas)) {
	bounds = bounds.Intersect(geom.Rect{Max: geom.Pt(p.wPx, p.hPx)})
	if bounds.Empty() || !finiteRect(bounds) {
		return
	}
	// snap to whole device px so adjacent fallbacks meet exactly
	bounds = geom.Rect{Min: geom.Pt(math.Floor(bounds.Min.X), math.Floor(bounds.Min.Y)),
		Max: geom.Pt(math.Ceil(bounds.Max.X), math.Ceil(bounds.Max.Y))}
	if k <= 0 {
		k = p.rasterScale(bounds.W(), bounds.H())
	}
	w := int(math.Ceil(bounds.W() * k))
	h := int(math.Ceil(bounds.H() * k))
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxRasterPixels {
		return
	}
	if p.d.imageMem >= maxImageBytes || p.d.rasterPixels+int64(w)*int64(h) > maxDocRasterPixels {
		return
	}
	p.d.rasterPixels += int64(w) * int64(h)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := gfx.NewCanvas(img)
	c.SetTransform(geom.Scale(float64(w)/bounds.W(), float64(h)/bounds.H()).Mul(geom.Translate(-bounds.Min.X, -bounds.Min.Y)))
	func() {
		defer func() { recover() }()
		draw(c)
	}()
	img = c.Image()
	if transparent(img) {
		return
	}
	im := p.d.imageXObject(img, image.Rectangle{}, true)
	if im == 0 {
		return
	}
	s.buf = append(s.buf, "q\n"...)
	s.gstate(p.d, st.Alpha, 1, blendMode(st.Op), 0)
	s.drawXObject(im, geom.Matrix{A: bounds.W(), D: -bounds.H(), E: bounds.Min.X, F: bounds.Max.Y})
	s.buf = append(s.buf, "Q\n"...)
}

func transparent(img *image.RGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0 {
			return false
		}
	}
	return true
}

// shadow paints the shadow alone of the operation draw (which draws with
// st's shadow), rasterized: the shape is drawn far outside the raster
// and the shadow offset brings the shadow back, so only the shadow lands.
// The shape itself is then drawn as vectors by the caller.
// shapeBounds is the shape's device-space bounding box (empty: fall back
// to the clip bounds).
func (p *Page) shadow(s *stream, st *gfx.VectorState, shapeBounds geom.Rect, draw func(c *gfx.Canvas)) {
	sh := st.Shadow
	if !finite(sh.Blur) || !finite(sh.OffsetX) || !finite(sh.OffsetY) || math.Abs(sh.OffsetX) > 1e5 || math.Abs(sh.OffsetY) > 1e5 || sh.Blur > 1e4 {
		return
	}
	// the shadow can land anywhere the clip allows, restricted to the
	// shifted and blur-expanded shape bounds when known
	bounds := clipBounds(st.Clip, p).Intersect(geom.Rect{Max: geom.Pt(p.wPx, p.hPx)})
	if !shapeBounds.Empty() && finiteRect(shapeBounds) {
		pad := 3*math.Max(sh.Blur, 0) + 2
		sb := geom.Rect{
			Min: geom.Pt(shapeBounds.Min.X+sh.OffsetX-pad, shapeBounds.Min.Y+sh.OffsetY-pad),
			Max: geom.Pt(shapeBounds.Max.X+sh.OffsetX+pad, shapeBounds.Max.Y+sh.OffsetY+pad),
		}
		clipped := bounds.Intersect(sb)
		if clipped.Empty() {
			return // shadow falls completely off-page / outside clip
		}
		bounds = clipped
	}
	if bounds.Empty() {
		return
	}
	// shadows are blurry: a lower resolution is enough
	k := math.Min(p.rasterScale(bounds.W(), bounds.H()), 2)
	st2 := *st
	st2.Alpha = 1
	p.rasterK(s, bounds, &st2, k, func(c *gfx.Canvas) {
		base := c.Transform()
		right := bounds.Max.X
		if !shapeBounds.Empty() && finiteRect(shapeBounds) && shapeBounds.Max.X > right {
			right = shapeBounds.Max.X
		}
		shift := (right - bounds.Min.X) + 4*math.Max(sh.Blur, 0) + 1000 // device px
		c.SetTransform(base.Mul(geom.Translate(-shift, 0)).Mul(st.CTM))
		c.SetGlobalAlpha(st.Alpha)
		c.SetShadow(gfx.Shadow{OffsetX: (sh.OffsetX + shift) * base.A, OffsetY: sh.OffsetY * base.D, Blur: sh.Blur * base.A, Color: sh.Color})
		draw(c)
	})
}
