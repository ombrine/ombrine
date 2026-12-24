package avif

import (
	"encoding/binary"
	"image"
)

// planar is a decoded YUV (or Y-only) picture: one uint16 per sample for
// every bit depth. Plane p's sample (x, y) is planes[p][y*stride[p]+x].
type planar struct {
	w, h       int
	depth      int // 8, 10 or 12
	mono       bool
	subX, subY int
	planes     [3][]uint16
	stride     [3]int
	// Color config of the AV1 sequence header (used when there is no nclx
	// colr property).
	matrix    int
	fullRange bool
	// release, if set, returns the planes to the AV1 decoder's buffer
	// pool; nothing may read them afterwards.
	release func()
}

// done releases p's planes to the decoder's pool (if they came from it).
func (p *planar) done() {
	if p != nil && p.release != nil {
		r := p.release
		p.release = nil
		r()
	}
}

func (p *planar) chromaW() int { return (p.w + p.subX) >> p.subX }
func (p *planar) chromaH() int { return (p.h + p.subY) >> p.subY }

// numPlanes is 1 for monochrome pictures and 3 otherwise.
func (p *planar) numPlanes() int {
	if p.mono {
		return 1
	}
	return 3
}

// valid checks that the planes hold every sample the size implies, so that
// the conversion loops can index without further checks failing.
func (p *planar) valid() bool {
	if p.w <= 0 || p.h <= 0 || p.depth < 8 || p.depth > 16 || p.subX < 0 || p.subX > 1 || p.subY < 0 || p.subY > 1 {
		return false
	}
	for i := 0; i < p.numPlanes(); i++ {
		w, h := p.w, p.h
		if i > 0 {
			w, h = p.chromaW(), p.chromaH()
		}
		if p.stride[i] < w || len(p.planes[i]) < (h-1)*p.stride[i]+w {
			return false
		}
	}
	return true
}

// cropView narrows p to the rectangle (x, y, w, h) without copying. The
// offsets must be multiples of the chroma subsampling; the caller checks.
func (p *planar) cropView(x, y, w, h int) {
	for i := 0; i < p.numPlanes(); i++ {
		px, py := x, y
		if i > 0 {
			px, py = x>>p.subX, y>>p.subY
		}
		p.planes[i] = p.planes[i][py*p.stride[i]+px:]
	}
	p.w, p.h = w, h
}

// Color conversion uses integer arithmetic with fracBits fractional bits:
// every intermediate value stays below 2^30 for bit depths up to 12, so
// int32 suffices (also on 32-bit platforms).
const fracBits = 20

type convMode int

const (
	modeMatrix   convMode = iota // Y'CbCr with Kr, Kb
	modeIdentity                 // GBR (matrix_coefficients 0)
	modeYCgCo                    // matrix_coefficients 8
)

// matrixFor returns the conversion mode and Kr, Kb for an ITU-T H.273
// matrix_coefficients value. Unspecified, reserved and unsupported values
// fall back to BT.601, as libavif (and so Chromium) does.
func matrixFor(mc int) (convMode, float64, float64) {
	switch mc {
	case 0:
		return modeIdentity, 0, 0
	case 1:
		return modeMatrix, 0.2126, 0.0722
	case 4:
		return modeMatrix, 0.30, 0.11
	case 7:
		return modeMatrix, 0.212, 0.087
	case 8:
		return modeYCgCo, 0, 0
	case 9, 10:
		return modeMatrix, 0.2627, 0.0593
	}
	return modeMatrix, 0.299, 0.114
}

func roundI32(f float64) int32 {
	if f < 0 {
		return -int32(-f + 0.5)
	}
	return int32(f + 0.5)
}

// rangeOf returns the black level and the nominal range of luma (and of
// identity-coded chroma) for a bit depth.
func rangeOf(depth int, full bool) (bias, rng float64) {
	if full {
		return 0, float64(int(1)<<depth - 1)
	}
	return float64(int(16) << (depth - 8)), float64(int(219) << (depth - 8))
}

// Sample lookup tables have tabSize entries and are indexed with
// sample&tabMask (no bounds checks in the pixel loops). Entries above the
// bit depth's maximum repeat the maximum's value, so out-of-range samples
// from a non-conformant stream are clamped (up to 4095; larger values
// wrap, which only yields wrong pixels).
const (
	tabSize = 4096
	tabMask = tabSize - 1
)

type levelTab [tabSize]int32

// levelTable maps every sample value of the given depth to 8-bit output
// levels (scaled by 2^fracBits), using bias and range.
func levelTable(depth int, bias, rng float64) *levelTab {
	t := new(levelTab)
	maxV := 1<<depth - 1
	s := 255 / rng * (1 << fracBits)
	for v := range t {
		t[v] = roundI32((float64(min(v, maxV)) - bias) * s)
	}
	return t
}

// clip8 rounds a fixed-point level and clamps it to 0..255 without
// branches.
func clip8(v int32) uint8 {
	v = (v + 1<<(fracBits-1)) >> fracBits
	v &^= v >> 31        // negative: 0
	v |= (255 - v) >> 31 // above 255: all ones
	return uint8(v)
}

// alphaTable maps alpha samples to 8 bits. Limited-range alpha (allowed by
// AVIF 1.0) is expanded to full range, as libavif does.
func alphaTable(depth int, full bool) *[tabSize]uint8 {
	bias, rng := rangeOf(depth, full)
	lt := levelTable(depth, bias, rng)
	t := new([tabSize]uint8)
	for i, v := range lt {
		t[i] = clip8(v)
	}
	return t
}

// convOptions configures toImage.
type convOptions struct {
	matrix    int  // H.273 matrix_coefficients
	fullRange bool // color full_range_flag
	premul    bool // color is premultiplied by alpha ('prem' reference)
	nearest   bool // nearest-neighbour chroma upsampling instead of bilinear
}

// toImage converts a decoded picture (and optional alpha plane, which must
// have the same size) to 8-bit RGB(A): *image.Gray for opaque monochrome,
// *image.RGBA for opaque color, *image.NRGBA with alpha. Chroma is
// upsampled with libavif's bilinear filter (weights 9/16, 3/16, 3/16,
// 1/16 from the nearest four chroma samples, edges replicated), which
// matches libyuv's filtered conversion used by Chromium, or with nearest
// neighbour if o.nearest is set.
func toImage(c *planar, a *planar, o convOptions) image.Image {
	w, h := c.w, c.h
	maxV := (1 << c.depth) - 1
	ybias, yrng := rangeOf(c.depth, o.fullRange)
	yTab := levelTable(c.depth, ybias, yrng)
	var aTab *[tabSize]uint8
	if a != nil {
		aTab = alphaTable(a.depth, a.fullRange)
	}

	if c.mono {
		if a == nil {
			img := image.NewGray(image.Rect(0, 0, w, h))
			for y := 0; y < h; y++ {
				src := c.planes[0][y*c.stride[0] : y*c.stride[0]+w]
				dst := img.Pix[y*img.Stride : y*img.Stride+w]
				for x, v := range src {
					dst[x] = clip8(yTab[v&tabMask])
				}
			}
			return img
		}
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			src := c.planes[0][y*c.stride[0] : y*c.stride[0]+w]
			as := a.planes[0][y*a.stride[0] : y*a.stride[0]+w]
			dst := img.Pix[y*img.Stride : y*img.Stride+4*w]
			for x, v := range src {
				g := clip8(yTab[v&tabMask])
				al := aTab[as[x]&tabMask]
				if o.premul {
					g = unpremul(g, al)
				}
				d := dst[4*x : 4*x+4 : 4*x+4]
				d[0], d[1], d[2], d[3] = g, g, g, al
			}
		}
		return img
	}

	mode, kr, kb := matrixFor(o.matrix)
	kg := 1 - kr - kb
	// Chroma samples arrive scaled by 16 (the sum of the filter weights).
	uvBias := int32(16 << (c.depth - 1))
	_, uvRng := rangeOf(c.depth, o.fullRange)
	if !o.fullRange {
		uvRng = float64(int(224) << (c.depth - 8))
	}
	uvScale := 255 / uvRng / 16 * (1 << fracBits)
	var crR, cbG, crG, cbB, kc int32
	switch mode {
	case modeMatrix:
		crR = roundI32(2 * (1 - kr) * uvScale)
		cbB = roundI32(2 * (1 - kb) * uvScale)
		crG = roundI32(2 * kr * (1 - kr) / kg * uvScale)
		cbG = roundI32(2 * kb * (1 - kb) / kg * uvScale)
	case modeIdentity:
		// Chroma planes carry B and R with the luma range.
		uvBias = int32(16 * ybias)
		kc = roundI32(255 / yrng / 16 * (1 << fracBits))
	case modeYCgCo:
		kc = roundI32(uvScale)
	}

	cw, chh := c.chromaW(), c.chromaH()
	// yTabR is yTab with clip8's rounding constant folded in.
	var yTabR *levelTab
	if mode == modeMatrix && a == nil && (c.subX == 1 && !o.nearest && cw >= 2 || c.subX == 0 && c.subY == 0) {
		yTabR = new(levelTab)
		for i, v := range yTab {
			yTabR[i] = v + 1<<(fracBits-1)
		}
	}
	tU := make([]int32, cw)
	tV := make([]int32, cw)
	rowU := make([]int32, w)
	rowV := make([]int32, w)

	var rgba *image.RGBA
	var nrgba *image.NRGBA
	var pix []byte
	var stride int
	if a == nil {
		rgba = image.NewRGBA(image.Rect(0, 0, w, h))
		pix, stride = rgba.Pix, rgba.Stride
	} else {
		nrgba = image.NewNRGBA(image.Rect(0, 0, w, h))
		pix, stride = nrgba.Pix, nrgba.Stride
	}

	for y := 0; y < h; y++ {
		if yTabR != nil && c.subX == 0 && c.subY == 0 {
			// 4:4:4 Y'CbCr, opaque: no chroma filtering at all.
			convRowMatrix444(pix[y*stride:y*stride+4*w], c.planes[0][y*c.stride[0]:y*c.stride[0]+w],
				c.planes[1][y*c.stride[1]:y*c.stride[1]+w], c.planes[2][y*c.stride[2]:y*c.stride[2]+w],
				yTabR, maxV, uvBias, crR, cbG, crG, cbB)
			continue
		}
		// Vertical step: tU/tV carry weight 4.
		uvJ := y >> c.subY
		if uvJ >= chh {
			uvJ = chh - 1
		}
		adj := uvJ
		if c.subY == 1 && !o.nearest {
			switch {
			case y == 0:
			case y&1 == 1:
				if y != h-1 {
					adj = uvJ + 1
				}
			default:
				adj = uvJ - 1
			}
			if adj >= chh {
				adj = chh - 1
			}
		}
		u0 := c.planes[1][uvJ*c.stride[1] : uvJ*c.stride[1]+cw]
		v0 := c.planes[2][uvJ*c.stride[2] : uvJ*c.stride[2]+cw]
		if adj == uvJ {
			for k := range tU {
				tU[k] = 4 * int32(min(int(u0[k]), maxV))
				tV[k] = 4 * int32(min(int(v0[k]), maxV))
			}
		} else {
			u1 := c.planes[1][adj*c.stride[1] : adj*c.stride[1]+cw]
			v1 := c.planes[2][adj*c.stride[2] : adj*c.stride[2]+cw]
			for k := range tU {
				tU[k] = 3*int32(min(int(u0[k]), maxV)) + int32(min(int(u1[k]), maxV))
				tV[k] = 3*int32(min(int(v0[k]), maxV)) + int32(min(int(v1[k]), maxV))
			}
		}
		if yTabR != nil && c.subX == 1 {
			// The common case (4:2:0 / 4:2:2 Y'CbCr, opaque) with the
			// horizontal step fused into the pixel loop.
			convRowMatrix420(pix[y*stride:y*stride+4*w], c.planes[0][y*c.stride[0]:y*c.stride[0]+w],
				tU, tV, rowU[:cw], yTabR, uvBias, crR, cbG, crG, cbB)
			continue
		}
		// Horizontal step: rowU/rowV carry weight 16.
		if c.subX == 0 {
			for x := 0; x < w; x++ {
				rowU[x] = 4 * tU[x]
				rowV[x] = 4 * tV[x]
			}
		} else if o.nearest {
			for x := 0; x < w; x++ {
				rowU[x] = 4 * tU[x>>1]
				rowV[x] = 4 * tV[x>>1]
			}
		} else {
			// Even x = 2k uses chroma k-1 as its neighbour, odd x = 2k+1
			// uses k+1; clamping to the plane replicates the edges
			// exactly as libavif does (an odd last column is 2k+1 = w-1
			// only when k is the last chroma column).
			for k := 0; k < cw; k++ {
				p, n := max(k-1, 0), min(k+1, cw-1)
				x := 2 * k
				u3, v3 := 3*tU[k], 3*tV[k]
				rowU[x], rowV[x] = u3+tU[p], v3+tV[p]
				if x+1 < w {
					rowU[x+1], rowV[x+1] = u3+tU[n], v3+tV[n]
				}
			}
		}

		ys := c.planes[0][y*c.stride[0] : y*c.stride[0]+w]
		dst := pix[y*stride : y*stride+4*w]
		ru, rv := rowU[:len(ys)], rowV[:len(ys)]
		var as []uint16
		if a != nil {
			as = a.planes[0][y*a.stride[0] : y*a.stride[0]+len(ys)]
		}
		if mode == modeMatrix && as == nil {
			// The common case, kept free of per-pixel branches.
			for x, ysv := range ys {
				yy := yTab[ysv&tabMask]
				u := ru[x] - uvBias
				v := rv[x] - uvBias
				d := dst[:4:4]
				d[0] = clip8(yy + crR*v)
				d[1] = clip8(yy - cbG*u - crG*v)
				d[2] = clip8(yy + cbB*u)
				d[3] = 255
				dst = dst[4:]
			}
			continue
		}
		for x, ysv := range ys {
			yy := yTab[ysv&tabMask]
			u := ru[x] - uvBias
			v := rv[x] - uvBias
			var r, g, b uint8
			switch mode {
			case modeMatrix:
				r = clip8(yy + crR*v)
				g = clip8(yy - cbG*u - crG*v)
				b = clip8(yy + cbB*u)
			case modeIdentity:
				g = clip8(yy)
				b = clip8(u * kc)
				r = clip8(v * kc)
			default: // YCgCo
				cg, co := u*kc, v*kc
				t := yy - cg
				g = clip8(yy + cg)
				b = clip8(t - co)
				r = clip8(t + co)
			}
			d := dst[:4:4]
			dst = dst[4:]
			if as == nil {
				d[0], d[1], d[2], d[3] = r, g, b, 255
				continue
			}
			al := aTab[as[x]&tabMask]
			if o.premul {
				r, g, b = unpremul(r, al), unpremul(g, al), unpremul(b, al)
			}
			d[0], d[1], d[2], d[3] = r, g, b, al
		}
	}
	if rgba != nil {
		return rgba
	}
	return nrgba
}

// convRowMatrix420 converts one row of horizontally subsampled Y'CbCr to
// opaque RGBA: tU/tV are the row's vertically filtered chroma (weight 4,
// len(tU) == (len(ys)+1)/2 >= 2); each luma sample x = 2k takes chroma
// 3*t[k] + t[k-1], x = 2k+1 takes 3*t[k] + t[k+1], with the edges
// replicated (the same arithmetic as toImage's general path). yt is the
// luma level table with the rounding constant of clip8 included.
//
// The chroma terms are linear, so they are multiplied out once per chroma
// sample (crR*tV, cbG*tU+crG*tV, cbB*tU; tU and tV are overwritten, gk is
// scratch of the same length) and only added per pixel: crR*(3a+b-bias) =
// 3*crR*a + crR*b - crR*bias exactly (no term overflows int32).
func convRowMatrix420(dst []byte, ys []uint16, tU, tV, gk []int32, yt *levelTab, uvBias, crR, cbG, crG, cbB int32) {
	cw := len(tU)
	if len(tV) < cw || len(gk) < cw || cw < 2 || len(ys) > 2*cw || len(ys) < 2*cw-1 || len(dst) < 4*len(ys) {
		return
	}
	bk, rk := tU[:cw], tV[:cw]
	gk = gk[:cw]
	for k := range bk {
		u, v := bk[k], rk[k]
		gk[k] = cbG*u + crG*v
		bk[k] = cbB * u
		rk[k] = crR * v
	}
	rC, gC, bC := -crR*uvBias, (cbG+crG)*uvBias, -cbB*uvBias
	px := func(d []byte, ysv uint16, r, g, b int32) {
		yy := yt[ysv&tabMask]
		binary.LittleEndian.PutUint32(d, uint32(clipR(yy+r))|uint32(clipR(yy-g))<<8|uint32(clipR(yy+b))<<16|0xff000000)
	}
	// k = 0: the left neighbour is k itself.
	px(dst, ys[0], 4*rk[0]+rC, 4*gk[0]-gC, 4*bk[0]+bC)
	px(dst[4:], ys[1], 3*rk[0]+rk[1]+rC, 3*gk[0]+gk[1]-gC, 3*bk[0]+bk[1]+bC)
	for k := 1; k < cw-1; k++ {
		r3, g3, b3 := 3*rk[k]+rC, 3*gk[k]-gC, 3*bk[k]+bC
		y2 := ys[2*k : 2*k+2 : 2*k+2]
		d := dst[8*k : 8*k+8 : 8*k+8]
		px(d, y2[0], r3+rk[k-1], g3+gk[k-1], b3+bk[k-1])
		px(d[4:], y2[1], r3+rk[k+1], g3+gk[k+1], b3+bk[k+1])
	}
	// k = cw-1: the right neighbour is k itself; x = 2k+1 may be past
	// the end (odd width).
	k := cw - 1
	r3, g3, b3 := 3*rk[k]+rC, 3*gk[k]-gC, 3*bk[k]+bC
	px(dst[8*k:], ys[2*k], r3+rk[k-1], g3+gk[k-1], b3+bk[k-1])
	if 2*k+1 < len(ys) {
		px(dst[8*k+4:], ys[2*k+1], r3+rk[k], g3+gk[k], b3+bk[k])
	}
}

// convRowMatrix444 converts one row of 4:4:4 Y'CbCr to opaque RGBA with
// the arithmetic of toImage's general path (chroma weight 16, samples
// clamped to maxV); yt includes clip8's rounding constant.
func convRowMatrix444(dst []byte, ys, us, vs []uint16, yt *levelTab, maxV int, uvBias, crR, cbG, crG, cbB int32) {
	n := len(ys)
	if len(us) < n || len(vs) < n || len(dst) < 4*n {
		return
	}
	us, vs, dst = us[:n], vs[:n], dst[:4*n]
	mv := uint16(maxV)
	for x, ysv := range ys {
		yy := yt[ysv&tabMask]
		u := 16*int32(min(us[x], mv)) - uvBias
		v := 16*int32(min(vs[x], mv)) - uvBias
		binary.LittleEndian.PutUint32(dst[4*x:],
			uint32(clipR(yy+crR*v))|uint32(clipR(yy-cbG*u-crG*v))<<8|uint32(clipR(yy+cbB*u))<<16|0xff000000)
	}
}

// clipR is clip8 for a value that already includes the rounding constant.
// It looks the clamped level up in clampTab: the matrix conversions keep
// v >> fracBits within [-294, 554] (luma levels -18.6 .. 278.4 plus at most
// 1.881 * 145.8 for a chroma term, the largest Kb/Kr of matrixFor), well
// inside the table's -clampOff .. 1023-clampOff.
func clipR(v int32) uint8 {
	return clampTab[((v>>fracBits)+clampOff)&1023]
}

const clampOff = 400

// clampTab[i] is Clip3(0, 255, i - clampOff).
var clampTab = func() (t [1024]uint8) {
	for i := range t {
		t[i] = uint8(min(max(i-clampOff, 0), 255))
	}
	return t
}()

// unpremul divides a premultiplied 8-bit component by alpha.
func unpremul(c, a uint8) uint8 {
	switch a {
	case 255:
		return c
	case 0:
		return 0
	}
	v := (uint32(c)*255 + uint32(a)/2) / uint32(a)
	if v > 255 {
		v = 255
	}
	return uint8(v)
}
