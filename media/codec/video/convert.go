package video

// Raw image conversion and I420 scaling for the capture and encode paths:
// camera / screen-capture images in (ConvertToI420), encoder input Frames
// out, simulcast layers by ScaleI420, and NV12 to and from hardware codecs
// (I420ToNV12, NV12ToI420).
//
// Contract summary:
//
//   - ConvertToI420, NV12ToI420 and I420ToNV12 validate every plane length
//     and stride against the image size before reading anything, return
//     an error wrapping ErrCorrupt (ErrUnsupported for formats not
//     handled) and never panic. Sizes are bounded by media.MaxVideoWidth,
//     MaxVideoHeight and MaxVideoPixels.
//   - Destinations are reused when their planes are big enough (their
//     strides are kept), so converting a stream of same-size images
//     allocates nothing; otherwise the planes are (re)allocated with
//     stride = width (chroma: ceil(width/2)). Destination planes must not
//     overlap the source planes.
//   - Output Frames are 8-bit 4:2:0 (CheckI420 passes for the output
//     size). RGB sources become BT.601 limited-range YUV with libyuv's
//     integer formulas; chroma is the rounded average of each 2x2 block
//     (blocks at odd right / bottom edges average the pixels that exist).
//     4:2:2 sources (YUY2, UYVY) average the two rows' chroma.
//   - Rotation (90/180/270 clockwise) is applied after conversion, plane by
//     plane (as libyuv's I420Rotate): the chroma planes are rotated as
//     ceil(w/2) x ceil(h/2) images, which is exact for even sizes.
//   - ScaleI420 has no error result: an invalid source (or a crop outside
//     it) produces black (Y=0, U=V=128).
//   - The functions keep no state besides a pool of scratch rows: they are
//     safe for concurrent use on distinct destinations.

import (
	"encoding/binary"
	"fmt"
	"image"
	"math/bits"
	"strconv"
	"sync"

	"browser/imagecodec"
	"browser/media"
)

// PixelFormat of a raw captured image.
type PixelFormat int

const (
	// PixI420 is planar Y, U, V (planes 0, 1, 2), chroma ceil(w/2) x ceil(h/2).
	PixI420 PixelFormat = iota
	// PixNV12 is plane 0 Y, plane 1 interleaved U,V pairs (ceil(w/2) pairs
	// per row, ceil(h/2) rows).
	PixNV12
	// PixNV21 is NV12 with V,U pairs.
	PixNV21
	// PixYUY2 is packed 4:2:2, bytes Y0 U Y1 V per two pixels (an odd
	// width still stores a whole last macropixel: 4*ceil(w/2) bytes a row).
	PixYUY2
	// PixUYVY is packed 4:2:2, bytes U Y0 V Y1.
	PixUYVY
	// PixBGRA is 4 bytes per pixel in memory order B, G, R, A (alpha ignored).
	PixBGRA
	// PixRGBA is 4 bytes per pixel in memory order R, G, B, A (alpha ignored).
	PixRGBA
	// PixRGB24 is 3 bytes per pixel in memory order R, G, B (what libyuv
	// calls RAW; libyuv's RGB24 is B, G, R).
	PixRGB24
	// PixMJPEG is one JPEG image in plane 0 (Strides unused), decoded with
	// imagecodec. Width/Height must match the JPEG's size.
	PixMJPEG
)

// Internal source formats (decoded MJPEG frames); ConvertToI420 rejects them.
const (
	pixGray  PixelFormat = 1000 + iota // full-range luma only (JPEG grayscale)
	pixYCbCr                           // full-range JPEG YCbCr, chroma shifts in convSrc
)

var pixNames = [...]string{"I420", "NV12", "NV21", "YUY2", "UYVY", "BGRA", "RGBA", "RGB24", "MJPEG"}

func (p PixelFormat) String() string {
	if p >= 0 && int(p) < len(pixNames) {
		return pixNames[p]
	}
	return "PixelFormat(" + strconv.Itoa(int(p)) + ")"
}

// RawImage is a captured image in some pixel format. Planes/Strides:
// packed formats use plane 0 only; NV12/NV21 use planes 0 (Y) and 1
// (interleaved UV/VU); I420 uses 0, 1, 2. Strides are in bytes and must
// be at least the row size (no bottom-up images). Rotation is 0/90/180/270
// clockwise (any multiple of 90 is accepted), applied by ConvertToI420.
type RawImage struct {
	Format        PixelFormat
	Width, Height int
	Planes        [3][]byte
	Strides       [3]int
	Rotation      int
}

// convMaxStride bounds plane strides so that size arithmetic in int64
// cannot overflow.
const convMaxStride = 1 << 30

// checkDims validates an image size against the media limits.
func checkDims(w, h int) error {
	if w <= 0 || h <= 0 {
		return Corruptf("convert: bad image size %dx%d", w, h)
	}
	if w > media.MaxVideoWidth || h > media.MaxVideoHeight || int64(w)*int64(h) > media.MaxVideoPixels {
		return fmt.Errorf("%w: %w: convert: %dx%d exceeds the frame size limits", ErrCorrupt, ErrTooLarge, w, h)
	}
	return nil
}

// planeFits reports whether a plane of n bytes with the given stride holds
// rows rows of rowBytes bytes.
func planeFits(n, stride, rowBytes, rows int) bool {
	if rowBytes <= 0 || rows <= 0 || stride < rowBytes || stride > convMaxStride {
		return false
	}
	return int64(n) >= int64(rows-1)*int64(stride)+int64(rowBytes)
}

// rowOf returns row r (n bytes) of a plane, capped so writes stay in it.
func rowOf(p []byte, stride, r, n int) []byte {
	o := r * stride
	return p[o : o+n : o+n]
}

func growBytes(b []byte, n int) []byte {
	if cap(b) >= n {
		return b[:n]
	}
	return make([]byte, n)
}

// ensureI420 makes f an 8-bit 4:2:0 frame of w x h whose planes cover the
// visible area, keeping the existing planes and strides when they do.
func ensureI420(f *Frame, w, h int) {
	cw, ch := (w+1)>>1, (h+1)>>1
	if !planeFits(len(f.Y), f.YStride, w, h) {
		f.YStride = w
		f.Y = growBytes(f.Y, w*h)
	}
	if !planeFits(len(f.U), f.UVStride, cw, ch) || !planeFits(len(f.V), f.UVStride, cw, ch) {
		f.UVStride = cw
		f.U = growBytes(f.U, cw*ch)
		f.V = growBytes(f.V, cw*ch)
	}
	f.Width, f.Height = w, h
	f.DisplayWidth, f.DisplayHeight = 0, 0
	f.BitDepth, f.ChromaShiftX, f.ChromaShiftY = 8, 1, 1
	f.Y16, f.U16, f.V16 = nil, nil, nil
}

// checkI420Src is CheckI420 plus stride bounds (CheckI420's size
// arithmetic can overflow for absurd strides).
func checkI420Src(f *Frame) error {
	if f == nil {
		return Corruptf("convert: nil frame")
	}
	if err := checkDims(f.Width, f.Height); err != nil {
		return err
	}
	if err := CheckI420(f, f.Width, f.Height); err != nil {
		return err
	}
	cw, ch := (f.Width+1)>>1, (f.Height+1)>>1
	if !planeFits(len(f.Y), f.YStride, f.Width, f.Height) ||
		!planeFits(len(f.U), f.UVStride, cw, ch) || !planeFits(len(f.V), f.UVStride, cw, ch) {
		return Corruptf("convert: I420 planes do not cover %dx%d", f.Width, f.Height)
	}
	return nil
}

// NewI420 returns a black (Y=0, U=V=128, as ScaleI420's) 8-bit 4:2:0
// frame of w x h with stride w and chroma stride ceil(w/2), or nil when
// the size is not positive or exceeds the media limits.
func NewI420(w, h int) *Frame {
	if checkDims(w, h) != nil {
		return nil
	}
	f := new(Frame)
	ensureI420(f, w, h)
	fillBlack(f)
	return f
}

// fillBlack paints the visible area of a frame ensureI420 prepared.
func fillBlack(f *Frame) {
	w, h := f.Width, f.Height
	cw, ch := (w+1)>>1, (h+1)>>1
	for y := 0; y < h; y++ {
		clear(rowOf(f.Y, f.YStride, y, w))
	}
	for y := 0; y < ch; y++ {
		u, v := rowOf(f.U, f.UVStride, y, cw), rowOf(f.V, f.UVStride, y, cw)
		for i := range u {
			u[i] = 128
		}
		for i := range v {
			v[i] = 128
		}
	}
}

// convSrc is a validated conversion source.
type convSrc struct {
	f        PixelFormat
	w, h     int
	p        [3][]byte
	st       [3]int
	csx, csy uint // pixYCbCr chroma subsampling shifts
}

func (s *convSrc) check(i, rowBytes, rows int) error {
	if !planeFits(len(s.p[i]), s.st[i], rowBytes, rows) {
		return Corruptf("convert: %v %dx%d: plane %d (%d bytes, stride %d) does not hold %d rows of %d bytes",
			s.f, s.w, s.h, i, len(s.p[i]), s.st[i], rows, rowBytes)
	}
	return nil
}

// validate checks every plane the format reads.
func (s *convSrc) validate() error {
	w, h := s.w, s.h
	cw, ch := (w+1)>>1, (h+1)>>1
	var err error
	switch s.f {
	case PixI420:
		if err = s.check(0, w, h); err == nil {
			if err = s.check(1, cw, ch); err == nil {
				err = s.check(2, cw, ch)
			}
		}
	case PixNV12, PixNV21:
		if err = s.check(0, w, h); err == nil {
			err = s.check(1, 2*cw, ch)
		}
	case PixYUY2, PixUYVY:
		err = s.check(0, 4*cw, h)
	case PixBGRA, PixRGBA:
		err = s.check(0, 4*w, h)
	case PixRGB24:
		err = s.check(0, 3*w, h)
	case pixGray:
		err = s.check(0, w, h)
	case pixYCbCr:
		if s.csx > 2 || s.csy > 1 {
			return Unsupportedf("convert: YCbCr subsampling %d,%d", s.csx, s.csy)
		}
		ccw, cch := (w+1<<s.csx-1)>>s.csx, (h+1<<s.csy-1)>>s.csy
		if err = s.check(0, w, h); err == nil {
			if err = s.check(1, ccw, cch); err == nil {
				err = s.check(2, ccw, cch)
			}
		}
	default:
		err = Unsupportedf("convert: pixel format %v", s.f)
	}
	return err
}

// normRotation maps r to 0, 90, 180 or 270; ok is false when r is not a
// multiple of 90.
func normRotation(r int) (int, bool) {
	r %= 360
	if r < 0 {
		r += 360
	}
	return r, r%90 == 0
}

// ConvertToI420 converts src into dst, (re)allocating dst's planes when
// too small. dst becomes an 8-bit 4:2:0 Frame (BitDepth 8, ChromaShiftX/Y
// 1, Width/Height = src size after rotation, DisplayWidth/Height 0); its
// PTS, Duration and Color are left alone. Odd sizes are allowed (chroma
// size = ceil(w/2) x ceil(h/2)). Every plane length and stride is
// validated against the size before reading: short planes, bad strides,
// sizes <= 0 or above media.MaxVideoWidth/Height/Pixels and rotations that
// are not multiples of 90 return an error wrapping ErrCorrupt (and
// ErrTooLarge for oversized images); unknown formats and MJPEG content
// the JPEG decoder does not handle return errors wrapping ErrUnsupported
// or ErrCorrupt. dst is unchanged on error. Never panics.
func ConvertToI420(dst *Frame, src *RawImage) error {
	if dst == nil || src == nil {
		return Corruptf("convert: nil frame or image")
	}
	if err := checkDims(src.Width, src.Height); err != nil {
		return err
	}
	rot, ok := normRotation(src.Rotation)
	if !ok {
		return Corruptf("convert: rotation %d is not a multiple of 90", src.Rotation)
	}
	switch src.Format {
	case PixMJPEG:
		return convertMJPEG(dst, src, rot)
	case PixI420, PixNV12, PixNV21, PixYUY2, PixUYVY, PixBGRA, PixRGBA, PixRGB24:
	default:
		return Unsupportedf("convert: pixel format %v", src.Format)
	}
	s := convSrc{f: src.Format, w: src.Width, h: src.Height, p: src.Planes, st: src.Strides}
	if err := s.validate(); err != nil {
		return err
	}
	s.convert(dst, rot)
	return nil
}

// NV12ToI420 converts a w x h NV12 image (Y plane, interleaved UV plane
// of ceil(h/2) rows of 2*ceil(w/2) bytes) into dst, like ConvertToI420
// with PixNV12 and no rotation. It allocates nothing once dst is big
// enough.
func NV12ToI420(dst *Frame, y []byte, yStride int, uv []byte, uvStride int, w, h int) error {
	if dst == nil {
		return Corruptf("convert: nil frame")
	}
	if err := checkDims(w, h); err != nil {
		return err
	}
	s := convSrc{f: PixNV12, w: w, h: h}
	s.p[0], s.p[1] = y, uv
	s.st[0], s.st[1] = yStride, uvStride
	if err := s.validate(); err != nil {
		return err
	}
	s.convert(dst, 0)
	return nil
}

// I420ToNV12 converts the 8-bit 4:2:0 frame src (it must pass CheckI420
// for its own size) into dst, which becomes a PixNV12 RawImage of the
// same size with Rotation 0 (Planes[2] and Strides[2] are left alone).
// dst's planes 0 and 1 are reused when big enough (strides kept),
// otherwise reallocated with strides w and 2*ceil(w/2). It allocates
// nothing once dst is big enough. On error dst is unchanged.
func I420ToNV12(dst *RawImage, src *Frame) error {
	if dst == nil {
		return Corruptf("convert: nil destination image")
	}
	if err := checkI420Src(src); err != nil {
		return err
	}
	w, h := src.Width, src.Height
	cw, ch := (w+1)>>1, (h+1)>>1
	if !planeFits(len(dst.Planes[0]), dst.Strides[0], w, h) {
		dst.Strides[0] = w
		dst.Planes[0] = growBytes(dst.Planes[0], w*h)
	}
	if !planeFits(len(dst.Planes[1]), dst.Strides[1], 2*cw, ch) {
		dst.Strides[1] = 2 * cw
		dst.Planes[1] = growBytes(dst.Planes[1], 2*cw*ch)
	}
	dst.Format, dst.Width, dst.Height, dst.Rotation = PixNV12, w, h, 0
	ys, uvs := dst.Strides[0], dst.Strides[1]
	for y := 0; y < h; y++ {
		copy(rowOf(dst.Planes[0], ys, y, w), rowOf(src.Y, src.YStride, y, w))
	}
	for j := 0; j < ch; j++ {
		interleaveUV(rowOf(dst.Planes[1], uvs, j, 2*cw), rowOf(src.U, src.UVStride, j, cw), rowOf(src.V, src.UVStride, j, cw))
	}
	return nil
}

// rotScratch holds the row buffers of rotated conversions.
var rotScratch = sync.Pool{New: func() any { return new([]byte) }}

// convert writes the validated source into dst, rotated by rot.
func (s *convSrc) convert(dst *Frame, rot int) {
	w, h := s.w, s.h
	cw, ch := (w+1)>>1, (h+1)>>1
	if rot == 90 || rot == 270 {
		ensureI420(dst, h, w)
	} else {
		ensureI420(dst, w, h)
	}
	if rot == 0 {
		ys, cs := dst.YStride, dst.UVStride
		for j := 0; j < ch; j++ {
			y0 := rowOf(dst.Y, ys, 2*j, w)
			y1 := y0
			if 2*j+1 < h {
				y1 = rowOf(dst.Y, ys, 2*j+1, w)
			}
			s.pair(j, y0, y1, rowOf(dst.U, cs, j, cw), rowOf(dst.V, cs, j, cw))
		}
		return
	}
	bp := rotScratch.Get().(*[]byte)
	need := 2*w + 2*cw
	if cap(*bp) < need {
		*bp = make([]byte, need)
	}
	b := (*bp)[:need]
	y0, y1 := b[:w:w], b[w:2*w:2*w]
	u, v := b[2*w:2*w+cw:2*w+cw], b[2*w+cw:need:need]
	for j := 0; j < ch; j++ {
		s.pair(j, y0, y1, u, v)
		rotRow(dst.Y, dst.YStride, w, h, y0, 2*j, rot)
		if 2*j+1 < h {
			rotRow(dst.Y, dst.YStride, w, h, y1, 2*j+1, rot)
		}
		rotRow(dst.U, dst.UVStride, cw, ch, u, j, rot)
		rotRow(dst.V, dst.UVStride, cw, ch, v, j, rot)
	}
	rotScratch.Put(bp)
}

// rotRow writes row y (pw bytes) of an unrotated pw x ph plane into the
// rotated plane d (stride ds).
func rotRow(d []byte, ds, pw, ph int, row []byte, y, rot int) {
	row = row[:pw]
	switch rot {
	case 90: // (x, y) -> (ph-1-y, x)
		o := ph - 1 - y
		for x, c := range row {
			d[x*ds+o] = c
		}
	case 180: // (x, y) -> (pw-1-x, ph-1-y)
		dr := rowOf(d, ds, ph-1-y, pw)
		for x, c := range row {
			dr[pw-1-x] = c
		}
	case 270: // (x, y) -> (y, pw-1-x)
		for x, c := range row {
			d[(pw-1-x)*ds+y] = c
		}
	}
}

// row returns row r (n bytes) of source plane i.
func (s *convSrc) row(i, r, n int) []byte { return rowOf(s.p[i], s.st[i], r, n) }

// pair converts source rows 2j and 2j+1 (2j alone, repeated, at an odd
// bottom edge) into luma rows y0, y1 (w bytes; y1 may be y0 at the
// bottom edge) and chroma rows u, v (ceil(w/2) bytes).
func (s *convSrc) pair(j int, y0, y1, u, v []byte) {
	w := s.w
	cw := (w + 1) >> 1
	r0, r1 := 2*j, 2*j+1
	if r1 >= s.h {
		r1 = r0
	}
	switch s.f {
	case PixI420:
		copy(y0, s.row(0, r0, w))
		copy(y1, s.row(0, r1, w))
		copy(u, s.row(1, j, cw))
		copy(v, s.row(2, j, cw))
	case PixNV12:
		copy(y0, s.row(0, r0, w))
		copy(y1, s.row(0, r1, w))
		deinterleaveUV(u, v, s.row(1, j, 2*cw))
	case PixNV21:
		copy(y0, s.row(0, r0, w))
		copy(y1, s.row(0, r1, w))
		deinterleaveUV(v, u, s.row(1, j, 2*cw))
	case PixYUY2:
		packed422(s.row(0, r0, 4*cw), s.row(0, r1, 4*cw), y0, y1, u, v, 0)
	case PixUYVY:
		packed422(s.row(0, r0, 4*cw), s.row(0, r1, 4*cw), y0, y1, u, v, 8)
	case PixBGRA:
		rgbPair(s.row(0, r0, 4*w), s.row(0, r1, 4*w), y0, y1, u, v, 4, 2)
	case PixRGBA:
		rgbPair(s.row(0, r0, 4*w), s.row(0, r1, 4*w), y0, y1, u, v, 4, 0)
	case PixRGB24:
		rgbPair(s.row(0, r0, 3*w), s.row(0, r1, 3*w), y0, y1, u, v, 3, 0)
	case pixGray:
		fullToLimited(y0, s.row(0, r0, w), &lutFullY)
		fullToLimited(y1, s.row(0, r1, w), &lutFullY)
		for i := range u {
			u[i] = 128
		}
		for i := range v {
			v[i] = 128
		}
	case pixYCbCr:
		fullToLimited(y0, s.row(0, r0, w), &lutFullY)
		fullToLimited(y1, s.row(0, r1, w), &lutFullY)
		s.yccChroma(j, r0, r1, u, v)
	}
}

// Row kernels. Go has no SIMD and does not auto-vectorize, so each
// kernel was picked on whole-frame benchmarks (convert_bench_test.go):
// the NV12 (de)interleave and the 2x2 box use SWAR (8 or 16 bytes per
// 64-bit word, 1.5-2.3x faster than byte loops), while YUY2/UYVY and RGB
// are faster as plain indexed byte loops (their SWAR forms need more live
// registers than amd64 has and spill on the critical path). Every loop
// slices its rows once and has no data-dependent branches.

const (
	lo8   = 0x00ff00ff00ff00ff // low byte of each 16-bit lane
	lane2 = 0x0002000200020002
)

// compact4 packs the low bytes of the four 16-bit lanes of t.
func compact4(t uint64) uint32 {
	t = (t | t>>8) & 0x0000ffff0000ffff
	t = (t | t>>16) & 0xffffffff
	return uint32(t)
}

// unzip8 turns bytes a0 b0 a1 b1 a2 b2 a3 b3 (little-endian lanes) into
// a0 a1 a2 a3 b0 b1 b2 b3 with two delta swaps.
func unzip8(x uint64) uint64 {
	t := (x>>8 ^ x) & 0x0000ff000000ff00
	x ^= t ^ t<<8
	t = (x>>16 ^ x) & 0x00000000ffff0000
	return x ^ t ^ t<<16
}

// zip8 is the inverse of unzip8.
func zip8(x uint64) uint64 {
	t := (x>>16 ^ x) & 0x00000000ffff0000
	x ^= t ^ t<<16
	t = (x>>8 ^ x) & 0x0000ff000000ff00
	return x ^ t ^ t<<8
}

// deinterleaveUV splits interleaved pairs: u[i] = uv[2i], v[i] = uv[2i+1].
func deinterleaveUV(u, v, uv []byte) {
	for len(uv) >= 16 && len(u) >= 8 && len(v) >= 8 {
		x := unzip8(binary.LittleEndian.Uint64(uv))
		y := unzip8(binary.LittleEndian.Uint64(uv[8:]))
		binary.LittleEndian.PutUint64(u, x&0xffffffff|y<<32)
		binary.LittleEndian.PutUint64(v, x>>32|y&0xffffffff00000000)
		uv, u, v = uv[16:], u[8:], v[8:]
	}
	deinterleaveUVBytes(u, v, uv)
}

func deinterleaveUVBytes(u, v, uv []byte) {
	n := min(len(u), len(v), len(uv)/2)
	u, v, uv = u[:n], v[:n], uv[:2*n]
	for i := range u {
		u[i] = uv[2*i]
		v[i] = uv[2*i+1]
	}
}

// interleaveUV is the inverse of deinterleaveUV.
func interleaveUV(uv, u, v []byte) {
	for len(uv) >= 16 && len(u) >= 8 && len(v) >= 8 {
		a := binary.LittleEndian.Uint64(u)
		b := binary.LittleEndian.Uint64(v)
		binary.LittleEndian.PutUint64(uv, zip8(a&0xffffffff|b<<32))
		binary.LittleEndian.PutUint64(uv[8:], zip8(a>>32|b&0xffffffff00000000))
		uv, u, v = uv[16:], u[8:], v[8:]
	}
	interleaveUVBytes(uv, u, v)
}

func interleaveUVBytes(uv, u, v []byte) {
	n := min(len(u), len(v), len(uv)/2)
	u, v, uv = u[:n], v[:n], uv[:2*n]
	for i := range u {
		uv[2*i] = u[i]
		uv[2*i+1] = v[i]
	}
}

// packed422 converts one row pair of YUY2 (ysh = 0: Y in the even bytes)
// or UYVY (ysh = 8: Y in the odd bytes). a and b hold 4*ceil(w/2) bytes,
// y0 and y1 w bytes, u and v ceil(w/2) bytes; chroma is the rounded
// average of the two rows.
func packed422(a, b, y0, y1, u, v []byte, ysh uint) {
	yo := int(ysh>>3) & 1
	co := 1 - yo
	n := min(len(u), len(v), len(a)/4, len(b)/4, len(y0)/2, len(y1)/2)
	for k := range n {
		pa, pb := a[4*k:4*k+4:4*k+4], b[4*k:4*k+4:4*k+4]
		y0[2*k], y0[2*k+1] = pa[yo], pa[yo+2]
		y1[2*k], y1[2*k+1] = pb[yo], pb[yo+2]
		u[k] = byte((uint(pa[co]) + uint(pb[co]) + 1) >> 1)
		v[k] = byte((uint(pa[co+2]) + uint(pb[co+2]) + 1) >> 1)
	}
	// Odd width: the last macropixel's second luma sample is padding.
	if k := n; k < len(u) && k < len(v) && 4*k+4 <= len(a) && 4*k+4 <= len(b) && 2*k < len(y0) && 2*k < len(y1) {
		pa, pb := a[4*k:4*k+4:4*k+4], b[4*k:4*k+4:4*k+4]
		y0[2*k], y1[2*k] = pa[yo], pb[yo]
		u[k] = byte((uint(pa[co]) + uint(pb[co]) + 1) >> 1)
		v[k] = byte((uint(pa[co+2]) + uint(pb[co+2]) + 1) >> 1)
	}
}

// BT.601 limited-range RGB to YUV (libyuv's integer formulas). Inputs are
// 0..255 (chroma: 2x2 averages), outputs fit a byte without clamping.
func rgbY(r, g, b int32) byte { return byte((66*r+129*g+25*b+128)>>8 + 16) }
func rgbU(r, g, b int32) byte { return byte((-38*r-74*g+112*b+128)>>8 + 128) }
func rgbV(r, g, b int32) byte { return byte((112*r-94*g-18*b+128)>>8 + 128) }

// rgbPair converts a row pair of bpp-byte pixels (bpp 3 or 4) whose red
// byte is at ri (0 or 2; blue at 2-ri, green at 1). The loop has no
// data-dependent branches.
func rgbPair(a, b, y0, y1, u, v []byte, bpp, ri int) {
	ri &= 2
	bi := 2 - ri
	n := min(len(u), len(v), len(a)/(2*bpp), len(b)/(2*bpp), len(y0)/2, len(y1)/2)
	for k := range n {
		o := 2 * bpp * k
		pa, pb := a[o:o+2*bpp], b[o:o+2*bpp]
		qa, qb := pa[bpp:bpp+3], pb[bpp:bpp+3]
		r00, g00, b00 := int32(pa[ri]), int32(pa[1]), int32(pa[bi])
		r01, g01, b01 := int32(qa[ri]), int32(qa[1]), int32(qa[bi])
		r10, g10, b10 := int32(pb[ri]), int32(pb[1]), int32(pb[bi])
		r11, g11, b11 := int32(qb[ri]), int32(qb[1]), int32(qb[bi])
		y0[2*k], y0[2*k+1] = rgbY(r00, g00, b00), rgbY(r01, g01, b01)
		y1[2*k], y1[2*k+1] = rgbY(r10, g10, b10), rgbY(r11, g11, b11)
		sr := (r00 + r01 + r10 + r11 + 2) >> 2
		sg := (g00 + g01 + g10 + g11 + 2) >> 2
		sb := (b00 + b01 + b10 + b11 + 2) >> 2
		u[k], v[k] = rgbU(sr, sg, sb), rgbV(sr, sg, sb)
	}
	// Odd width: the last column alone.
	if k, o := n, 2*bpp*n; k < len(u) && k < len(v) && o+3 <= len(a) && o+3 <= len(b) && 2*k < len(y0) && 2*k < len(y1) {
		pa, pb := a[o:o+3], b[o:o+3]
		r0, g0, b0 := int32(pa[ri]), int32(pa[1]), int32(pa[bi])
		r1, g1, b1 := int32(pb[ri]), int32(pb[1]), int32(pb[bi])
		y0[2*k], y1[2*k] = rgbY(r0, g0, b0), rgbY(r1, g1, b1)
		sr, sg, sb := (r0+r1+1)>>1, (g0+g1+1)>>1, (b0+b1+1)>>1
		u[k], v[k] = rgbU(sr, sg, sb), rgbV(sr, sg, sb)
	}
}

// Full-range (JPEG) to limited-range mapping: Y 0..255 -> 16..235,
// chroma 0..255 -> 16..240 around 128, rounded.
var lutFullY, lutFullC = func() (y, c [256]byte) {
	for i := range 256 {
		y[i] = byte(16 + (i*219+127)/255)
		t := (i - 128) * 224
		if t >= 0 {
			c[i] = byte(128 + (t+127)/255)
		} else {
			c[i] = byte(128 - (-t+127)/255)
		}
	}
	return
}()

func fullToLimited(d, s []byte, lut *[256]byte) {
	s = s[:min(len(s), len(d))]
	d = d[:len(s)]
	for i, c := range s {
		d[i] = lut[c]
	}
}

// yccChroma writes output chroma row j of a full-range YCbCr source: the
// rounded average of the source chroma samples under each 2x2 luma block
// (a straight copy for 4:2:0), range-mapped.
func (s *convSrc) yccChroma(j, r0, r1 int, u, v []byte) {
	w := s.w
	cw := (w + 1) >> 1
	u, v = u[:cw], v[:cw]
	if s.csx == 1 && s.csy == 1 {
		fullToLimited(u, s.row(1, j, cw), &lutFullC)
		fullToLimited(v, s.row(2, j, cw), &lutFullC)
		return
	}
	ccw := (w + 1<<s.csx - 1) >> s.csx
	ra, rb := r0>>s.csy, r1>>s.csy
	cba, cbb := s.row(1, ra, ccw), s.row(1, rb, ccw)
	cra, crb := s.row(2, ra, ccw), s.row(2, rb, ccw)
	for i := range u {
		x0, x1 := (2*i)>>s.csx, min(2*i+1, w-1)>>s.csx
		su := int(cba[x0]) + int(cba[x1]) + int(cbb[x0]) + int(cbb[x1])
		sv := int(cra[x0]) + int(cra[x1]) + int(crb[x0]) + int(crb[x1])
		u[i] = lutFullC[byte((su+2)>>2)]
		v[i] = lutFullC[byte((sv+2)>>2)]
	}
}

// convertMJPEG decodes one MJPEG frame with imagecodec (limits: the
// declared frame size and the payload length) and converts the result.
func convertMJPEG(dst *Frame, src *RawImage, rot int) error {
	data := src.Planes[0]
	if len(data) > media.MaxSampleSize {
		return ErrTooLarge
	}
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return Corruptf("convert: MJPEG frame does not start with a JPEG SOI marker")
	}
	data = withDefaultDHT(data)
	w, h := src.Width, src.Height
	px := int64(w) * int64(h)
	o := imagecodec.Options{Limits: imagecodec.Limits{
		MaxPixels: px, MaxWidth: w, MaxHeight: h,
		MaxFrames: 1, MaxTotalFramePixels: px, MaxInputBytes: int64(len(data)),
	}}
	m, _, err := imagecodec.DecodeBytes(data, o)
	if err != nil {
		return fmt.Errorf("%w: convert: MJPEG: %w", ErrCorrupt, err)
	}
	if m == nil {
		return Corruptf("convert: MJPEG: no image")
	}
	return convertImage(dst, m, w, h, rot)
}

// MJPEG frames from UVC webcams usually omit the Huffman tables (the AVI1
// convention): decoders must assume the standard tables of ITU-T T.81
// Annex K.3. Until imagecodec does that itself (see imagecodec/TODO.md),
// withDefaultDHT inserts them as one DHT segment before the first SOS when
// the frame defines none.

// Annex K.3 tables: code counts for lengths 1..16, then the symbols.
var (
	dhtDCLumaBits   = [16]byte{0, 1, 5, 1, 1, 1, 1, 1, 1}
	dhtDCChromaBits = [16]byte{0, 3, 1, 1, 1, 1, 1, 1, 1, 1, 1}
	dhtDCVals       = []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	dhtACLumaBits   = [16]byte{0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 0x7d}
	dhtACLumaVals   = []byte{
		0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12, 0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07,
		0x22, 0x71, 0x14, 0x32, 0x81, 0x91, 0xa1, 0x08, 0x23, 0x42, 0xb1, 0xc1, 0x15, 0x52, 0xd1, 0xf0,
		0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0a, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x25, 0x26, 0x27, 0x28,
		0x29, 0x2a, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49,
		0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
		0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7a, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
		0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
		0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3, 0xc4, 0xc5,
		0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda, 0xe1, 0xe2,
		0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea, 0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
		0xf9, 0xfa,
	}
	dhtACChromaBits = [16]byte{0, 2, 1, 2, 4, 4, 3, 4, 7, 5, 4, 4, 0, 1, 2, 0x77}
	dhtACChromaVals = []byte{
		0x00, 0x01, 0x02, 0x03, 0x11, 0x04, 0x05, 0x21, 0x31, 0x06, 0x12, 0x41, 0x51, 0x07, 0x61, 0x71,
		0x13, 0x22, 0x32, 0x81, 0x08, 0x14, 0x42, 0x91, 0xa1, 0xb1, 0xc1, 0x09, 0x23, 0x33, 0x52, 0xf0,
		0x15, 0x62, 0x72, 0xd1, 0x0a, 0x16, 0x24, 0x34, 0xe1, 0x25, 0xf1, 0x17, 0x18, 0x19, 0x1a, 0x26,
		0x27, 0x28, 0x29, 0x2a, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48,
		0x49, 0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68,
		0x69, 0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7a, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87,
		0x88, 0x89, 0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5,
		0xa6, 0xa7, 0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3,
		0xc4, 0xc5, 0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda,
		0xe2, 0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
		0xf9, 0xfa,
	}
)

// defaultDHT is one DHT segment (marker included) holding the four Annex K
// tables: DC 0 and AC 0 (luma), DC 1 and AC 1 (chroma).
var defaultDHT = func() []byte {
	b := []byte{0xff, 0xc4, 0, 0}
	add := func(classID byte, bits *[16]byte, vals []byte) {
		b = append(b, classID)
		b = append(b, bits[:]...)
		b = append(b, vals...)
	}
	add(0x00, &dhtDCLumaBits, dhtDCVals)
	add(0x10, &dhtACLumaBits, dhtACLumaVals)
	add(0x01, &dhtDCChromaBits, dhtDCVals)
	add(0x11, &dhtACChromaBits, dhtACChromaVals)
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)-2))
	return b
}()

// withDefaultDHT returns data with defaultDHT inserted before the first
// SOS marker when no DHT segment precedes it. Anything else (a DHT present,
// no SOS, a malformed or truncated marker segment) returns data unchanged
// and leaves the diagnosis to the decoder. The walk only moves forward
// through the header segments, so it is linear in len(data); the copy is
// the only allocation.
func withDefaultDHT(data []byte) []byte {
	i := 2 // after SOI
	for i+4 <= len(data) {
		if data[i] != 0xff {
			return data
		}
		m := data[i+1]
		switch {
		case m == 0xff: // fill byte
			i++
			continue
		case m == 0x01 || m >= 0xd0 && m <= 0xd7: // standalone markers
			i += 2
			continue
		case m == 0xc4: // DHT present
			return data
		case m == 0xd9: // EOI before any scan
			return data
		case m == 0xda: // SOS without any DHT before it
			out := make([]byte, 0, len(data)+len(defaultDHT))
			out = append(out, data[:i]...)
			out = append(out, defaultDHT...)
			return append(out, data[i:]...)
		}
		n := int(data[i+2])<<8 | int(data[i+3])
		if n < 2 {
			return data
		}
		i += 2 + n
	}
	return data
}

// convertImage converts a decoded image of exactly w x h.
func convertImage(dst *Frame, m image.Image, w, h, rot int) error {
	b := m.Bounds()
	if b.Dx() != w || b.Dy() != h {
		return Corruptf("convert: MJPEG frame is %dx%d, expected %dx%d", b.Dx(), b.Dy(), w, h)
	}
	s := convSrc{w: w, h: h}
	switch m := m.(type) {
	case *image.RGBA:
		s.f, s.st[0] = PixRGBA, m.Stride
		s.p[0] = pixFrom(m.Pix, m.PixOffset(b.Min.X, b.Min.Y))
	case *image.NRGBA:
		s.f, s.st[0] = PixRGBA, m.Stride
		s.p[0] = pixFrom(m.Pix, m.PixOffset(b.Min.X, b.Min.Y))
	case *image.Gray:
		s.f, s.st[0] = pixGray, m.Stride
		s.p[0] = pixFrom(m.Pix, m.PixOffset(b.Min.X, b.Min.Y))
	case *image.YCbCr:
		if b.Min != (image.Point{}) {
			return Unsupportedf("convert: YCbCr image with origin %v", b.Min)
		}
		s.f = pixYCbCr
		switch m.SubsampleRatio {
		case image.YCbCrSubsampleRatio444:
		case image.YCbCrSubsampleRatio422:
			s.csx = 1
		case image.YCbCrSubsampleRatio420:
			s.csx, s.csy = 1, 1
		case image.YCbCrSubsampleRatio440:
			s.csy = 1
		case image.YCbCrSubsampleRatio411:
			s.csx = 2
		case image.YCbCrSubsampleRatio410:
			s.csx, s.csy = 2, 1
		default:
			return Unsupportedf("convert: YCbCr subsampling %v", m.SubsampleRatio)
		}
		s.p = [3][]byte{m.Y, m.Cb, m.Cr}
		s.st = [3]int{m.YStride, m.CStride, m.CStride}
	default:
		return Unsupportedf("convert: MJPEG decoded to %T", m)
	}
	if err := s.validate(); err != nil {
		return err
	}
	s.convert(dst, rot)
	return nil
}

// pixFrom returns p[off:], or nil when off is out of range (validate then
// reports the plane as too small).
func pixFrom(p []byte, off int) []byte {
	if off < 0 || off > len(p) {
		return nil
	}
	return p[off:]
}

// ScaleQuality selects the ScaleI420 filter.
type ScaleQuality int

const (
	// ScaleFast is nearest neighbour, or the 2x2 box when downscaling by
	// exactly 2 in both directions.
	ScaleFast ScaleQuality = iota
	// ScaleBilinear interpolates the 2x2 nearest samples with 8-bit
	// fixed-point weights (sample centres aligned, edges replicated); it
	// also upscales. At exactly 2:1 it equals the 2x2 box.
	ScaleBilinear
	// ScaleBox averages the source samples under each destination sample
	// (integer box edges, as libyuv): the good choice for downscaling
	// simulcast layers. When either axis upscales it falls back to
	// bilinear.
	ScaleBox
)

// ScaleI420 scales the crop rectangle of src to dst's Width x Height.
// crop is in luma pixels; an empty crop means the whole frame, any other
// is clipped to the frame. Chroma uses the crop halved, the left/top edge
// rounded down and the right/bottom edge rounded up (luma coordinates
// rounded to even outwards). dst must already have Width/Height set (if
// they are not positive or exceed the media limits ScaleI420 does
// nothing); dst becomes an 8-bit 4:2:0 frame (as ConvertToI420) and its
// planes are allocated if too small (stride = width). Never panics: when
// src is invalid (CheckI420 fails for its own size, or it exceeds the
// media limits) or the crop lies outside it, dst is filled with black
// (Y=0, U=V=128). An unknown quality is treated as ScaleBilinear. dst
// must not share planes with src. Allocates nothing once dst is big
// enough.
func ScaleI420(dst, src *Frame, crop image.Rectangle, quality ScaleQuality) {
	if dst == nil {
		return
	}
	dw, dh := dst.Width, dst.Height
	if checkDims(dw, dh) != nil {
		return
	}
	if src == dst {
		// In place: only the identity is meaningful, and it changes nothing.
		if checkI420Src(src) != nil {
			ensureI420(dst, dw, dh)
			fillBlack(dst)
		}
		return
	}
	ensureI420(dst, dw, dh)
	if checkI420Src(src) != nil {
		fillBlack(dst)
		return
	}
	r := image.Rect(0, 0, src.Width, src.Height)
	if !crop.Empty() {
		r = crop.Intersect(r)
		if r.Empty() {
			fillBlack(dst)
			return
		}
	}
	if quality < ScaleFast || quality > ScaleBox {
		quality = ScaleBilinear
	}
	sc := scalePool.Get().(*scaleScratch)
	sc.plane(dst.Y, dst.YStride, dw, dh, src.Y, src.YStride, r.Min.X, r.Min.Y, r.Dx(), r.Dy(), quality)
	cx0, cy0 := r.Min.X>>1, r.Min.Y>>1
	cx1, cy1 := (r.Max.X+1)>>1, (r.Max.Y+1)>>1
	dcw, dch := (dw+1)>>1, (dh+1)>>1
	sc.plane(dst.U, dst.UVStride, dcw, dch, src.U, src.UVStride, cx0, cy0, cx1-cx0, cy1-cy0, quality)
	sc.plane(dst.V, dst.UVStride, dcw, dch, src.V, src.UVStride, cx0, cy0, cx1-cx0, cy1-cy0, quality)
	scalePool.Put(sc)
}

// scaleScratch holds the row buffers of one ScaleI420 call.
type scaleScratch struct {
	col  []uint32 // box: column sums of the current box rows
	taps []bilTap // bilinear: horizontal taps per destination column
}

var scalePool = sync.Pool{New: func() any { return new(scaleScratch) }}

// srcRow returns n bytes of plane row y starting at column x.
func srcRow(p []byte, stride, x, y, n int) []byte {
	o := y*stride + x
	return p[o : o+n : o+n]
}

// plane scales the sw x sh region at (sx, sy) of plane s (validated by
// the caller) to the dw x dh plane d.
func (sc *scaleScratch) plane(d []byte, ds, dw, dh int, s []byte, ss, sx, sy, sw, sh int, q ScaleQuality) {
	switch {
	case sw == dw && sh == dh:
		for y := 0; y < dh; y++ {
			copy(rowOf(d, ds, y, dw), srcRow(s, ss, sx, sy+y, sw))
		}
	case sw == 2*dw && sh == 2*dh:
		// Exactly 2:1: bilinear's weights are all 1/2 there, so every
		// quality equals the rounded 2x2 average.
		for y := 0; y < dh; y++ {
			half2x2(rowOf(d, ds, y, dw), srcRow(s, ss, sx, sy+2*y, sw), srcRow(s, ss, sx, sy+2*y+1, sw))
		}
	case q == ScaleBox && sw >= dw && sh >= dh:
		sc.box(d, ds, dw, dh, s, ss, sx, sy, sw, sh)
	case q == ScaleFast:
		nearestPlane(d, ds, dw, dh, s, ss, sx, sy, sw, sh)
	default:
		sc.bilinear(d, ds, dw, dh, s, ss, sx, sy, sw, sh)
	}
}

// half2x2 averages 2x2 blocks: o[i] = (a[2i]+a[2i+1]+b[2i]+b[2i+1]+2)>>2.
func half2x2(o, a, b []byte) {
	for len(a) >= 8 && len(b) >= 8 && len(o) >= 4 {
		xa := binary.LittleEndian.Uint64(a)
		xb := binary.LittleEndian.Uint64(b)
		t := xa&lo8 + xa>>8&lo8 + xb&lo8 + xb>>8&lo8 + lane2 // lanes <= 1022
		binary.LittleEndian.PutUint32(o, compact4(t>>2&lo8))
		a, b, o = a[8:], b[8:], o[4:]
	}
	half2x2Bytes(o, a, b)
}

func half2x2Bytes(o, a, b []byte) {
	n := min(len(o), len(a)/2, len(b)/2)
	o = o[:n]
	for i := range o {
		p, q := a[2*i:2*i+2:2*i+2], b[2*i:2*i+2:2*i+2]
		o[i] = byte((int(p[0]) + int(p[1]) + int(q[0]) + int(q[1]) + 2) >> 2)
	}
}

// recip divides by n with rounding to nearest (halves up) through a
// 128-bit multiply: floor(x/n) = hi(x * ceil(2^64/n)) is exact while
// x*n < 2^64 (here x <= 256n and n <= 2^26).
type recip struct {
	half, m uint64
	one     bool
}

func newRecip(n int) recip {
	if n <= 1 {
		return recip{one: true}
	}
	return recip{half: uint64(n) / 2, m: ^uint64(0)/uint64(n) + 1}
}

func (r recip) div(x uint64) uint64 {
	if r.one {
		return x
	}
	hi, _ := bits.Mul64(x+r.half, r.m)
	return hi
}

// box averages integer boxes: destination (ox, oy) covers source columns
// [floor(ox*sw/dw), floor((ox+1)*sw/dw)) and likewise rows. Requires
// sw >= dw and sh >= dh (every box is non-empty). The rows of each box are
// first summed into per-column totals.
func (sc *scaleScratch) box(d []byte, ds, dw, dh int, s []byte, ss, sx, sy, sw, sh int) {
	if cap(sc.col) < sw {
		sc.col = make([]uint32, sw)
	}
	col := sc.col[:sw]
	qx, rx := sw/dw, sw%dw
	for oy := 0; oy < dh; oy++ {
		y0, y1 := oy*sh/dh, (oy+1)*sh/dh
		r := srcRow(s, ss, sx, sy+y0, sw)
		col := col[:len(r)]
		for i, c := range r {
			col[i] = uint32(c)
		}
		for yy := y0 + 1; yy < y1; yy++ {
			r := srcRow(s, ss, sx, sy+yy, sw)
			r = r[:len(col)]
			for i, c := range r {
				col[i] += uint32(c)
			}
		}
		bh := y1 - y0
		ra, rb := newRecip(qx*bh), newRecip((qx+1)*bh)
		o := rowOf(d, ds, oy, dw)
		x0, acc := 0, 0
		for ox := range o {
			bw, rc := qx, ra
			if acc += rx; acc >= dw {
				acc -= dw
				bw, rc = qx+1, rb
			}
			var sum uint64
			for _, c := range col[x0 : x0+bw] {
				sum += uint64(c)
			}
			o[ox] = byte(rc.div(sum))
			x0 += bw
		}
	}
}

// nearestPlane samples the source pixel under each destination pixel
// centre (16.16 fixed-point steps).
func nearestPlane(d []byte, ds, dw, dh int, s []byte, ss, sx, sy, sw, sh int) {
	dx, dy := (sw<<16)/dw, (sh<<16)/dh
	y := dy >> 1
	for oy := 0; oy < dh; oy++ {
		row := srcRow(s, ss, sx, sy+min(y>>16, sh-1), sw)
		o := rowOf(d, ds, oy, dw)
		x := dx >> 1
		for i := range o {
			o[i] = row[min(x>>16, sw-1)]
			x += dx
		}
		y += dy
	}
}

// bilTap is one destination column of the bilinear filter: source columns
// i and j (= min(i+1, sw-1)) with weight f/256 on j.
type bilTap struct{ i, j, f int32 }

// bilinear interpolates with 8-bit weights. Destination sample centre o
// maps to source position (o+0.5)*sw/dw - 0.5 (16.16), clamped to the
// plane; one rounding at the end.
func (sc *scaleScratch) bilinear(d []byte, ds, dw, dh int, s []byte, ss, sx, sy, sw, sh int) {
	if cap(sc.taps) < dw {
		sc.taps = make([]bilTap, dw)
	}
	taps := sc.taps[:dw]
	dx, dy := (sw<<16)/dw, (sh<<16)/dh
	maxX, maxY := (sw-1)<<16, (sh-1)<<16
	x := dx>>1 - 1<<15
	for k := range taps {
		xc := min(max(x, 0), maxX)
		xi := xc >> 16
		taps[k] = bilTap{int32(xi), int32(min(xi+1, sw-1)), int32(xc >> 8 & 255)}
		x += dx
	}
	y := dy>>1 - 1<<15
	for oy := 0; oy < dh; oy++ {
		yc := min(max(y, 0), maxY)
		yi, g := yc>>16, yc>>8&255
		y += dy
		ra := srcRow(s, ss, sx, sy+yi, sw)
		o := rowOf(d, ds, oy, dw)
		o = o[:len(taps)]
		if g == 0 {
			for k, t := range taps {
				f := int(t.f)
				o[k] = byte((int(ra[t.i])*(256-f) + int(ra[t.j])*f + 128) >> 8)
			}
			continue
		}
		rb := srcRow(s, ss, sx, sy+min(yi+1, sh-1), sw)
		for k, t := range taps {
			f := int(t.f)
			ha := int(ra[t.i])*(256-f) + int(ra[t.j])*f
			hb := int(rb[t.i])*(256-f) + int(rb[t.j])*f
			o[k] = byte((ha*(256-g) + hb*g + 1<<15) >> 16)
		}
	}
}
