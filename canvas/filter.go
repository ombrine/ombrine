package canvas

import (
	"image"
	"image/color"
	"math"
	"strings"

	"browser/css"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/internal/geom"
)

// maxFilterMargin bounds how far filters may spread outside the canvas.
const maxFilterMargin = 256

// maxFilterSigma caps blur deviations (larger blurs cost memory proportional
// to the deviation squared in gfx/filter and are visually a uniform smear).
const maxFilterSigma = 100.0

// Filter returns the filter string as last successfully set ("none" by default).
func (c *Context2D) Filter() string { return c.st.filterStr }

// SetFilter parses a CSS <filter-value-list> or "none". Invalid strings are
// ignored. url() references are accepted but have no effect.
func (c *Context2D) SetFilter(s string) {
	t := strings.TrimSpace(s)
	if strings.EqualFold(t, "none") {
		c.st.filterStr, c.st.filters = s, nil
		return
	}
	cs, ok := computeDecls("filter", s, &c.st.font)
	if !ok || len(cs.Filter) == 0 {
		return
	}
	c.st.filterStr = s
	c.st.filters = append([]css.FilterFunc(nil), cs.Filter...)
}

// filterMargin returns how many pixels the filter chain can spread content.
func filterMargin(fs []css.FilterFunc) int {
	m := 0
	for _, f := range fs {
		switch f.Kind {
		case css.FilterBlur:
			m += filter.BlurMargin(math.Min(f.Amount, maxFilterSigma))
		case css.FilterDropShadow:
			m += filter.BlurMargin(math.Min(f.Shadow.Blur/2, maxFilterSigma)) + int(math.Min(math.Abs(f.Shadow.OffsetX)+math.Abs(f.Shadow.OffsetY), maxFilterMargin)) + 1
		}
	}
	if m > maxFilterMargin {
		m = maxFilterMargin
	}
	return m
}

// renderFiltered draws into an offscreen layer, applies the filter chain,
// then composites the result with shadow, alpha, operator and clip.
func (c *Context2D) renderFiltered(tr geom.Matrix, dev geom.Rect, devOK bool, draw func(g *gfx.Canvas)) {
	m := filterMargin(c.st.filters)
	cb := c.gc.ClipBounds()
	clip := image.Rect(int(math.Floor(cb.Min.X)), int(math.Floor(cb.Min.Y)), int(math.Ceil(cb.Max.X)), int(math.Ceil(cb.Max.Y)))
	area := clip.Inset(-m)
	if devOK {
		d := image.Rect(int(math.Floor(clampF(dev.Min.X))), int(math.Floor(clampF(dev.Min.Y))),
			int(math.Ceil(clampF(dev.Max.X))), int(math.Ceil(clampF(dev.Max.Y)))).Inset(-m - 2)
		area = area.Intersect(d)
	}
	if area.Empty() {
		if c.st.op.Unbounded() {
			area = image.Rect(clip.Min.X, clip.Min.Y, clip.Min.X+1, clip.Min.Y+1)
		} else {
			return
		}
	}
	if int64(area.Dx())*int64(area.Dy()) > int64(filter.MaxPixels) {
		area = area.Intersect(clip)
	}
	layer := image.NewRGBA(area)
	lg := gfx.NewCanvas(layer)
	lg.SetInterrupt(c.intr)
	c.syncGC(lg, tr, false)
	draw(lg)
	if lg.Interrupted() {
		return
	}
	img := applyFilters(layer, c.st.filters, c.interrupted)
	if img == nil || img.Rect.Empty() {
		return
	}
	c.syncGC(c.gc, geom.Identity, true)
	r := geom.Rect{Min: geom.Point{X: float64(img.Rect.Min.X), Y: float64(img.Rect.Min.Y)},
		Max: geom.Point{X: float64(img.Rect.Max.X), Y: float64(img.Rect.Max.Y)}}
	c.gc.DrawImageFilter(img, r, r, gfx.FilterNearest)
}

// stop is polled between filter primitives; when it reports true the chain
// is abandoned and nil returned.
func applyFilters(img *image.RGBA, fs []css.FilterFunc, stop func() bool) *image.RGBA {
	r := img.Rect
	for _, f := range fs {
		if stop() {
			return nil
		}
		switch f.Kind {
		case css.FilterBlur:
			if sd := math.Min(f.Amount, maxFilterSigma); sd > 0 {
				img = filter.GaussianBlur(img, r, sd, sd, filter.EdgeNone)
			}
		case css.FilterDropShadow:
			sc := f.Shadow.Color
			img = filter.DropShadow(img, r, f.Shadow.OffsetX, f.Shadow.OffsetY, math.Min(f.Shadow.Blur/2, maxFilterSigma),
				color.NRGBA{R: sc.R, G: sc.G, B: sc.B, A: sc.A})
		case css.FilterBrightness:
			img = filter.ColorMatrix(img, r, filter.Brightness(f.Amount))
		case css.FilterContrast:
			img = filter.ColorMatrix(img, r, filter.Contrast(f.Amount))
		case css.FilterGrayscale:
			img = filter.ColorMatrix(img, r, filter.Grayscale(math.Min(f.Amount, 1)))
		case css.FilterHueRotate:
			img = filter.ColorMatrix(img, r, filter.HueRotate(f.Amount))
		case css.FilterInvert:
			img = filter.ColorMatrix(img, r, filter.Invert(math.Min(f.Amount, 1)))
		case css.FilterOpacity:
			img = filter.ColorMatrix(img, r, filter.Opacity(math.Min(f.Amount, 1)))
		case css.FilterSaturate:
			img = filter.ColorMatrix(img, r, filter.Saturate(f.Amount))
		case css.FilterSepia:
			img = filter.ColorMatrix(img, r, filter.Sepia(math.Min(f.Amount, 1)))
		case css.FilterURL:
			// SVG filter references need a document; ignored.
		}
		if img == nil || img.Rect.Empty() {
			return nil
		}
	}
	return img
}
