package gfx

import "math"

// Raster size limits for bitmaps whose size a page controls (SVG images
// rasterized at their CSS size, masks, layers). A request beyond them is
// rendered scaled down (FitRaster) or skipped, never allocated as asked:
// CSS sizes and transforms can request rasters of billions of pixels, and
// width*height in int can wrap.
const (
	// MaxRasterSide bounds each side of such a raster, in pixels.
	MaxRasterSide = 1 << 14
	// MaxRasterPixels bounds its area: 16 Mpx, 64 MiB of RGBA.
	MaxRasterPixels = 16 << 20
)

// FitRaster returns the integer size of a raster of w×h device pixels
// (rounded up when it fits), scaled down uniformly (aspect ratio kept) so
// that no side exceeds maxSide and the area does not exceed maxPixels. The
// arithmetic is done in float64 before any conversion to int, so no
// product can wrap. ok is false when w or h is not a positive finite number or a
// limit is not positive. The result satisfies 1 <= iw, ih <= maxSide and
// iw*ih <= maxPixels (computed without overflow).
func FitRaster(w, h float64, maxSide, maxPixels int) (iw, ih int, ok bool) {
	if !(w > 0) || !(h > 0) || math.IsInf(w, 0) || math.IsInf(h, 0) || maxSide <= 0 || maxPixels <= 0 {
		return 0, 0, false
	}
	side, area := float64(maxSide), float64(maxPixels)
	k := 1.0
	if w > side {
		k = side / w
	}
	if h*k > side {
		k = side / h
	}
	// area: k <= sqrt(area/(w*h)), computed so that w*h cannot overflow
	if (w*k)*(h*k) > area {
		k = math.Min(k, math.Sqrt(area)/(math.Sqrt(w)*math.Sqrt(h)))
	}
	// round up an unscaled size; round a scaled one down (with a margin
	// for floating-point error, so 4096.0000001 stays 4096): it is already
	// at a limit
	fw, fh := math.Ceil(w), math.Ceil(h)
	if k < 1 {
		fw, fh = math.Floor(w*k+1e-6), math.Floor(h*k+1e-6)
	}
	// both are now in [0, maxSide] up to rounding: clamp before converting
	fw, fh = math.Min(math.Max(fw, 1), side), math.Min(math.Max(fh, 1), side)
	iw, ih = int(fw), int(fh)
	// rounding up may exceed the area by a row or column
	if iw > maxPixels/ih {
		if iw >= ih {
			iw = max(maxPixels/ih, 1)
		} else {
			ih = max(maxPixels/iw, 1)
		}
	}
	return iw, ih, true
}

// RasterFits reports whether a w×h raster is within maxSide per side and
// maxPixels in area, without computing w*h in a type that can wrap.
func RasterFits(w, h, maxSide, maxPixels int) bool {
	return w > 0 && h > 0 && w <= maxSide && h <= maxSide && w <= maxPixels/h
}

// RasterBytes returns the size in bytes of a w×h RGBA raster (4*w*h) as an
// int64, and false if w or h is negative or the product does not fit.
func RasterBytes(w, h int) (int64, bool) {
	if w < 0 || h < 0 {
		return 0, false
	}
	if w == 0 || h == 0 {
		return 0, true
	}
	if int64(w) > math.MaxInt64/4/int64(h) {
		return 0, false
	}
	return 4 * int64(w) * int64(h), true
}
