package video

import (
	"encoding/binary"
	"image"
	"math"
	"sync"
	"unsafe"

	"browser/media"
)

// YUV -> RGBA conversion (see ToRGBA / ToRGBAScaled in yuv.go).
//
// Arithmetic. Every path feeds a per-pixel kernel with integer Y, U, V
// samples carrying sY / sC extra fractional bits (sample << s, at most 16
// significant bits in total for 12-bit input). The kernel computes
//
//	R = (cy*Y + crv*V + kr) >> fixBits
//	G = (cy*Y - cgu*U - cgv*V + kg) >> fixBits
//	B = (cy*Y + cbu*U + kb) >> fixBits
//
// with coefficients quantised once per call from the float matrix (for the
// frame's matrix, range and bit depth) at 12-bit precision and a base scale
// of 4 fractional input bits; lower bit depths and paths with fewer
// fractional bits use the same integers shifted left, so every path rounds
// identically (ToRGBAScaled's filter path at 1:1 is bit-identical to
// ToRGBA, and limited-range code c at 8 bits converts exactly like c<<2 at
// 10 bits). k* fold the range offsets, the rounding half and the clamp
// table bias; the clamp is a 1 KiB table lookup with a masked index.
// Intermediate values stay below 2^31, so 32-bit targets are exact too. No
// float is used per pixel.
//
// Chroma upsampling (ToRGBA). 4:2:0 and 4:2:2 use bilinear interpolation
// with the MPEG-2 / H.264 / VP9 / AV1 default siting: chroma sample i is
// co-sited with luma column 2i horizontally, and (4:2:0) lies half-way
// between luma rows 2j and 2j+1 vertically. Luma row 2j therefore blends
// chroma rows j-1 and j with weights 1/4, 3/4 and row 2j+1 blends rows j
// and j+1 with 3/4, 1/4; even columns take chroma sample i, odd columns
// the average of i and i+1. Edges replicate. This matches zimg (ffmpeg's
// zscale with chromalin=left, filter=bilinear) within +-1 on every vector
// we tried (see yuv_vectors_test.go). libyuv's I420ToARGBMatrixFilter
// (kFilterBilinear) assumes centred (JPEG) siting horizontally too (9/3/3/1
// weights), so it differs from us near horizontal chroma edges only;
// swscale upsamples 4:2:0 chroma vertically by nearest neighbour even with
// SWS_BILINEAR and drifts horizontally on odd widths, so it is not used as
// the reference.
//
// Matrices follow ISO/IEC 23091-4 (H.273) codes literally, with these
// documented choices:
//   - 0 (identity, GBR): Y=G, U=B, V=R, all three with luma range scaling.
//     H.273 / AV1 forbid identity with subsampled chroma, so a subsampled
//     frame tagged 0 is treated as unspecified (containers and decoders
//     that leave a zero ColorInfo then still look right).
//   - 2 (unspecified), 3 (reserved), 11 (SMPTE ST 2085), 14 (ICtCp) and
//     unknown codes: BT.709 when Height >= 720, else BT.601.
//   - 8 (YCgCo): G = Y + Cg, R = Y - Cg + Co, B = Y - Cg - Co, with the
//     usual chroma range scaling (224) for Cg/Co in limited range per the
//     H.273 quantisation equations (zimg uses 219 there).
//   - 10 (BT.2020 constant luminance) is approximated by the non-constant
//     luminance matrix (exact CL needs per-pixel transfer functions).
//   - 12/13 (chromaticity-derived NCL/CL) use the matrix of the frame's
//     colour primaries (BT.709, BT.601, BT.2020, FCC, SMPTE 240M), falling
//     back to the unspecified rule.
//
// 10/12-bit input is rounded (not truncated) to 8 bits; no dithering.
// Sample values above the bit depth's maximum are clamped to it.
//
// Robustness: frames with inconsistent geometry are rejected without
// writing (no luma plane, short luma plane, strides below the width, bad
// bit depth); missing, short or oddly subsampled chroma is treated as
// grey. Nothing indexes out of range for any Frame or destination.

const (
	fixBits  = 20 // output fractional bits of the kernel
	baseFrac = 4  // fractional input bits the coefficients are quantised at
	wBits    = 12 // filter weight precision (weights sum to 1<<wBits)
	wOne     = 1 << wBits

	maxDim    = 1 << 15 // largest accepted frame width/height
	maxStride = 1 << 24
	maxRect   = 1 << 24 // largest accepted ToRGBAScaled rectangle side

	parallelMinPixels = 1 << 16 // below this, no goroutines
	minBandRows       = 16
)

// coefs is a quantised conversion for one (matrix, range, bit depth) at
// given input scales.
type coefs struct {
	cy, crv, cgu, cgv, cbu int
	kr, kg, kb             int
	// gen selects the general 3x3 kernel (identity, YCgCo): m is row-major
	// R,G,B by Y,U,V; kr/kg/kb are the constants.
	gen bool
	m   [9]int
	// monoCy/monoK: luma-only (grey) kernel.
	monoCy, monoK int
	maxY          int    // clamp for raw (unscaled) input samples
	alpha         uint32 // 0xff000000 (a variable on purpose, see pack)
}

// shifted returns c for inputs with sy / sc fractional bits instead of
// baseFrac.
func (c coefs) shifted(sy, sc uint) coefs {
	ly, lc := baseFrac-sy, baseFrac-sc
	c.cy <<= ly
	c.monoCy <<= ly
	c.crv <<= lc
	c.cgu <<= lc
	c.cgv <<= lc
	c.cbu <<= lc
	for i := 0; i < 9; i += 3 {
		c.m[i] <<= ly
		c.m[i+1] <<= lc
		c.m[i+2] <<= lc
	}
	return c
}

// matrixKind resolves the effective matrix of a frame.
type matrixKind int

const (
	mkYCbCr matrixKind = iota
	mkIdentity
	mkYCgCo
)

func kForMatrix(m media.MatrixCoefficients) (kr, kb float64, ok bool) {
	switch m {
	case media.MatrixBT709:
		return 0.2126, 0.0722, true
	case media.MatrixFCC:
		return 0.30, 0.11, true
	case media.MatrixBT470BG, media.MatrixBT601:
		return 0.299, 0.114, true
	case media.MatrixSMPTE240:
		return 0.212, 0.087, true
	case media.MatrixBT2020NCL, media.MatrixBT2020CL:
		return 0.2627, 0.0593, true
	}
	return 0, 0, false
}

// resolveMatrix applies the documented H.273 interpretation.
func resolveMatrix(ci media.ColorInfo, height int, subsampled bool) (kind matrixKind, kr, kb float64) {
	m := ci.Matrix
	switch m {
	case media.MatrixIdentity:
		if !subsampled {
			return mkIdentity, 0, 0
		}
	case 8:
		return mkYCgCo, 0, 0
	case 12, 13: // chromaticity-derived: use the primaries' own matrix
		switch ci.Primaries {
		case 1:
			m = media.MatrixBT709
		case 4:
			m = media.MatrixFCC
		case 5, 6:
			m = media.MatrixBT601
		case 7:
			m = media.MatrixSMPTE240
		case 9:
			m = media.MatrixBT2020NCL
		}
	}
	if kr, kb, ok := kForMatrix(m); ok {
		return mkYCbCr, kr, kb
	}
	if height >= 720 {
		return mkYCbCr, 0.2126, 0.0722
	}
	return mkYCbCr, 0.299, 0.114
}

// makeCoefs quantises the conversion at baseFrac fractional input bits.
func makeCoefs(ci media.ColorInfo, height, bd int, subsampled bool) coefs {
	kind, kr, kb := resolveMatrix(ci, height, subsampled)
	maxv := float64(int(1)<<bd - 1)
	var yo, ys, co, cs float64
	co = float64(int(1) << (bd - 1))
	if ci.FullRange {
		yo, ys, cs = 0, maxv, maxv
	} else {
		yo = float64(int(16) << (bd - 8))
		ys = float64(int(219) << (bd - 8))
		cs = float64(int(224) << (bd - 8))
	}
	// Real matrix a (R,G,B rows; Y,U,V columns) in output units per input
	// code, plus input offsets (yo, uo, vo).
	var a [9]float64
	uo, vo := co, co
	us, vs := cs, cs
	switch kind {
	case mkIdentity:
		uo, vo, us, vs = yo, yo, ys, ys
		a = [9]float64{0, 0, 1, 1, 0, 0, 0, 1, 0}
	case mkYCgCo:
		a = [9]float64{1, -1, 1, 1, 1, 0, 1, -1, -1}
	default:
		kg := 1 - kr - kb
		a = [9]float64{
			1, 0, 2 * (1 - kr),
			1, -2 * kb * (1 - kb) / kg, -2 * kr * (1 - kr) / kg,
			1, 2 * (1 - kb), 0,
		}
	}
	scale := [3]float64{255 / ys, 255 / us, 255 / vs}
	var c coefs
	// Quantise at 12-bit precision and scale up for lower bit depths, so
	// limited-range codes c and c<<(12-bd) convert identically at every
	// bit depth.
	up := 12 - bd
	q := math.Ldexp(1, fixBits-baseFrac-up)
	for i := range a {
		c.m[i] = int(math.Round(a[i]*scale[i%3]*q)) << up
	}
	// Offsets in base-scale integer units, so constants are exact w.r.t.
	// the quantised coefficients (black and grey land exactly).
	oy := int(yo) << baseFrac
	ou := int(uo) << baseFrac
	ov := int(vo) << baseFrac
	// The rounding half and the clamp table bias are folded in too.
	half := 1<<(fixBits-1) + clampBias<<fixBits
	c.kr = half - (c.m[0]*oy + c.m[1]*ou + c.m[2]*ov)
	c.kg = half - (c.m[3]*oy + c.m[4]*ou + c.m[5]*ov)
	c.kb = half - (c.m[6]*oy + c.m[7]*ou + c.m[8]*ov)
	c.monoCy = int(math.Round(255/ys*q)) << up
	c.monoK = half - c.monoCy*oy
	c.gen = kind != mkYCbCr
	if !c.gen {
		c.cy = c.m[0]
		c.crv = c.m[2]
		c.cgu = -c.m[4]
		c.cgv = -c.m[5]
		c.cbu = c.m[7]
	}
	c.maxY = int(maxv)
	c.alpha = 0xff000000
	return c
}

// yuvSrc is a validated view of a Frame.
type yuvSrc struct {
	w, h, bd      int
	hi            bool
	y8, u8, v8    []byte
	y16, u16, v16 []uint16
	ys, cs        int // strides
	sx, sy        uint
	cw, ch        int
	mono          bool
	maxv          int
	c             coefs
	neutral       int // chroma mid-grey code (1 << (bd-1))
}

func planeOK(n, stride, w, h int) bool {
	return stride >= w && stride <= maxStride && int64(n) >= int64(h-1)*int64(stride)+int64(w)
}

// init validates f; false means "write nothing".
func (s *yuvSrc) init(f *Frame) bool {
	if f == nil || f.Width <= 0 || f.Height <= 0 || f.Width > maxDim || f.Height > maxDim {
		return false
	}
	s.w, s.h = f.Width, f.Height
	bd := f.BitDepth
	switch {
	case bd <= 8:
		if f.Y == nil || !planeOK(len(f.Y), f.YStride, s.w, s.h) {
			return false
		}
		bd = 8
		s.y8 = f.Y
	case bd <= 12:
		if f.Y16 == nil || !planeOK(len(f.Y16), f.YStride, s.w, s.h) {
			return false
		}
		s.hi = true
		s.y16 = f.Y16
	default:
		return false
	}
	s.bd = bd
	s.maxv = 1<<bd - 1
	s.neutral = 1 << (bd - 1)
	s.ys = f.YStride
	s.mono = true
	if f.ChromaShiftX >= 0 && f.ChromaShiftX <= 1 && f.ChromaShiftY >= 0 && f.ChromaShiftY <= 1 {
		s.sx, s.sy = uint(f.ChromaShiftX), uint(f.ChromaShiftY)
		s.cw = (s.w + (1<<s.sx - 1)) >> s.sx
		s.ch = (s.h + (1<<s.sy - 1)) >> s.sy
		s.cs = f.UVStride
		if s.hi {
			if f.U16 != nil && f.V16 != nil && planeOK(len(f.U16), s.cs, s.cw, s.ch) && planeOK(len(f.V16), s.cs, s.cw, s.ch) {
				s.u16, s.v16, s.mono = f.U16, f.V16, false
			}
		} else if f.U != nil && f.V != nil && planeOK(len(f.U), s.cs, s.cw, s.ch) && planeOK(len(f.V), s.cs, s.cw, s.ch) {
			s.u8, s.v8, s.mono = f.U, f.V, false
		}
	}
	if s.mono {
		s.sx, s.sy, s.cw, s.ch = 0, 0, s.w, s.h
	}
	s.c = makeCoefs(f.Color, s.h, bd, s.sx|s.sy != 0)
	return true
}

// rgbaOK reports whether dst's Pix/Stride cover dst.Rect.
func rgbaOK(dst *image.RGBA) bool {
	if dst == nil || dst.Rect.Empty() {
		return false
	}
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 || w > math.MaxInt/4 || dst.Stride < 4*w {
		return false
	}
	rowBytes := int64(w) * 4
	if h > 1 && int64(dst.Stride) > (math.MaxInt64-rowBytes)/int64(h-1) {
		return false
	}
	return int64(len(dst.Pix)) >= int64(h-1)*int64(dst.Stride)+rowBytes
}

// ---- buffers ----

type yuvBufs struct {
	u                [9][]uint16
	t                []cterm
	acc              []int32
	fh, fv, fch, fcv filter
	ents             []hent
}

var bufPool = sync.Pool{New: func() any { return new(yuvBufs) }}

func growU16(b []uint16, n int) []uint16 {
	if cap(b) < n {
		return make([]uint16, n)
	}
	return b[:n]
}

func growI32(b []int32, n int) []int32 {
	if cap(b) < n {
		return make([]int32, n)
	}
	return b[:n]
}

// parallelRows runs fn over [y0, y1) split in bands on up to
// DefaultThreads goroutines (the calling goroutine takes the first band).
func parallelRows(y0, y1, pixelsPerRow int, fn func(a, b int)) {
	rows := y1 - y0
	n := DefaultThreads()
	if rows*pixelsPerRow < parallelMinPixels {
		n = 1
	}
	if m := rows / minBandRows; n > m {
		n = m
	}
	if n <= 1 {
		fn(y0, y1)
		return
	}
	var wg sync.WaitGroup
	wg.Add(n - 1)
	for i := 1; i < n; i++ {
		a := y0 + rows*i/n
		b := y0 + rows*(i+1)/n
		go func() {
			defer wg.Done()
			fn(a, b)
		}()
	}
	fn(y0, y0+rows/n)
	wg.Wait()
}

// ---- 1:1 conversion ----

func toRGBA(dst *image.RGBA, f *Frame) {
	if !rgbaOK(dst) {
		return
	}
	var s yuvSrc
	if !s.init(f) {
		return
	}
	s.convert1to1(dst, dst.Rect.Min, dst.Rect)
}

// convert1to1 writes frame pixel (x, y) to dst at org+(x, y) for the
// pixels inside clip (already intersected with dst.Rect by the caller or
// here).
func (s *yuvSrc) convert1to1(dst *image.RGBA, org image.Point, clip image.Rectangle) {
	clip = clip.Intersect(dst.Rect).Intersect(image.Rect(0, 0, s.w, s.h).Add(org))
	if clip.Empty() {
		return
	}
	x0, x1 := clip.Min.X-org.X, clip.Max.X-org.X
	y0, y1 := clip.Min.Y-org.Y, clip.Max.Y-org.Y
	if x1-x0 <= 0 || y1-y0 <= 0 {
		return
	}
	if (y1-y0)*(x1-x0) < parallelMinPixels {
		s.rows1to1(dst, org, x0, x1, y0, y1)
		return
	}
	sp := new(yuvSrc)
	*sp = *s
	parallelRows(y0, y1, x1-x0, func(a, b int) { sp.rows1to1(dst, org, x0, x1, a, b) })
}

// chromaRows returns the two chroma rows and weights (summing to 4) for
// luma row y.
func (s *yuvSrc) chromaRows(y int) (r0, r1, w0, w1 int) {
	if s.sy == 0 {
		return y, y, 4, 0
	}
	j := y >> 1
	if y&1 == 0 {
		return max(j-1, 0), j, 1, 3
	}
	return j, min(j+1, s.ch-1), 3, 1
}

func (s *yuvSrc) rows1to1(dst *image.RGBA, org image.Point, x0, x1, y0, y1 int) {
	if rows1to1SIMD(s, dst, org, x0, x1, y0, y1) { // yuv_simd_amd64.go
		return
	}
	bufs := bufPool.Get().(*yuvBufs)
	defer bufPool.Put(bufs)
	n := x1 - x0
	// Chroma columns [c0, c0+cn) of the vertical blend (x4 scale), with
	// replicated padding past the plane edge for the fused kernel.
	c0 := x0 >> s.sx
	cn := ((x1 - 1) >> s.sx) + 2 - c0
	cu := growU16(bufs.u[0], cn)
	cv := growU16(bufs.u[1], cn)
	bufs.u[0], bufs.u[1] = cu, cv
	var tt, tt2 []cterm
	if s.sx == 1 && !s.c.gen {
		if cap(bufs.t) < 2*cn {
			bufs.t = make([]cterm, 2*cn)
		}
		tt, tt2 = bufs.t[:cn], bufs.t[cn:2*cn]
	}
	var fu, fv []uint16
	if s.c.gen {
		fu = growU16(bufs.u[2], n)
		fv = growU16(bufs.u[3], n)
		bufs.u[2], bufs.u[3] = fu, fv
	}
	c := s.c
	cB := c.shifted(0, 2) // chroma x4
	for y := y0; y < y1; y++ {
		off := dst.PixOffset(org.X+x0, org.Y+y)
		d := dst.Pix[off : off+4*n]
		if s.mono {
			if s.hi {
				rowMono(d, s.y16[y*s.ys+x0:y*s.ys+x1], &cB)
			} else {
				rowMono(d, s.y8[y*s.ys+x0:y*s.ys+x1], &cB)
			}
			continue
		}
		r0, r1, w0, w1 := s.chromaRows(y)
		ce := min(c0+cn, s.cw)
		if s.sx == 1 && !c.gen {
			// Fast path: chroma terms per chroma sample, averaged for odd
			// columns inside the kernel.
			m := ce - c0
			if s.sy == 1 && y&1 == 1 && y+1 < y1 {
				// Rows 2j+1 and 2j+2 blend the same chroma rows j, j+1
				// (3:1 and 1:3): one pass makes both term rows.
				if s.hi {
					termsV2(tt[:m], tt2[:m], s.u16[r0*s.cs+c0:], s.u16[r1*s.cs+c0:], s.v16[r0*s.cs+c0:], s.v16[r1*s.cs+c0:], s.maxv, &cB)
				} else {
					termsV2(tt[:m], tt2[:m], s.u8[r0*s.cs+c0:], s.u8[r1*s.cs+c0:], s.v8[r0*s.cs+c0:], s.v8[r1*s.cs+c0:], 255, &cB)
				}
				for i := m; i < cn; i++ {
					tt[i], tt2[i] = tt[m-1], tt2[m-1]
				}
				off2 := dst.PixOffset(org.X+x0, org.Y+y+1)
				d2 := dst.Pix[off2 : off2+4*n]
				if s.hi {
					rowFusedT(d, s.y16[y*s.ys+x0:y*s.ys+x1], tt, x0&1 == 1, &cB)
					rowFusedT(d2, s.y16[(y+1)*s.ys+x0:(y+1)*s.ys+x1], tt2, x0&1 == 1, &cB)
				} else {
					rowFusedT(d, s.y8[y*s.ys+x0:y*s.ys+x1], tt, x0&1 == 1, &cB)
					rowFusedT(d2, s.y8[(y+1)*s.ys+x0:(y+1)*s.ys+x1], tt2, x0&1 == 1, &cB)
				}
				y++
				continue
			}
			if s.hi {
				termsV(tt[:m], s.u16[r0*s.cs+c0:], s.u16[r1*s.cs+c0:], s.v16[r0*s.cs+c0:], s.v16[r1*s.cs+c0:], w0, w1, s.maxv, &cB)
			} else {
				termsV(tt[:m], s.u8[r0*s.cs+c0:], s.u8[r1*s.cs+c0:], s.v8[r0*s.cs+c0:], s.v8[r1*s.cs+c0:], w0, w1, 255, &cB)
			}
			for i := m; i < cn; i++ {
				tt[i] = tt[m-1]
			}
			if s.hi {
				rowFusedT(d, s.y16[y*s.ys+x0:y*s.ys+x1], tt, x0&1 == 1, &cB)
			} else {
				rowFusedT(d, s.y8[y*s.ys+x0:y*s.ys+x1], tt, x0&1 == 1, &cB)
			}
			continue
		}
		if s.hi {
			blendV(cu[:ce-c0], s.u16[r0*s.cs+c0:], s.u16[r1*s.cs+c0:], w0, w1, s.maxv)
			blendV(cv[:ce-c0], s.v16[r0*s.cs+c0:], s.v16[r1*s.cs+c0:], w0, w1, s.maxv)
		} else {
			blendV(cu[:ce-c0], s.u8[r0*s.cs+c0:], s.u8[r1*s.cs+c0:], w0, w1, 255)
			blendV(cv[:ce-c0], s.v8[r0*s.cs+c0:], s.v8[r1*s.cs+c0:], w0, w1, 255)
		}
		for i := ce - c0; i < cn; i++ {
			cu[i], cv[i] = cu[ce-c0-1], cv[ce-c0-1]
		}
		switch {
		case c.gen:
			sc := uint(2)
			if s.sx == 1 {
				upH(fu, cu, x0&1 == 1)
				upH(fv, cv, x0&1 == 1)
				sc = 3
			} else {
				copy(fu, cu[:n])
				copy(fv, cv[:n])
			}
			cg := c.shifted(0, sc)
			if s.hi {
				rowGen(d, s.y16[y*s.ys+x0:y*s.ys+x1], fu, fv, &cg)
			} else {
				rowGen(d, s.y8[y*s.ys+x0:y*s.ys+x1], fu, fv, &cg)
			}
		default:
			if s.hi {
				rowFull(d, s.y16[y*s.ys+x0:y*s.ys+x1], cu[:n], cv[:n], &cB)
			} else {
				rowFull(d, s.y8[y*s.ys+x0:y*s.ys+x1], cu[:n], cv[:n], &cB)
			}
		}
	}
}

// blendV writes w0*a[i] + w1*b[i] (inputs clamped to maxv) for i < len(dst).
func blendV[T uint8 | uint16](dst []uint16, a, b []T, w0, w1, maxv int) {
	a = a[:len(dst)]
	b = b[:len(dst)]
	if w1 == 0 {
		for i := range dst {
			dst[i] = uint16(ld(a[i], maxv) << 2)
		}
		return
	}
	for i := range dst {
		dst[i] = uint16(w0*ld(a[i], maxv) + w1*ld(b[i], maxv))
	}
}

// cterm holds the chroma contributions of one chroma sample, constants
// included: r = crv*V + kr, g = kg - cgu*U - cgv*V, b = cbu*U + kb.
type cterm struct{ r, g, b int32 }

// termsV blends chroma rows vertically (weights w0, w1 summing to 4) and
// stores the terms per chroma sample for c at chroma scale 2. Values fit
// in int32 (see the package comment).
func termsV[T uint8 | uint16](tt []cterm, ua, ub, va, vb []T, w0, w1, maxv int, c *coefs) {
	n := len(tt)
	ua, ub, va, vb = ua[:n], ub[:n], va[:n], vb[:n]
	crv, cgu, cgv, cbu := c.crv, c.cgu, c.cgv, c.cbu
	kr, kg, kb := c.kr, c.kg, c.kb
	for i := range tt {
		u := w0*ld(ua[i], maxv) + w1*ld(ub[i], maxv)
		v := w0*ld(va[i], maxv) + w1*ld(vb[i], maxv)
		tt[i] = cterm{int32(crv*v + kr), int32(kg - cgu*u - cgv*v), int32(cbu*u + kb)}
	}
}

// termsV2 is termsV for the two luma rows sharing chroma rows a and b
// (4:2:0 rows 2j+1 and 2j+2): ta gets 3a+b, tb gets a+3b.
func termsV2[T uint8 | uint16](ta, tb []cterm, ua, ub, va, vb []T, maxv int, c *coefs) {
	n := len(ta)
	tb = tb[:n]
	ua, ub, va, vb = ua[:n], ub[:n], va[:n], vb[:n]
	crv, cgu, cgv, cbu := c.crv, c.cgu, c.cgv, c.cbu
	kr, kg, kb := c.kr, c.kg, c.kb
	for i := range ta {
		u0, u1 := ld(ua[i], maxv), ld(ub[i], maxv)
		v0, v1 := ld(va[i], maxv), ld(vb[i], maxv)
		u, v := 3*u0+u1, 3*v0+v1
		ta[i] = cterm{int32(crv*v + kr), int32(kg - cgu*u - cgv*v), int32(cbu*u + kb)}
		u, v = u0+3*u1, v0+3*v1
		tb[i] = cterm{int32(crv*v + kr), int32(kg - cgu*u - cgv*v), int32(cbu*u + kb)}
	}
}

// rowFusedT converts a row with 2:1 subsampled chroma from per-chroma-sample
// terms (termsV, padded by one replicated entry): even columns use term j,
// odd columns the mean of j and j+1 (exact: both terms carry the same
// constant and even multiples of the x8-scale coefficients).
func rowFusedT[T uint8 | uint16](d []byte, ys []T, tt []cterm, odd bool, c *coefs) {
	cy, maxY, a := c.cy, c.maxY, c.alpha
	if odd && len(ys) > 0 && len(tt) > 1 {
		t0, t1 := tt[0], tt[1]
		yv := cy * ld(ys[0], maxY)
		binary.LittleEndian.PutUint32(d[0:4], pack(yv, int(t0.r+t1.r)>>1, int(t0.g+t1.g)>>1, int(t0.b+t1.b)>>1, a))
		ys, d, tt = ys[1:], d[4:], tt[1:]
	}
	for len(ys) >= 2 && len(tt) >= 2 && len(d) >= 8 {
		t0, t1 := tt[0], tt[1]
		r0, g0, b0 := int(t0.r), int(t0.g), int(t0.b)
		y0 := cy * ld(ys[0], maxY)
		y1 := cy * ld(ys[1], maxY)
		p0 := pack(y0, r0, g0, b0, a)
		p1 := pack(y1, (r0+int(t1.r))>>1, (g0+int(t1.g))>>1, (b0+int(t1.b))>>1, a)
		binary.LittleEndian.PutUint64(d, uint64(p0)|uint64(p1)<<32)
		ys, d, tt = ys[2:], d[8:], tt[1:]
	}
	if len(ys) == 1 && len(tt) >= 1 && len(d) >= 4 {
		t0 := tt[0]
		yv := cy * ld(ys[0], maxY)
		binary.LittleEndian.PutUint32(d, pack(yv, int(t0.r), int(t0.g), int(t0.b), a))
	}
}

// upH expands a x4 chroma row to luma resolution at x8 scale (2:1
// horizontal, co-sited). src[0] is the chroma sample of the first output
// pixel's pair; odd means the first output pixel is an odd column.
func upH(dst, src []uint16, odd bool) {
	j := 0
	i := 0
	if odd && len(dst) > 0 {
		dst[0] = src[0] + src[1]
		i, j = 1, 1
	}
	for ; i+1 < len(dst); i += 2 {
		a, b := src[j], src[j+1]
		dst[i] = a << 1
		dst[i+1] = a + b
		j++
	}
	if i < len(dst) {
		dst[i] = src[j] << 1
	}
}

// ld reads a sample clamped to maxv; 8-bit samples cannot exceed it, and
// the size test folds per instantiation so they pay nothing.
func ld[T uint8 | uint16](x T, maxv int) int {
	if unsafe.Sizeof(x) == 1 {
		return int(x)
	}
	return min(int(x), maxv)
}

// pack clamps and packs one pixel. a is the alpha byte (0xff000000)
// passed as a variable: with a constant the compiler splits the combined
// 32/64-bit store into byte stores.
func pack(y, rt, gt, bt int, a uint32) uint32 {
	r := clampTab[((y+rt)>>fixBits)&(clampLen-1)]
	g := clampTab[((y+gt)>>fixBits)&(clampLen-1)]
	b := clampTab[((y+bt)>>fixBits)&(clampLen-1)]
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | a
}

// clampTab[v+clampBias] = clamp(v, 0, 255) for kernel results v in
// [-clampBias, clampLen-clampBias) (the bias is part of the kernel
// constants, so the kernels index with the shifted sum directly). Every supported matrix keeps results
// within about [-320, 600] for in-range (clamped) inputs; the index is
// masked so nothing can go out of bounds.
const (
	clampBias = 384
	clampLen  = 1024
)

var clampTab = func() (t [clampLen]uint8) {
	for i := range t {
		t[i] = uint8(min(max(i-clampBias, 0), 255))
	}
	return
}()

// rowFull converts one row with chroma at luma resolution.
func rowFull[T uint8 | uint16](d []byte, ys []T, cu, cv []uint16, c *coefs) {
	cy, crv, cgu, cgv, cbu := c.cy, c.crv, c.cgu, c.cgv, c.cbu
	kr, kg, kb, maxY, a := c.kr, c.kg, c.kb, c.maxY, c.alpha
	n := len(ys)
	d = d[:4*n]
	cu = cu[:n]
	cv = cv[:n]
	for i := 0; i < n; i++ {
		u, v := int(cu[i]), int(cv[i])
		yv := cy * ld(ys[i], maxY)
		binary.LittleEndian.PutUint32(d[4*i:4*i+4], pack(yv, crv*v+kr, kg-cgu*u-cgv*v, cbu*u+kb, a))
	}
}

// rowMono converts a luma-only row (grey: R = G = B = luma scaling).
func rowMono[T uint8 | uint16](d []byte, ys []T, c *coefs) {
	if rowMonoSIMD(d, ys, c) { // yuv_simd_amd64.go
		return
	}
	cy, k, maxY, a := c.monoCy, c.monoK, c.maxY, c.alpha
	n := len(ys)
	d = d[:4*n]
	for i := 0; i < n; i++ {
		v := int(clampTab[((cy*ld(ys[i], maxY)+k)>>fixBits)&(clampLen-1)])
		binary.LittleEndian.PutUint32(d[4*i:4*i+4], uint32(v)*0x010101|a)
	}
}

// rowGen converts one row with the general 3x3 kernel.
func rowGen[T uint8 | uint16](d []byte, ys []T, cu, cv []uint16, c *coefs) {
	m := c.m
	kr, kg, kb, maxY, a := c.kr, c.kg, c.kb, c.maxY, c.alpha
	n := len(ys)
	d = d[:4*n]
	cu = cu[:n]
	cv = cv[:n]
	for i := 0; i < n; i++ {
		y := ld(ys[i], maxY)
		u, v := int(cu[i]), int(cv[i])
		r := int(clampTab[((m[0]*y+m[1]*u+m[2]*v+kr)>>fixBits)&(clampLen-1)])
		g := int(clampTab[((m[3]*y+m[4]*u+m[5]*v+kg)>>fixBits)&(clampLen-1)])
		b := int(clampTab[((m[6]*y+m[7]*u+m[8]*v+kb)>>fixBits)&(clampLen-1)])
		binary.LittleEndian.PutUint32(d[4*i:4*i+4], uint32(r)|uint32(g)<<8|uint32(b)<<16|a)
	}
}
