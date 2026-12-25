package canvas

import (
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
)

// ImageData is the WHATWG ImageData: non-premultiplied RGBA bytes (the
// Uint8ClampedArray), row-major, 4 bytes per pixel.
type ImageData struct {
	Width, Height int
	Data          []uint8
	ColorSpace    string // "srgb" or "display-p3"
}

func imageDataSizeOK(w, h int) bool {
	return w > 0 && h > 0 && int64(w)*int64(h) <= MaxPixels && int64(w)*int64(h)*4 <= math.MaxInt32*2
}

// NewImageData implements new ImageData(sw, sh): zero dimensions raise
// IndexSizeError, sizes beyond the limits RangeError.
func NewImageData(sw, sh int) (*ImageData, error) {
	if sw == 0 || sh == 0 {
		return nil, newErr(ErrIndexSize, "zero dimension")
	}
	if sw < 0 || sh < 0 {
		return nil, newErr(ErrIndexSize, "negative dimension")
	}
	if !imageDataSizeOK(sw, sh) {
		return nil, newErr(ErrRange, "ImageData too large")
	}
	return &ImageData{Width: sw, Height: sh, Data: make([]uint8, 4*sw*sh), ColorSpace: "srgb"}, nil
}

// NewImageDataFromBytes implements new ImageData(data, sw[, sh]) (sh ≤ 0
// means "derive from the length"). data is used without copying.
func NewImageDataFromBytes(data []uint8, sw, sh int) (*ImageData, error) {
	n := len(data)
	if n == 0 || n%4 != 0 {
		return nil, newErr(ErrInvalidState, "data length is not a non-zero multiple of 4")
	}
	if sw <= 0 {
		return nil, newErr(ErrIndexSize, "zero width")
	}
	px := n / 4
	if px%sw != 0 {
		return nil, newErr(ErrIndexSize, "data length is not a multiple of width")
	}
	h := px / sw
	if sh > 0 && sh != h {
		return nil, newErr(ErrIndexSize, "height does not match data length")
	}
	return &ImageData{Width: sw, Height: h, Data: data, ColorSpace: "srgb"}, nil
}

// CreateImageData implements createImageData(sw, sh): magnitudes are used;
// zero raises IndexSizeError.
func (c *Context2D) CreateImageData(sw, sh int) (*ImageData, error) {
	if sw == 0 || sh == 0 {
		return nil, newErr(ErrIndexSize, "zero dimension")
	}
	if sw < 0 {
		sw = -sw
	}
	if sh < 0 {
		sh = -sh
	}
	if sw < 0 || sh < 0 { // MinInt
		return nil, newErr(ErrRange, "ImageData too large")
	}
	return NewImageData(sw, sh)
}

// CreateImageDataFrom implements createImageData(imagedata): same size,
// transparent black.
func (c *Context2D) CreateImageDataFrom(src *ImageData) (*ImageData, error) {
	if src == nil {
		return nil, newErr(ErrType, "no ImageData")
	}
	return NewImageData(src.Width, src.Height)
}

// unpremul converts one premultiplied pixel to straight alpha with rounding.
func unpremul(r, g, b, a uint8) (uint8, uint8, uint8) {
	if a == 255 {
		return r, g, b
	}
	if a == 0 {
		return 0, 0, 0
	}
	A := uint32(a)
	f := func(v uint8) uint8 {
		x := (uint32(v)*255 + A/2) / A
		if x > 255 {
			x = 255
		}
		return uint8(x)
	}
	return f(r), f(g), f(b)
}

// premulByte returns round(v*a/255).
func premulByte(v, a uint8) uint8 {
	t := uint32(v)*uint32(a) + 128
	return uint8((t + t>>8) >> 8)
}

// GetImageData implements getImageData(sx, sy, sw, sh). Zero sw/sh raise
// IndexSizeError; negative sizes extend left/up; pixels outside the bitmap
// are transparent black. A tainted canvas raises SecurityError.
func (c *Context2D) GetImageData(sx, sy, sw, sh int) (*ImageData, error) {
	if sw == 0 || sh == 0 {
		return nil, newErr(ErrIndexSize, "zero dimension")
	}
	if c.tainted {
		return nil, newErr(ErrSecurity, "canvas is tainted")
	}
	x0, y0 := int64(sx), int64(sy)
	w, h := int64(sw), int64(sh)
	if w == math.MinInt64 || h == math.MinInt64 {
		return nil, newErr(ErrRange, "ImageData too large")
	}
	if w < 0 {
		x0 += w
		w = -w
	}
	if h < 0 {
		y0 += h
		h = -h
	}
	if w > math.MaxInt32 || h > math.MaxInt32 || w*h > MaxPixels {
		return nil, newErr(ErrRange, "ImageData too large")
	}
	id, err := NewImageData(int(w), int(h))
	if err != nil {
		return nil, err
	}
	b := c.img.Rect
	// intersection in int64 to avoid overflow
	ix0, iy0 := max(x0, int64(b.Min.X)), max(y0, int64(b.Min.Y))
	ix1, iy1 := min(x0+w, int64(b.Max.X)), min(y0+h, int64(b.Max.Y))
	if ix1 <= ix0 {
		return id, nil
	}
	for y := iy0; y < iy1; y++ {
		if (y-iy0)&63 == 63 && c.interrupted() {
			return id, nil // the binding throws the termination instead
		}
		so := c.img.PixOffset(int(ix0), int(y))
		do := int((y-y0)*w+(ix0-x0)) * 4
		src := c.img.Pix[so : so+int(ix1-ix0)*4]
		dst := id.Data[do : do+int(ix1-ix0)*4]
		for i := 0; i < len(src); i += 4 {
			a := src[i+3]
			dst[i], dst[i+1], dst[i+2] = unpremul(src[i], src[i+1], src[i+2], a)
			dst[i+3] = a
		}
	}
	return id, nil
}

// PutImageData implements putImageData(imagedata, dx, dy): pixels replace
// the bitmap directly (no compositing, alpha, shadow, clip or transform).
func (c *Context2D) PutImageData(id *ImageData, dx, dy int) error {
	if id == nil {
		return newErr(ErrType, "no ImageData")
	}
	return c.PutImageDataDirty(id, dx, dy, 0, 0, id.Width, id.Height)
}

// PutImageDataDirty implements the 7-argument putImageData with the
// dirty-rectangle normalization of the spec.
func (c *Context2D) PutImageDataDirty(id *ImageData, dx, dy, dirtyX, dirtyY, dirtyW, dirtyH int) error {
	if id == nil {
		return newErr(ErrType, "no ImageData")
	}
	if id.Width <= 0 || id.Height <= 0 || id.Width > math.MaxInt32 || id.Height > math.MaxInt32 ||
		int64(len(id.Data)) < 4*int64(id.Width)*int64(id.Height) {
		return newErr(ErrInvalidState, "detached or malformed ImageData")
	}
	X, Y, W, H := int64(dirtyX), int64(dirtyY), int64(dirtyW), int64(dirtyH)
	iw, ih := int64(id.Width), int64(id.Height)
	if W < 0 {
		if W == math.MinInt64 || X < math.MinInt64-W {
			return nil
		}
		X += W
		W = -W
	}
	if H < 0 {
		if H == math.MinInt64 || Y < math.MinInt64-H {
			return nil
		}
		Y += H
		H = -H
	}
	if X < 0 {
		if W <= -X {
			return nil
		}
		W += X
		X = 0
	}
	if Y < 0 {
		if H <= -Y {
			return nil
		}
		H += Y
		Y = 0
	}
	if X >= iw || Y >= ih || W <= 0 || H <= 0 {
		return nil
	}
	if W > iw-X {
		W = iw - X
	}
	if H > ih-Y {
		H = ih - Y
	}
	b := c.img.Rect
	DX, DY := int64(dx), int64(dy)
	// Avoid overflow in DX+X / DX+X+W: X, W are in [0, iw] (<= MaxInt32).
	if DX > int64(b.Max.X) || DY > int64(b.Max.Y) || DX < int64(b.Min.X)-iw || DY < int64(b.Min.Y)-ih {
		return nil
	}
	// destination rectangle (dx+X .. dx+X+W) clipped to the bitmap
	x0, y0 := max(DX+X, int64(b.Min.X)), max(DY+Y, int64(b.Min.Y))
	x1, y1 := min(DX+X+W, int64(b.Max.X)), min(DY+Y+H, int64(b.Max.Y))
	if x1 <= x0 || y1 <= y0 {
		return nil
	}
	opaque := !c.opts.Alpha
	for y := y0; y < y1; y++ {
		if (y-y0)&63 == 63 && c.interrupted() {
			return nil
		}
		so := int(((y-DY)*int64(id.Width) + (x0 - DX)) * 4)
		n := int(x1-x0) * 4
		src := id.Data[so : so+n]
		do := c.img.PixOffset(int(x0), int(y))
		dst := c.img.Pix[do : do+n]
		for i := 0; i < n; i += 4 {
			a := src[i+3]
			if opaque {
				a = 255
			}
			if a == 255 {
				dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i], src[i+1], src[i+2], 255
			} else {
				dst[i] = premulByte(src[i], a)
				dst[i+1] = premulByte(src[i+1], a)
				dst[i+2] = premulByte(src[i+2], a)
				dst[i+3] = a
			}
		}
	}
	return nil
}

// ---- drawImage ----

// DrawImageAt implements drawImage(image, dx, dy).
func (c *Context2D) DrawImageAt(src image.Image, dx, dy float64) error {
	if src == nil {
		return newErr(ErrType, "no image")
	}
	b := src.Bounds()
	w, h := float64(b.Dx()), float64(b.Dy())
	return c.DrawImage(src, 0, 0, w, h, dx, dy, w, h)
}

// DrawImageScaled implements drawImage(image, dx, dy, dw, dh).
func (c *Context2D) DrawImageScaled(src image.Image, dx, dy, dw, dh float64) error {
	if src == nil {
		return newErr(ErrType, "no image")
	}
	b := src.Bounds()
	return c.DrawImage(src, 0, 0, float64(b.Dx()), float64(b.Dy()), dx, dy, dw, dh)
}

// DrawImage implements drawImage(image, sx, sy, sw, sh, dx, dy, dw, dh).
// Source coordinates are relative to the image's bounds origin. Negative
// widths/heights normalize the rectangles (no mirroring); the source
// rectangle is clipped to the image and the destination proportionally.
// An image with no pixels raises InvalidStateError (a 0×0 canvas source).
func (c *Context2D) DrawImage(src image.Image, sx, sy, sw, sh, dx, dy, dw, dh float64) error {
	if src == nil {
		return newErr(ErrType, "no image")
	}
	if !allFinite(sx, sy, sw, sh, dx, dy, dw, dh) {
		return nil
	}
	ib := src.Bounds()
	if ib.Empty() {
		return newErr(ErrInvalidState, "image has no pixels")
	}
	if sw == 0 || sh == 0 || dw == 0 || dh == 0 {
		return nil
	}
	sr := normRect(sx, sy, sw, sh)
	dr := normRect(dx, dy, dw, dh)
	// Clip the source rectangle to the image, the destination in proportion.
	imgR := geom.Rect{Max: geom.Point{X: float64(ib.Dx()), Y: float64(ib.Dy())}}
	vis := sr.Intersect(imgR)
	if vis.Empty() {
		return nil
	}
	kx, ky := dr.W()/sr.W(), dr.H()/sr.H()
	dvis := geom.Rect{
		Min: geom.Point{X: dr.Min.X + (vis.Min.X-sr.Min.X)*kx, Y: dr.Min.Y + (vis.Min.Y-sr.Min.Y)*ky},
		Max: geom.Point{X: dr.Min.X + (vis.Max.X-sr.Min.X)*kx, Y: dr.Min.Y + (vis.Max.Y-sr.Min.Y)*ky},
	}
	if c.img.Rect.Empty() || int64(ib.Dx())*int64(ib.Dy()) > MaxPixels {
		return nil
	}
	img := gfx.ToRGBA(src)
	if img == c.img {
		release, ok := c.reserveTemp(rectPixels(c.img.Rect))
		if !ok {
			return nil
		}
		if release != nil {
			defer release()
		}
		img = snapshotRGBA(c.img) // drawing the canvas onto itself
	} else if ib.Min != (image.Point{}) {
		img = &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect.Sub(ib.Min)}
	}
	f := c.sampleFilter()
	c.render(c.st.ctm, c.st.ctm.TransformRect(dvis), true, func(g *gfx.Canvas) {
		g.DrawImageFilter(img, vis, dvis, f)
	})
	return nil
}
