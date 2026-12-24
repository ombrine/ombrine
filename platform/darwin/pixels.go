package darwin

// Pure-Go pixel conversion and coordinate helpers (no build tag).

import (
	"image"
	"image/draw"
	"math"

	"browser/platform/internal/pixconv"
	"browser/platform/internal/ptypes"
)

// SwizzleToBGRA converts a w×h block of RGBA pixels (src, row stride
// srcStride bytes; Go's image.RGBA layout, already alpha-premultiplied)
// into dst in BGRA byte order (row stride dstStride), which is
// CoreGraphics' native 32-bit little-endian format:
// kCGBitmapByteOrder32Little with kCGImageAlphaNoneSkipFirst (opaque) or
// kCGImageAlphaPremultipliedFirst.
//
// When opaque is true the alpha byte is forced to 255 (windows treat the
// back buffer as opaque, see ptypes.Window.Present); otherwise it is
// copied, and since image.RGBA is premultiplied the result is valid
// premultiplied BGRA. Rows or pixels that do not fit in either buffer
// are skipped, so the function never panics on inconsistent sizes.
func SwizzleToBGRA(dst []byte, dstStride int, src []byte, srcStride, w, h int, opaque bool) {
	if w <= 0 || h <= 0 || dstStride < 4*w || srcStride < 4*w {
		return
	}
	for y := 0; y < h; y++ {
		so, do := y*srcStride, y*dstStride
		if so+4*w > len(src) || do+4*w > len(dst) {
			return
		}
		s := src[so : so+4*w : so+4*w]
		d := dst[do : do+4*w : do+4*w]
		if opaque {
			pixconv.RGBAToBGRX(d, s)
		} else {
			for i := 0; i+3 < len(s); i += 4 {
				d[i], d[i+1], d[i+2], d[i+3] = s[i+2], s[i+1], s[i], s[i+3]
			}
		}
	}
}

// maxIconSize bounds the window/application icon dimensions.
const maxIconSize = 1024

// PremultipliedBGRA converts any image to premultiplied BGRA bytes (row
// stride 4*w), scaling nothing but clamping the size to maxIconSize
// (larger images are cropped). Returns nil for empty images.
func PremultipliedBGRA(img image.Image) (pix []byte, w, h int) {
	if img == nil {
		return nil, 0, 0
	}
	b := img.Bounds()
	w, h = min(b.Dx(), maxIconSize), min(b.Dy(), maxIconSize)
	if w <= 0 || h <= 0 {
		return nil, 0, 0
	}
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	// draw.Src into image.RGBA premultiplies NRGBA/other color models.
	draw.Draw(rgba, rgba.Rect, img, b.Min, draw.Src)
	pix = make([]byte, 4*w*h)
	SwizzleToBGRA(pix, 4*w, rgba.Pix, rgba.Stride, w, h, false)
	return pix, w, h
}

// CopyRGBA copies rectangle r of src into dst (both image.RGBA layouts
// with the given strides, both with origin (0,0) at Pix[0]); r must
// already be clipped to both images. Used by Present to fill the
// window's backing store.
func CopyRGBA(dst []byte, dstStride int, src []byte, srcStride int, srcOff int, r image.Rectangle) {
	if r.Empty() {
		return
	}
	n := 4 * r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		so := srcOff + (y-r.Min.Y)*srcStride
		do := y*dstStride + 4*r.Min.X
		if so < 0 || so+n > len(src) || do < 0 || do+n > len(dst) {
			return
		}
		copy(dst[do:do+n], src[so:so+n])
	}
}

// Rect is a rectangle in points (AppKit view coordinates, flipped so
// that y grows downwards).
type Rect struct{ X, Y, W, H float64 }

// PxToPoints converts a device-pixel rectangle to view points.
func PxToPoints(r image.Rectangle, scale float64) Rect {
	if scale <= 0 {
		scale = 1
	}
	return Rect{float64(r.Min.X) / scale, float64(r.Min.Y) / scale,
		float64(r.Dx()) / scale, float64(r.Dy()) / scale}
}

// PointsToPx converts a rectangle in view points to the smallest
// device-pixel rectangle covering it, clipped to bounds.
func PointsToPx(r Rect, scale float64, bounds image.Rectangle) image.Rectangle {
	if scale <= 0 {
		scale = 1
	}
	if !finite(r.X) || !finite(r.Y) || !finite(r.W) || !finite(r.H) {
		return image.Rectangle{}
	}
	x0 := clampInt(math.Floor(r.X*scale + 1e-6))
	y0 := clampInt(math.Floor(r.Y*scale + 1e-6))
	x1 := clampInt(math.Ceil((r.X+r.W)*scale - 1e-6))
	y1 := clampInt(math.Ceil((r.Y+r.H)*scale - 1e-6))
	return image.Rect(x0, y0, x1, y1).Intersect(bounds)
}

// PointToPx converts a point in view points to device pixels.
func PointToPx(x, y, scale float64) (int, int) {
	if scale <= 0 {
		scale = 1
	}
	if !finite(x) || !finite(y) {
		return 0, 0
	}
	return clampInt(math.Floor(x * scale)), clampInt(math.Floor(y * scale))
}

// PixelSize converts a view size in points to device pixels (rounded,
// at least 1, at most maxDim).
func PixelSize(w, h, scale float64) (int, int) {
	if scale <= 0 || !finite(scale) {
		scale = 1
	}
	conv := func(v float64) int {
		if !finite(v) {
			return 1
		}
		p := int(math.Round(v * scale))
		return max(1, min(p, maxDim))
	}
	return conv(w), conv(h)
}

// maxDim bounds window dimensions in pixels (and in points for Open).
const maxDim = 16384

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func clampInt(f float64) int {
	const lim = 1 << 30
	if f > lim {
		return lim
	}
	if f < -lim {
		return -lim
	}
	return int(f)
}

// ScreenFromCocoa converts Cocoa screen geometry (points, origin at the
// bottom left of the primary screen, y up) to a ptypes.ScreenInfo in
// device pixels with the origin at the top left of the primary screen:
// frame and visible are the window's NSScreen frame and visibleFrame
// (without the menu bar and the Dock), win the window frame (empty:
// unknown), primaryH the primary screen's height and scale the window's
// backing scale factor.
func ScreenFromCocoa(primaryH float64, frame, visible, win Rect, scale float64) (ptypes.ScreenInfo, bool) {
	if !(scale > 0 && scale <= 16) {
		scale = 1
	}
	ok := func(r Rect) bool {
		return r.W > 0 && r.H > 0 && r.W < 1<<20 && r.H < 1<<20 &&
			math.Abs(r.X) < 1<<20 && math.Abs(r.Y) < 1<<20
	}
	if !ok(frame) || !(primaryH > 0 && primaryH < 1<<20) {
		return ptypes.ScreenInfo{}, false
	}
	px := func(r Rect) image.Rectangle {
		top := primaryH - (r.Y + r.H)
		return image.Rect(int(math.Round(r.X*scale)), int(math.Round(top*scale)),
			int(math.Round((r.X+r.W)*scale)), int(math.Round((top+r.H)*scale)))
	}
	si := ptypes.ScreenInfo{Monitor: px(frame), Work: px(frame)}
	if ok(visible) {
		if wk := px(visible).Intersect(si.Monitor); !wk.Empty() {
			si.Work = wk
		}
	}
	if ok(win) {
		si.Frame = px(win)
	}
	return si, true
}
