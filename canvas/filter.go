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

// filterTempPixels estimates the peak temporary RGBA-equivalent pixels
// needed by renderFiltered for area and fs (the drawn layer plus the
// largest primitive's output and working buffers).
func filterTempPixels(area image.Rectangle, fs []css.FilterFunc) int64 {
	areaPx := rectPixels(area)
	peak := areaPx
	for _, f := range fs {
		var need int64
		switch f.Kind {
		case css.FilterURL:
			need = areaPx
		case css.FilterBlur:
			sd := math.Min(f.Amount, maxFilterSigma)
			need = 2 * areaPx // input + output
			if sd > 0 && sd < 32 {
				my := int64(filter.BlurMargin(sd))
				w := int64(area.Dx())
				ph := int64(area.Dy()) + 2*my
				if w*4*ph <= int64(filter.MaxPixels) {
					// gaussianBlur allocates two uint16 buffers of (w*4)*ph
					need += 4 * w * ph
				}
			} else if sd >= 32 {
				// blurDown reduces by a power of two >= 2 per axis
				fac := 2
				for sd/float64(2*fac) >= 8 && fac < 64 {
					fac *= 2
				}
				dw := (int64(area.Dx()) + int64(fac) - 1) / int64(fac)
				dh := (int64(area.Dy()) + int64(fac) - 1) / int64(fac)
				smallPx := dw * dh
				my := int64(filter.BlurMargin(sd / float64(fac)))
				need = max(2*areaPx+smallPx, areaPx+2*smallPx+4*dw*(dh+2*my))
			}
		case css.FilterDropShadow:
			sd := math.Min(f.Shadow.Blur/2, maxFilterSigma)
			m := int64(filter.BlurMargin(sd))
			aw := int64(area.Dx()) + 2*m
			ah := int64(area.Dy()) + 2*m
			need = 2 * areaPx // input + output
			if aw > 0 && ah > 0 && aw*ah <= int64(filter.MaxPixels) {
				// alpha mask (1B/px) + BlurAlpha buf+tmp (4B/px)
				need += (aw*ah*5 + 3) / 4
			}
		default:
			// ColorMatrix: input + output
			need = 2 * areaPx
		}
		if need > peak {
			peak = need
		}
	}
	return peak
}

// renderFiltered draws into an offscreen layer, applies the filter chain,
// then composites the result with shadow, alpha, operator and clip.
// Reports whether anything was composited onto the canvas.
func (c *Context2D) renderFiltered(tr geom.Matrix, dev geom.Rect, devOK bool, draw func(g *gfx.Canvas)) bool {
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
			return false
		}
	}
	if rectPixels(area) > int64(filter.MaxPixels) {
		area = area.Intersect(clip)
	}
	areaPx := rectPixels(area)
	if areaPx <= 0 || areaPx > int64(filter.MaxPixels) {
		return false
	}
	need := filterTempPixels(area, c.st.filters)
	if c.shadowActive() {
		imgRect := geom.Rect{
			Min: geom.Point{X: float64(area.Min.X), Y: float64(area.Min.Y)},
			Max: geom.Point{X: float64(area.Max.X), Y: float64(area.Max.Y)},
		}
		if sn := c.shadowTempPixels(imgRect, true); areaPx+sn > need {
			need = areaPx + sn
		}
	}
	release, ok := c.reserveTemp(need)
	if !ok {
		return false
	}
	if release != nil {
		defer release()
	}
	layer := image.NewRGBA(area)
	lg := gfx.NewCanvas(layer)
	lg.SetInterrupt(c.intr)
	c.syncGC(lg, tr, false)
	draw(lg)
	if lg.Interrupted() {
		return false
	}
	img := applyFilters(layer, c.st.filters, c.interrupted)
	if img == nil || img.Rect.Empty() {
		return false
	}
	c.syncGC(c.gc, geom.Identity, true)
	r := geom.Rect{Min: geom.Point{X: float64(img.Rect.Min.X), Y: float64(img.Rect.Min.Y)},
		Max: geom.Point{X: float64(img.Rect.Max.X), Y: float64(img.Rect.Max.Y)}}
	c.gc.DrawImageFilter(img, r, r, gfx.FilterNearest)
	return true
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
