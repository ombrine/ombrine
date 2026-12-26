//go:build darwin && !ios

package darwin

import (
	"image"
	"sync"
	"unsafe"
)

// CoreGraphics bitmap formats used here: 32 bits per pixel, BGRA in
// memory (kCGBitmapByteOrder32Little), with alpha either ignored
// (kCGImageAlphaNoneSkipFirst) or premultiplied
// (kCGImageAlphaPremultipliedFirst). This is the window server's native
// format, so drawing needs no further conversion.
const (
	cgImageAlphaPremultipliedFirst = 2
	cgImageAlphaNoneSkipFirst      = 6
	cgBitmapByteOrder32Little      = 2 << 12

	bitmapInfoOpaque        = cgImageAlphaNoneSkipFirst | cgBitmapByteOrder32Little
	bitmapInfoPremultiplied = cgImageAlphaPremultipliedFirst | cgBitmapByteOrder32Little

	cgInterpolationNone      = 1
	cgBlendModeCopy          = 17
	cgRenderingIntentDefault = 0
)

var (
	csOnce sync.Once
	csRGB  uintptr
)

// colorSpace returns the (process-lifetime) sRGB color space; web
// content is sRGB, so the window server color-matches it to the display.
func colorSpace() uintptr {
	csOnce.Do(func() {
		if kCGColorSpaceSRGB != 0 {
			csRGB = cgColorSpaceCreateWithName(kCGColorSpaceSRGB)
		}
		if csRGB == 0 {
			csRGB = cgColorSpaceCreateDeviceRGB()
		}
	})
	return csRGB
}

// newCGImage creates a CGImage owning a copy of pix (BGRA, w×h, row
// stride bytes). The caller releases it with cgImageRelease.
func newCGImage(pix []byte, w, h, stride int, opaque bool) uintptr {
	if w <= 0 || h <= 0 || stride < 4*w || len(pix) < stride*(h-1)+4*w {
		return 0
	}
	n := 4 * w * h
	data := cfDataCreateMutable(0, n)
	if data == 0 {
		return 0
	}
	cfDataSetLength(data, n)
	p := cfDataGetMutableBytePtr(data)
	if p == nil {
		cfRelease(data)
		return 0
	}
	dst := unsafe.Slice((*byte)(p), n)
	for y := 0; y < h; y++ {
		copy(dst[y*4*w:(y+1)*4*w], pix[y*stride:y*stride+4*w])
	}
	return imageFromCFData(data, w, h, opaque)
}

// imageFromCFData wraps a CFData of tightly packed BGRA pixels in a
// CGImage and releases the caller's reference to data.
func imageFromCFData(data uintptr, w, h int, opaque bool) uintptr {
	provider := cgDataProviderCreateWithCFData(data)
	cfRelease(data)
	if provider == 0 {
		return 0
	}
	info := uint32(bitmapInfoPremultiplied)
	if opaque {
		info = bitmapInfoOpaque
	}
	img := cgImageCreate(uintptr(w), uintptr(h), 8, 32, uintptr(4*w), colorSpace(), info, provider, nil, false, cgRenderingIntentDefault)
	cgDataProviderRelease(provider)
	return img
}

// regionImage converts rectangle r of an RGBA store (stride 4*storeW)
// into an opaque BGRA CGImage of r's size (one pass, straight into the
// CFData buffer that backs the image).
func regionImage(store []byte, storeW int, r image.Rectangle) uintptr {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	n := 4 * w * h
	data := cfDataCreateMutable(0, n)
	if data == 0 {
		return 0
	}
	cfDataSetLength(data, n)
	p := cfDataGetMutableBytePtr(data)
	if p == nil {
		cfRelease(data)
		return 0
	}
	dst := unsafe.Slice((*byte)(p), n)
	off := 4 * (r.Min.Y*storeW + r.Min.X)
	if off < 0 || off > len(store) {
		cfRelease(data)
		return 0
	}
	SwizzleToBGRA(dst, 4*w, store[off:], 4*storeW, w, h, true)
	return imageFromCFData(data, w, h, true)
}

// drawStore draws the dirty part of the window's backing store into the
// view's current CGContext (main thread, from drawRect:). dirtyPt is
// AppKit's dirty rectangle in (flipped) view points.
func (w *Window) drawStore(ctx uintptr, dirtyPt nsRect) {
	if ctx == 0 {
		return
	}
	w.mu.Lock()
	scale := w.scale
	bounds := image.Rect(0, 0, w.pxW, w.pxH)
	r := PointsToPx(Rect{dirtyPt.X, dirtyPt.Y, dirtyPt.W, dirtyPt.H}, scale, bounds)
	var img uintptr
	if !r.Empty() && w.store != nil {
		img = regionImage(w.store, w.pxW, r)
	}
	w.mu.Unlock()

	cgContextSaveGState(ctx)
	defer cgContextRestoreGState(ctx)
	full := PointsToPx(Rect{dirtyPt.X, dirtyPt.Y, dirtyPt.W, dirtyPt.H}, scale, image.Rect(-1<<20, -1<<20, 1<<20, 1<<20))
	if img == 0 || r != full {
		// Area not covered by the store (window grew, frame pending):
		// paint it white rather than leaving garbage (the view is opaque).
		cgContextSetRGBFillColor(ctx, 1, 1, 1, 1)
		cgContextFillRect(ctx, dirtyPt)
	}
	if img == 0 {
		return
	}
	defer cgImageRelease(img)
	dst := PxToPoints(r, scale)
	cgContextSetInterpolationQuality(ctx, cgInterpolationNone)
	cgContextSetBlendMode(ctx, cgBlendModeCopy)
	// The view is flipped (y down) but CGContextDrawImage draws images
	// bottom-up in user space: flip around the destination rectangle.
	cgContextTranslateCTM(ctx, 0, dst.Y+dst.H)
	cgContextScaleCTM(ctx, 1, -1)
	cgContextDrawImage(ctx, nsRect{dst.X, 0, dst.W, dst.H}, img)
}
