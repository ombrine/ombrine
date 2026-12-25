package webcodecs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"sync/atomic"

	"browser/media"
	"browser/media/codec/video"
)

// Frame size limits: a side may reach 16384 pixels (Chromium's
// media::limits::kMaxDimension) and the area that of an 8K picture.
const (
	MaxFrameSide   = 16384
	MaxFramePixels = media.MaxVideoPixels
)

// ErrType marks invalid arguments (the bindings throw a TypeError);
// ErrRange a RangeError; other errors map to DOMExceptions by the
// caller.
var (
	ErrType  = errors.New("webcodecs: type error")
	ErrRange = errors.New("webcodecs: range error")
)

func typeErrf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrType, fmt.Sprintf(format, args...))
}

// Frame is the media resource of a VideoFrame: pixels at the coded size,
// immutable once built and shared by every clone (reference counted).
// Exactly one storage is used, chosen by Format:
//
//   - I4xx formats: YUV (video.Frame, the decoders' frame type; Width and
//     Height are the coded size) plus A/A16 for the alpha formats;
//   - NV12: Y and UV (interleaved U, V pairs);
//   - RGB formats: Pix, 4 bytes a pixel in the format's byte order.
//
// High bit depth samples are stored as uint16 values (YUV.Y16...,
// A16); copyTo writes them little-endian as the specification says.
type Frame struct {
	Format                  PixelFormat
	CodedWidth, CodedHeight int

	YUV     *video.Frame
	A       []byte
	A16     []uint16
	AStride int // in samples

	Y, UV             []byte
	YStride, UVStride int

	Pix       []byte
	PixStride int

	Color ColorSpace

	refs   atomic.Int32
	onFree func() // budget release, then the decoder's Release
	rgba   atomic.Pointer[image.NRGBA]
}

// Bytes is the memory the frame's planes hold (for budgets).
func (f *Frame) Bytes() int64 {
	n := int64(len(f.A)) + 2*int64(len(f.A16)) + int64(len(f.Y)) + int64(len(f.UV)) + int64(len(f.Pix))
	if f.YUV != nil {
		n += int64(f.YUV.Bytes())
	}
	return n
}

// Ref adds a reference (a clone, a transfer, an encoder input).
func (f *Frame) Ref() *Frame {
	f.refs.Add(1)
	return f
}

// Unref drops a reference; the last one releases the planes (decoder
// pools) and the budget charge. A new frame holds one reference.
func (f *Frame) Unref() {
	if f.refs.Add(-1) > 0 {
		return
	}
	if fn := f.onFree; fn != nil {
		f.onFree = nil
		fn()
	}
	if f.YUV != nil {
		f.YUV.Release()
	}
}

// SetOnFree installs the function run when the last reference goes
// (before the decoder's planes are released). The frame must not be
// shared yet.
func (f *Frame) SetOnFree(fn func()) { f.onFree = fn }

// checkSize validates a coded size.
func checkSize(w, h int) error {
	if w <= 0 || h <= 0 {
		return typeErrf("Invalid coded size %dx%d.", w, h)
	}
	if w > MaxFrameSide || h > MaxFrameSide || int64(w)*int64(h) > MaxFramePixels {
		return typeErrf("Coded size %dx%d exceeds the implementation limit.", w, h)
	}
	return nil
}

// Rect is a DOMRectInit with integer members.
type Rect struct{ X, Y, W, H int }

// Image returns r as an image.Rectangle.
func (r Rect) Image() image.Rectangle { return image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H) }

// PlaneLayout is a WebCodecs PlaneLayout.
type PlaneLayout struct{ Offset, Stride int }

// computedPlane is the spec's "computed plane layout".
type computedPlane struct {
	destOffset, destStride            int
	sourceTop, sourceHeight           int
	sourceLeftBytes, sourceWidthBytes int
}

// VerifyRectAlignment is the spec's "Verify Rect Offset Alignment":
// every plane's subsampling divides the rect's offsets.
func VerifyRectAlignment(f PixelFormat, r Rect) bool {
	for p := 0; p < f.Planes(); p++ {
		sx, sy := f.SubSampling(p)
		if r.X%sx != 0 || r.Y%sy != 0 {
			return false
		}
	}
	return true
}

// ParseRect is "Parse Visible Rect": override (when non-nil) replaces def
// after the bounds and alignment checks.
func ParseRect(def Rect, override *Rect, codedW, codedH int, f PixelFormat) (Rect, error) {
	r := def
	if override != nil {
		o := *override
		if o.W <= 0 || o.H <= 0 {
			return Rect{}, typeErrf("Invalid rect: width and height must be positive.")
		}
		if o.X < 0 || o.Y < 0 || o.X+o.W > codedW || o.Y+o.H > codedH {
			return Rect{}, typeErrf("Invalid rect: it exceeds the coded size %dx%d.", codedW, codedH)
		}
		r = o
	}
	if !VerifyRectAlignment(f, r) {
		return Rect{}, typeErrf("Invalid rect: the offset is not aligned to the chroma subsampling of %s.", f)
	}
	return r, nil
}

// computeLayout is "Compute Layout and Allocation Size".
func computeLayout(r Rect, f PixelFormat, layout []PlaneLayout) ([]computedPlane, int, error) {
	n := f.Planes()
	if layout != nil && len(layout) != n {
		return nil, 0, typeErrf("Invalid layout: expected %d planes, got %d.", n, len(layout))
	}
	out := make([]computedPlane, n)
	ends := make([]int64, n)
	minSize := int64(0)
	for p := 0; p < n; p++ {
		sb := f.SampleBytes(p)
		sx, sy := f.SubSampling(p)
		c := computedPlane{
			sourceTop:        r.Y / sy,
			sourceHeight:     (r.H + sy - 1) / sy,
			sourceLeftBytes:  r.X / sx * sb,
			sourceWidthBytes: (r.W + sx - 1) / sx * sb,
		}
		if layout != nil {
			if layout[p].Offset < 0 {
				return nil, 0, typeErrf("Invalid layout: plane %d offset %d is negative.", p, layout[p].Offset)
			}
			if layout[p].Stride < c.sourceWidthBytes {
				return nil, 0, typeErrf("Invalid layout: plane %d stride %d is below the minimum %d.", p, layout[p].Stride, c.sourceWidthBytes)
			}
			c.destOffset, c.destStride = layout[p].Offset, layout[p].Stride
		} else {
			c.destOffset, c.destStride = int(minSize), c.sourceWidthBytes
		}
		size := int64(c.destStride) * int64(c.sourceHeight)
		end := size + int64(c.destOffset)
		if size > 1<<32-1 || end > 1<<32-1 {
			return nil, 0, typeErrf("Invalid layout: plane %d does not fit in 32 bits.", p)
		}
		ends[p] = end
		minSize = max(minSize, end)
		for e := 0; e < p; e++ {
			if end <= int64(out[e].destOffset) || ends[e] <= int64(c.destOffset) {
				continue
			}
			return nil, 0, typeErrf("Invalid layout: planes %d and %d overlap.", e, p)
		}
		out[p] = c
	}
	return out, int(minSize), nil
}

// AllocationSize returns the bytes copyTo needs for rect (in coded
// coordinates, already parsed) in format f with layout (nil: tight).
func AllocationSize(r Rect, f PixelFormat, layout []PlaneLayout) (int, error) {
	_, n, err := computeLayout(r, f, layout)
	return n, err
}

// BufferInit describes a VideoFrame built from a buffer.
type BufferInit struct {
	Format                  PixelFormat
	CodedWidth, CodedHeight int
	Layout                  []PlaneLayout // nil: tight planes
	Visible                 *Rect         // nil: the coded rect
}

// NewFrameFromBuffer copies the visible rect of data (laid out as init
// says over the coded size) into a new frame of that size, as Chromium
// does. It returns the frame's visible rect (its whole size). Errors
// wrap ErrType.
func NewFrameFromBuffer(data []byte, init BufferInit) (*Frame, Rect, error) {
	f := init.Format
	if f == FormatNone || f >= formatCount {
		return nil, Rect{}, typeErrf("Invalid format.")
	}
	if err := checkSize(init.CodedWidth, init.CodedHeight); err != nil {
		return nil, Rect{}, err
	}
	coded := Rect{0, 0, init.CodedWidth, init.CodedHeight}
	vis, err := ParseRect(coded, init.Visible, init.CodedWidth, init.CodedHeight, f)
	if err != nil {
		return nil, Rect{}, err
	}
	planes, size, err := computeLayout(coded, f, init.Layout)
	if err != nil {
		return nil, Rect{}, err
	}
	if len(data) < size {
		return nil, Rect{}, typeErrf("data is not large enough: %d bytes, %d needed.", len(data), size)
	}
	// the frame holds the visible rect only (Chromium crops buffer frames:
	// codedWidth/Height become the visible size)
	fr := allocFrame(f, vis.W, vis.H)
	for p, c := range planes {
		sx, sy := f.SubSampling(p)
		sb := f.SampleBytes(p)
		top, left := vis.Y/sy, (vis.X/sx)*sb
		rows, wb := (vis.H+sy-1)/sy, ((vis.W+sx-1)/sx)*sb
		for y := 0; y < rows && top+y < c.sourceHeight; y++ {
			off := c.destOffset + (top+y)*c.destStride + left
			if off+wb > len(data) {
				break
			}
			fr.writeRow(p, y, 0, data[off:off+wb])
		}
	}
	vis = Rect{W: vis.W, H: vis.H}
	if f.IsRGB() {
		fr.Color = SRGBColorSpace
	} else {
		fr.Color = BT709ColorSpace
	}
	return fr, vis, nil
}

// allocFrame returns a zeroed frame with tight planes.
func allocFrame(f PixelFormat, w, h int) *Frame {
	fr := &Frame{Format: f, CodedWidth: w, CodedHeight: h}
	fr.refs.Store(1)
	switch {
	case f.IsRGB():
		fr.PixStride = 4 * w
		fr.Pix = make([]byte, fr.PixStride*h)
	case f == NV12:
		cw, ch := (w+1)/2, (h+1)/2
		fr.YStride, fr.UVStride = w, 2*cw
		fr.Y = make([]byte, w*h)
		fr.UV = make([]byte, fr.UVStride*ch)
	default:
		sx, sy := f.SubSampling(1)
		cw, ch := (w+sx-1)/sx, (h+sy-1)/sy
		v := &video.Frame{Width: w, Height: h, BitDepth: f.BitDepth(), YStride: w, UVStride: cw}
		if sx == 2 {
			v.ChromaShiftX = 1
		}
		if sy == 2 {
			v.ChromaShiftY = 1
		}
		if f.BitDepth() > 8 {
			v.Y16, v.U16, v.V16 = make([]uint16, w*h), make([]uint16, cw*ch), make([]uint16, cw*ch)
			if f.HasAlpha() {
				fr.A16, fr.AStride = make([]uint16, w*h), w
			}
		} else {
			v.Y, v.U, v.V = make([]byte, w*h), make([]byte, cw*ch), make([]byte, cw*ch)
			if f.HasAlpha() {
				fr.A, fr.AStride = make([]byte, w*h), w
			}
		}
		fr.YUV = v
	}
	return fr
}

// plane8 returns plane p of an 8-bit storage and its stride (nil for
// 16-bit planes).
func (fr *Frame) plane8(p int) ([]byte, int) {
	switch {
	case fr.Format.IsRGB():
		return fr.Pix, fr.PixStride
	case fr.Format == NV12:
		if p == 0 {
			return fr.Y, fr.YStride
		}
		return fr.UV, fr.UVStride
	}
	v := fr.YUV
	if v == nil || v.HighBitDepth() {
		return nil, 0
	}
	switch p {
	case 0:
		return v.Y, v.YStride
	case 1:
		return v.U, v.UVStride
	case 2:
		return v.V, v.UVStride
	}
	return fr.A, fr.AStride
}

// plane16 returns plane p of a high bit depth storage.
func (fr *Frame) plane16(p int) ([]uint16, int) {
	v := fr.YUV
	if v == nil || !v.HighBitDepth() {
		return nil, 0
	}
	switch p {
	case 0:
		return v.Y16, v.YStride
	case 1:
		return v.U16, v.UVStride
	case 2:
		return v.V16, v.UVStride
	}
	return fr.A16, fr.AStride
}

// writeRow stores row y of plane p from leftBytes on (frame building
// only).
func (fr *Frame) writeRow(p, y, leftBytes int, src []byte) {
	if b, st := fr.plane8(p); b != nil {
		copy(b[y*st+leftBytes:], src)
		return
	}
	s, st := fr.plane16(p)
	d := s[y*st+leftBytes/2:]
	for i := 0; i+1 < len(src) && i/2 < len(d); i += 2 {
		d[i/2] = binary.LittleEndian.Uint16(src[i:])
	}
}

// readRow copies n bytes of row y of plane p, starting leftBytes into
// the row, to dst.
func (fr *Frame) readRow(p, y, leftBytes int, dst []byte) {
	if b, st := fr.plane8(p); b != nil {
		o := y*st + leftBytes
		if o >= 0 && o <= len(b) {
			copy(dst, b[o:])
		}
		return
	}
	s, st := fr.plane16(p)
	o := y*st + leftBytes/2
	if o < 0 || o > len(s) {
		return
	}
	s = s[o:]
	for i := 0; i+1 < len(dst) && i/2 < len(s); i += 2 {
		binary.LittleEndian.PutUint16(dst[i:], s[i/2])
	}
}

// CopyOptions are the parsed VideoFrameCopyToOptions.
type CopyOptions struct {
	Rect   *Rect // nil: the visible rect
	Layout []PlaneLayout
	Format PixelFormat // FormatNone: the frame's format
	// DisplayP3 selects the display-p3 RGB conversion target (approximated
	// by sRGB).
	DisplayP3 bool
}

// PrepareCopy validates options against the frame's visible rect and
// returns the parsed rect, the destination format and the computed
// layout (offsets and strides, for the result) and the allocation size.
func (fr *Frame) PrepareCopy(visible Rect, o CopyOptions) (r Rect, format PixelFormat, layout []PlaneLayout, size int, err error) {
	format = fr.Format
	if o.Format != FormatNone && o.Format != fr.Format {
		if !o.Format.IsRGB() {
			return Rect{}, 0, nil, 0, fmt.Errorf("%w: conversion to %s is not supported", errNotSupported, o.Format)
		}
		format = o.Format
	}
	if format != fr.Format {
		// RGB conversion: the rect is in coded coordinates of the source
		// and needs no alignment in the RGB destination; it must still be
		// aligned in the source format.
		r, err = ParseRect(visible, o.Rect, fr.CodedWidth, fr.CodedHeight, fr.Format)
	} else {
		r, err = ParseRect(visible, o.Rect, fr.CodedWidth, fr.CodedHeight, format)
	}
	if err != nil {
		return
	}
	planes, n, err := computeLayout(r, format, o.Layout)
	if err != nil {
		return
	}
	layout = make([]PlaneLayout, len(planes))
	for i, c := range planes {
		layout[i] = PlaneLayout{Offset: c.destOffset, Stride: c.destStride}
	}
	return r, format, layout, n, nil
}

// errNotSupported marks unsupported conversions (NotSupportedError).
var errNotSupported = errors.New("webcodecs: not supported")

// ErrNotSupported is the sentinel for NotSupportedError results.
var ErrNotSupported = errNotSupported

// CopyTo writes the rect of the frame into dst (in format, laid out as
// layout; both from PrepareCopy). dst must hold the allocation size.
func (fr *Frame) CopyTo(dst []byte, r Rect, format PixelFormat, layout []PlaneLayout) {
	if format == fr.Format {
		planes, _, err := computeLayout(r, format, layout)
		if err != nil {
			return
		}
		for p, c := range planes {
			for y := 0; y < c.sourceHeight; y++ {
				off := c.destOffset + y*c.destStride
				if off < 0 || off+c.sourceWidthBytes > len(dst) {
					return
				}
				row := dst[off : off+c.sourceWidthBytes]
				fr.readRow(p, c.sourceTop+y, c.sourceLeftBytes, row)
				if format == RGBX || format == BGRX {
					// the X byte reads as opaque (Chromium)
					for i := 3; i < len(row); i += 4 {
						row[i] = 255
					}
				}
			}
		}
		return
	}
	img := fr.ToNRGBA(r)
	if img == nil || len(layout) == 0 {
		return
	}
	ri, gi, bi, ai := format.rgbOrder()
	opaque := format == RGBX || format == BGRX
	st := layout[0].Stride
	for y := 0; y < r.H; y++ {
		off := layout[0].Offset + y*st
		if off < 0 || off+4*r.W > len(dst) {
			return
		}
		d := dst[off : off+4*r.W]
		s := img.Pix[y*img.Stride : y*img.Stride+4*r.W]
		for x := 0; x < r.W; x++ {
			d[4*x+ri], d[4*x+gi], d[4*x+bi] = s[4*x], s[4*x+1], s[4*x+2]
			if opaque {
				d[4*x+ai] = 255
			} else {
				d[4*x+ai] = s[4*x+3]
			}
		}
	}
}

// yuvView returns a video.Frame over the rect r of an I4xx frame (8 or
// 16-bit planes, offsets aligned by ParseRect) with the frame's colour.
func (fr *Frame) yuvView(r Rect) *video.Frame {
	v := fr.YUV
	if v == nil {
		return nil
	}
	sx, sy := fr.Format.SubSampling(1)
	cx, cy := r.X/sx, r.Y/sy
	out := &video.Frame{Width: r.W, Height: r.H, BitDepth: v.BitDepth, ChromaShiftX: v.ChromaShiftX, ChromaShiftY: v.ChromaShiftY,
		YStride: v.YStride, UVStride: v.UVStride, Color: fr.mediaColor()}
	if out.BitDepth == 0 {
		out.BitDepth = 8
	}
	sub8 := func(b []byte, off int) []byte {
		if b == nil || off < 0 || off > len(b) {
			return nil
		}
		return b[off:]
	}
	sub16 := func(b []uint16, off int) []uint16 {
		if b == nil || off < 0 || off > len(b) {
			return nil
		}
		return b[off:]
	}
	if v.HighBitDepth() {
		out.Y16 = sub16(v.Y16, r.Y*v.YStride+r.X)
		out.U16 = sub16(v.U16, cy*v.UVStride+cx)
		out.V16 = sub16(v.V16, cy*v.UVStride+cx)
	} else {
		out.Y = sub8(v.Y, r.Y*v.YStride+r.X)
		out.U = sub8(v.U, cy*v.UVStride+cx)
		out.V = sub8(v.V, cy*v.UVStride+cx)
	}
	return out
}

// mediaColor converts the frame's color space for the YUV converters.
func (fr *Frame) mediaColor() media.ColorInfo {
	return media.ColorInfo{Matrix: media.MatrixCoefficients(fr.Color.matrixCode()), Primaries: fr.Color.primariesCode(),
		Transfer: fr.Color.transferCode(), FullRange: fr.Color.FullRange == 1}
}

// ToNRGBA converts the rect r (coded coordinates) to straight-alpha RGBA.
// The whole-frame conversion of the visible rect is cached.
func (fr *Frame) ToNRGBA(r Rect) *image.NRGBA {
	if r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || r.X+r.W > fr.CodedWidth || r.Y+r.H > fr.CodedHeight {
		return nil
	}
	if c := fr.rgba.Load(); c != nil && c.Rect == r.Image() {
		return &image.NRGBA{Pix: c.Pix, Stride: c.Stride, Rect: image.Rect(0, 0, r.W, r.H)}
	}
	img := image.NewNRGBA(image.Rect(0, 0, r.W, r.H))
	switch {
	case fr.Format.IsRGB():
		ri, gi, bi, ai := fr.Format.rgbOrder()
		opaque := !fr.Format.HasAlpha()
		for y := 0; y < r.H; y++ {
			s := fr.Pix[(r.Y+y)*fr.PixStride+4*r.X:]
			d := img.Pix[y*img.Stride : y*img.Stride+4*r.W]
			for x := 0; x < r.W; x++ {
				d[4*x], d[4*x+1], d[4*x+2] = s[4*x+ri], s[4*x+gi], s[4*x+bi]
				if opaque {
					d[4*x+3] = 255
				} else {
					d[4*x+3] = s[4*x+ai]
				}
			}
		}
	case fr.Format == NV12:
		i420 := new(video.Frame)
		cx, cy := r.X/2, r.Y/2
		if err := video.NV12ToI420(i420, fr.Y[r.Y*fr.YStride+r.X:], fr.YStride, fr.UV[cy*fr.UVStride+2*cx:], fr.UVStride, r.W, r.H); err != nil {
			return nil
		}
		i420.Color = fr.mediaColor()
		video.ToRGBA((*image.RGBA)(img), i420)
	default:
		v := fr.yuvView(r)
		if v == nil {
			return nil
		}
		video.ToRGBA((*image.RGBA)(img), v)
		if fr.Format.HasAlpha() {
			for y := 0; y < r.H; y++ {
				d := img.Pix[y*img.Stride:]
				if fr.A16 != nil {
					a := fr.A16[(r.Y+y)*fr.AStride+r.X:]
					sh := uint(fr.Format.BitDepth() - 8)
					for x := 0; x < r.W; x++ {
						d[4*x+3] = byte(min(int(a[x]>>sh), 255))
					}
				} else {
					a := fr.A[(r.Y+y)*fr.AStride+r.X:]
					for x := 0; x < r.W; x++ {
						d[4*x+3] = a[x]
					}
				}
			}
		}
	}
	// cached under the source rect; callers get the 0-origin image
	fr.rgba.Store(&image.NRGBA{Pix: img.Pix, Stride: img.Stride, Rect: r.Image()})
	return img
}
