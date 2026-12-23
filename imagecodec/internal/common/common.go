// Package common holds the types shared by every imagecodec decoder:
// limits, sentinel errors, options, the Animation result and small helpers
// for overflow-safe size arithmetic and animation compositing.
//
// Nothing in here is exported outside imagecodec; the public package
// re-exports the relevant names.
package common

import (
	"errors"
	"fmt"
	"image"
	"time"
)

// Sentinel errors. Decoders wrap them with details via Errorf.
var (
	ErrFormat      = errors.New("imagecodec: invalid image data")
	ErrUnsupported = errors.New("imagecodec: unsupported feature")
	ErrLimit       = errors.New("imagecodec: limit exceeded")
	// ErrTruncated is returned (wrapped) together with a partially decoded
	// image when the input ends early. Callers may ignore it and display the
	// partial image, as browsers do.
	ErrTruncated = errors.New("imagecodec: truncated image data")
)

// Errorf wraps base with a formatted detail message.
func Errorf(base error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", base, fmt.Sprintf(format, args...))
}

// Default limit values.
const (
	DefaultMaxPixels           = 64 << 20  // 64M pixels
	DefaultMaxDim              = 32768     // per side
	DefaultMaxFrames           = 1000      // animation frames
	DefaultMaxTotalFramePixels = 128 << 20 // sum of canvas pixels over all composed frames
	DefaultMaxInputBytes       = 256 << 20 // 256 MiB
)

// Limits bounds the resources a decode may use. Zero or negative fields
// mean "use the default".
type Limits struct {
	MaxPixels           int64 // width*height of any single image/canvas
	MaxWidth, MaxHeight int
	MaxFrames           int   // animation frames returned by DecodeAll
	MaxTotalFramePixels int64 // sum over composed frames of canvas pixels (DecodeAll)
	MaxInputBytes       int64 // bytes read from the reader
}

// DefaultLimits returns the default limits.
func DefaultLimits() Limits {
	return Limits{
		MaxPixels:           DefaultMaxPixels,
		MaxWidth:            DefaultMaxDim,
		MaxHeight:           DefaultMaxDim,
		MaxFrames:           DefaultMaxFrames,
		MaxTotalFramePixels: DefaultMaxTotalFramePixels,
		MaxInputBytes:       DefaultMaxInputBytes,
	}
}

// Normalize replaces zero/negative fields with defaults.
func (l Limits) Normalize() Limits {
	d := DefaultLimits()
	if l.MaxPixels <= 0 {
		l.MaxPixels = d.MaxPixels
	}
	if l.MaxWidth <= 0 {
		l.MaxWidth = d.MaxWidth
	}
	if l.MaxHeight <= 0 {
		l.MaxHeight = d.MaxHeight
	}
	if l.MaxFrames <= 0 {
		l.MaxFrames = d.MaxFrames
	}
	if l.MaxTotalFramePixels <= 0 {
		l.MaxTotalFramePixels = d.MaxTotalFramePixels
	}
	if l.MaxInputBytes <= 0 {
		l.MaxInputBytes = d.MaxInputBytes
	}
	return l
}

// Options configures a decode. The zero value is valid (default limits,
// lenient ancillary CRCs, fancy upsampling on).
type Options struct {
	Limits Limits
	// StrictCRC makes a CRC mismatch in an ancillary (non-critical) PNG
	// chunk an error. By default such chunks are silently skipped. Critical
	// chunk CRC mismatches are always errors.
	StrictCRC bool
	// NoFancyUpsampling disables smooth (triangle filter) chroma upsampling
	// in JPEG and lossy WebP, using pixel replication instead.
	NoFancyUpsampling bool
	// Stop, if set, is polled by long-running decoders (AVIF: between
	// items and tiles, per superblock row and between post-filter
	// stages); when it returns true the decode fails with an error
	// wrapping ErrLimit. It must be safe to call from the decoding
	// goroutine.
	Stop func() bool
}

// Stopped reports whether o asks a running decode to stop.
func (o *Options) Stopped() bool { return o.Stop != nil && o.Stop() }

// ErrStopped is the error of a decode ended by Options.Stop.
var ErrStopped = Errorf(ErrLimit, "decode stopped")

// Norm returns o with normalized limits.
func (o Options) Norm() Options {
	o.Limits = o.Limits.Normalize()
	return o
}

// CheckDims validates an image or canvas size against the limits. It
// rejects non-positive sizes and does overflow-safe multiplication.
func CheckDims(w, h int, l Limits) error {
	if w <= 0 || h <= 0 {
		return Errorf(ErrFormat, "invalid dimensions %dx%d", w, h)
	}
	if w > l.MaxWidth || h > l.MaxHeight {
		return Errorf(ErrLimit, "dimensions %dx%d exceed %dx%d", w, h, l.MaxWidth, l.MaxHeight)
	}
	// w, h <= MaxWidth/MaxHeight which are ints; guard the product anyway.
	if int64(w) > (1<<62)/int64(h) {
		return Errorf(ErrLimit, "dimensions %dx%d overflow", w, h)
	}
	if int64(w)*int64(h) > l.MaxPixels {
		return Errorf(ErrLimit, "%dx%d = %d pixels exceeds %d", w, h, int64(w)*int64(h), l.MaxPixels)
	}
	return nil
}

// MulSize returns a*b*c... as int, or ok=false if any factor is negative or
// the product overflows int32-safe range used for allocations (1<<40).
func MulSize(factors ...int) (int, bool) {
	const max = int64(1) << 40
	p := int64(1)
	for _, f := range factors {
		if f < 0 {
			return 0, false
		}
		if f == 0 {
			return 0, true
		}
		if p > max/int64(f) {
			return 0, false
		}
		p *= int64(f)
	}
	if int64(int(p)) != p {
		return 0, false
	}
	return int(p), true
}

// Animation is the result of DecodeAll: every frame composed onto a full
// canvas (premultiplied RGBA), with per-frame delays.
type Animation struct {
	Frames []*image.RGBA
	Delays []time.Duration
	// LoopCount: 0 means loop forever; n>0 means play n times in total;
	// -1 means play once (no looping information present, GIF without
	// NETSCAPE extension).
	LoopCount     int
	Width, Height int
}

// FrameBudget tracks DecodeAll's frame count and total composed pixels.
type FrameBudget struct {
	l      Limits
	frames int
	pixels int64
}

// NewFrameBudget returns a budget for the given (normalized) limits.
func NewFrameBudget(l Limits) *FrameBudget { return &FrameBudget{l: l} }

// Take reserves one composed frame of w*h pixels. It returns ErrLimit if
// either the frame count or the total pixel budget would be exceeded.
func (b *FrameBudget) Take(w, h int) error {
	if b.frames >= b.l.MaxFrames {
		return Errorf(ErrLimit, "more than %d frames", b.l.MaxFrames)
	}
	px := int64(w) * int64(h)
	if px < 0 || b.pixels+px > b.l.MaxTotalFramePixels {
		return Errorf(ErrLimit, "total frame pixels exceed %d", b.l.MaxTotalFramePixels)
	}
	b.frames++
	b.pixels += px
	return nil
}

// Frames returns how many frames have been reserved.
func (b *FrameBudget) Frames() int { return b.frames }

// ClampRect intersects r with the canvas rectangle (0,0,w,h).
func ClampRect(r image.Rectangle, w, h int) image.Rectangle {
	return r.Intersect(image.Rect(0, 0, w, h))
}

// ClearRect sets r (clamped to dst) to transparent black.
func ClearRect(dst *image.RGBA, r image.Rectangle) {
	r = r.Intersect(dst.Rect)
	if r.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := dst.PixOffset(r.Min.X, y)
		row := dst.Pix[i : i+4*r.Dx()]
		for j := range row {
			row[j] = 0
		}
	}
}

// CopyRect copies r (clamped) from src to dst; both must share bounds.
func CopyRect(dst, src *image.RGBA, r image.Rectangle) {
	r = r.Intersect(dst.Rect).Intersect(src.Rect)
	if r.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := dst.PixOffset(r.Min.X, y)
		j := src.PixOffset(r.Min.X, y)
		copy(dst.Pix[i:i+4*r.Dx()], src.Pix[j:j+4*r.Dx()])
	}
}

// CloneRGBA returns a deep copy of m.
func CloneRGBA(m *image.RGBA) *image.RGBA {
	c := &image.RGBA{Pix: make([]byte, len(m.Pix)), Stride: m.Stride, Rect: m.Rect}
	copy(c.Pix, m.Pix)
	return c
}

// Premul converts a non-premultiplied 8-bit RGBA quadruple to premultiplied.
func Premul(r, g, b, a uint8) (uint8, uint8, uint8, uint8) {
	switch a {
	case 255:
		return r, g, b, a
	case 0:
		return 0, 0, 0, 0
	}
	A := uint32(a) * 0x101
	return uint8((uint32(r) * 0x101 * A / 0xffff) >> 8),
		uint8((uint32(g) * 0x101 * A / 0xffff) >> 8),
		uint8((uint32(b) * 0x101 * A / 0xffff) >> 8), a
}

// OverPremul composites premultiplied source pixel s over premultiplied
// destination pixel d (both 4-byte slices), writing the result into d.
func OverPremul(d []byte, sr, sg, sb, sa uint8) {
	if len(d) < 4 {
		return
	}
	switch sa {
	case 255:
		d[0], d[1], d[2], d[3] = sr, sg, sb, 255
		return
	case 0:
		return
	}
	ia := uint32(255 - sa)
	d[0] = uint8(uint32(sr) + (uint32(d[0])*ia+127)/255)
	d[1] = uint8(uint32(sg) + (uint32(d[1])*ia+127)/255)
	d[2] = uint8(uint32(sb) + (uint32(d[2])*ia+127)/255)
	d[3] = uint8(uint32(sa) + (uint32(d[3])*ia+127)/255)
}

// DrawNRGBA draws src (non-premultiplied, any bounds) onto dst at offset
// (ox, oy): pixel src(x,y) lands on dst(ox+x-src.Min.X, oy+y-src.Min.Y).
// If blend is false the source replaces the destination (including alpha);
// otherwise it is alpha-composited over it. Out-of-canvas parts are clipped.
func DrawNRGBA(dst *image.RGBA, src *image.NRGBA, ox, oy int, blend bool) {
	sb := src.Rect
	target := image.Rect(ox, oy, ox+sb.Dx(), oy+sb.Dy()).Intersect(dst.Rect)
	if target.Empty() {
		return
	}
	for y := target.Min.Y; y < target.Max.Y; y++ {
		sy := y - oy + sb.Min.Y
		si := src.PixOffset(target.Min.X-ox+sb.Min.X, sy)
		di := dst.PixOffset(target.Min.X, y)
		n := target.Dx()
		srow := src.Pix[si : si+4*n]
		drow := dst.Pix[di : di+4*n]
		for x := 0; x < n; x++ {
			s := srow[4*x : 4*x+4 : 4*x+4]
			r, g, b, a := Premul(s[0], s[1], s[2], s[3])
			d := drow[4*x : 4*x+4 : 4*x+4]
			if blend {
				OverPremul(d, r, g, b, a)
			} else {
				d[0], d[1], d[2], d[3] = r, g, b, a
			}
		}
	}
}

// ToRGBA converts any image to a premultiplied *image.RGBA with bounds
// translated to the origin. Fast paths exist for the types our decoders
// produce.
func ToRGBA(m image.Image) *image.RGBA {
	b := m.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	switch s := m.(type) {
	case *image.RGBA:
		for y := 0; y < b.Dy(); y++ {
			si := s.PixOffset(b.Min.X, b.Min.Y+y)
			copy(dst.Pix[y*dst.Stride:y*dst.Stride+4*b.Dx()], s.Pix[si:si+4*b.Dx()])
		}
		return dst
	case *image.NRGBA:
		DrawNRGBA(dst, s, 0, 0, false)
		return dst
	case *image.Gray:
		for y := 0; y < b.Dy(); y++ {
			si := s.PixOffset(b.Min.X, b.Min.Y+y)
			row := s.Pix[si : si+b.Dx()]
			d := dst.Pix[y*dst.Stride : y*dst.Stride+4*b.Dx()]
			for x, v := range row {
				d[4*x], d[4*x+1], d[4*x+2], d[4*x+3] = v, v, v, 255
			}
		}
		return dst
	case *image.Paletted:
		var pal [256][4]uint8
		for i := range pal {
			if i < len(s.Palette) {
				r, g, bb, a := s.Palette[i].RGBA()
				pal[i] = [4]uint8{uint8(r >> 8), uint8(g >> 8), uint8(bb >> 8), uint8(a >> 8)}
			} else {
				pal[i] = [4]uint8{0, 0, 0, 255}
			}
		}
		for y := 0; y < b.Dy(); y++ {
			si := s.PixOffset(b.Min.X, b.Min.Y+y)
			row := s.Pix[si : si+b.Dx()]
			d := dst.Pix[y*dst.Stride : y*dst.Stride+4*b.Dx()]
			for x, v := range row {
				p := pal[v]
				d[4*x], d[4*x+1], d[4*x+2], d[4*x+3] = p[0], p[1], p[2], p[3]
			}
		}
		return dst
	case *image.Gray16:
		// The 16-bit types (PNG) take the high byte of each sample, exactly
		// like the generic path below but without an interface call and a
		// color allocation per pixel.
		for y := 0; y < b.Dy(); y++ {
			si := s.PixOffset(b.Min.X, b.Min.Y+y)
			row := s.Pix[si : si+2*b.Dx()]
			d := dst.Pix[y*dst.Stride : y*dst.Stride+4*b.Dx()]
			for x := 0; x < b.Dx(); x++ {
				v := row[2*x]
				d[4*x], d[4*x+1], d[4*x+2], d[4*x+3] = v, v, v, 255
			}
		}
		return dst
	case *image.RGBA64:
		for y := 0; y < b.Dy(); y++ {
			si := s.PixOffset(b.Min.X, b.Min.Y+y)
			row := s.Pix[si : si+8*b.Dx()]
			d := dst.Pix[y*dst.Stride : y*dst.Stride+4*b.Dx()]
			for x := 0; x < b.Dx(); x++ {
				d[4*x], d[4*x+1], d[4*x+2], d[4*x+3] = row[8*x], row[8*x+2], row[8*x+4], row[8*x+6]
			}
		}
		return dst
	case *image.NRGBA64:
		for y := 0; y < b.Dy(); y++ {
			si := s.PixOffset(b.Min.X, b.Min.Y+y)
			row := s.Pix[si : si+8*b.Dx()]
			d := dst.Pix[y*dst.Stride : y*dst.Stride+4*b.Dx()]
			for x := 0; x < b.Dx(); x++ {
				p := row[8*x : 8*x+8 : 8*x+8]
				a := uint32(p[6])<<8 | uint32(p[7])
				d[4*x] = uint8((uint32(p[0])<<8 | uint32(p[1])) * a / 0xffff >> 8)
				d[4*x+1] = uint8((uint32(p[2])<<8 | uint32(p[3])) * a / 0xffff >> 8)
				d[4*x+2] = uint8((uint32(p[4])<<8 | uint32(p[5])) * a / 0xffff >> 8)
				d[4*x+3] = p[6]
			}
		}
		return dst
	}
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bb, a := m.At(b.Min.X+x, b.Min.Y+y).RGBA()
			i := y*dst.Stride + 4*x
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8(r>>8), uint8(g>>8), uint8(bb>>8), uint8(a>>8)
		}
	}
	return dst
}

// SingleFrame wraps a still image as a one-frame Animation.
func SingleFrame(m image.Image) *Animation {
	r := ToRGBA(m)
	return &Animation{
		Frames:    []*image.RGBA{r},
		Delays:    []time.Duration{0},
		LoopCount: -1,
		Width:     r.Rect.Dx(),
		Height:    r.Rect.Dy(),
	}
}
