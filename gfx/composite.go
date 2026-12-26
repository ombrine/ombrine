package gfx

import (
	"encoding/binary"
	"math"
)

// CompositeOp is a Porter-Duff operator or a blend mode (canvas
// globalCompositeOperation / CSS mix-blend-mode).
type CompositeOp int

const (
	SourceOver CompositeOp = iota
	SourceIn
	SourceOut
	SourceAtop
	DestinationOver
	DestinationIn
	DestinationOut
	DestinationAtop
	Lighter
	Copy
	Xor
	Multiply
	Screen
	Overlay
	Darken
	Lighten
	ColorDodge
	ColorBurn
	HardLight
	SoftLight
	Difference
	Exclusion
	Hue
	Saturation
	Color
	Luminosity
	Clear // not a canvas operator; used by ClearRect
	numOps
)

var opNames = [...]string{
	"source-over", "source-in", "source-out", "source-atop",
	"destination-over", "destination-in", "destination-out", "destination-atop",
	"lighter", "copy", "xor",
	"multiply", "screen", "overlay", "darken", "lighten", "color-dodge", "color-burn",
	"hard-light", "soft-light", "difference", "exclusion", "hue", "saturation", "color", "luminosity",
	"clear",
}

// String returns the canvas name of the operator.
func (op CompositeOp) String() string {
	if op >= 0 && int(op) < len(opNames) {
		return opNames[op]
	}
	return "unknown"
}

// ParseCompositeOp maps a canvas globalCompositeOperation / CSS blend mode
// name ("normal" = source-over, "plus-lighter" = lighter) to an operator.
func ParseCompositeOp(s string) (CompositeOp, bool) {
	switch s {
	case "normal":
		return SourceOver, true
	case "plus-lighter":
		return Lighter, true
	case "clear":
		return 0, false // not exposed to canvas
	}
	for i, n := range opNames {
		if n == s {
			return CompositeOp(i), true
		}
	}
	return 0, false
}

// IsBlendMode reports whether op is a separable/non-separable blend mode.
func (op CompositeOp) IsBlendMode() bool { return op >= Multiply && op <= Luminosity }

// Unbounded reports whether op affects destination pixels where the source
// is transparent (canvas clears those within the clip).
func (op CompositeOp) Unbounded() bool {
	switch op {
	case SourceIn, SourceOut, DestinationIn, DestinationAtop, Copy:
		return true
	}
	return false
}

// div255 computes round(x/255) for x in [0, 255*255].
func div255(x uint32) uint32 {
	x += 128
	return (x + (x >> 8)) >> 8
}

// ---- integer source-over fast paths ----

// SWAR helpers: a pixel's 4 channels in 16-bit lanes of a uint64.
const laneMask = 0x00FF00FF00FF00FF

func unpack4(p []uint8) uint64 {
	return uint64(p[0]) | uint64(p[1])<<16 | uint64(p[2])<<32 | uint64(p[3])<<48
}

func pack4(p []uint8, x uint64) {
	p[0], p[1], p[2], p[3] = uint8(x), uint8(x>>16), uint8(x>>32), uint8(x>>48)
}

// mul4 returns round(x*a/255) per lane (lanes and a in [0,255]).
func mul4(x, a uint64) uint64 {
	t := x*a + 0x0080008000800080
	return ((t + ((t >> 8) & laneMask)) >> 8) & laneMask
}

// fillSolid writes the color c to every pixel of dst (len multiple of 4).
func fillSolid(dst []uint8, c premul) {
	if len(dst) < 4 {
		return
	}
	dst[0], dst[1], dst[2], dst[3] = c[0], c[1], c[2], c[3]
	for n := 4; n < len(dst); n *= 2 {
		copy(dst[n:], dst[:n])
	}
}

// srcOverSolid composites a solid premultiplied color with per-pixel
// coverage m (nil = full) into dst (n pixels).
func srcOverSolid(dst []uint8, c premul, m []uint8, n int) {
	ca := uint64(c[3])
	s := unpack4(c[:])
	if m == nil {
		if ca == 255 {
			fillSolid(dst[:4*n], c)
			return
		}
		srcOverSolidRun(dst, c, n)
		return
	}
	m = m[:n]
	for i := 0; i < n; i++ {
		cov := uint64(m[i])
		if cov == 0 {
			continue
		}
		if cov == 255 {
			// a run of full coverage (the inside of a rectangle or clip)
			j := run255(m, i+1)
			if ca == 255 {
				fillSolid(dst[4*i:4*j], c)
			} else {
				srcOverSolidRun(dst[4*i:4*j], c, j-i)
			}
			i = j - 1
			continue
		}
		d := dst[4*i : 4*i+4 : 4*i+4]
		sc := s
		if cov != 255 {
			sc = mul4(s, cov)
		}
		pack4(d, sc+mul4(unpack4(d), 255-(sc>>48)))
	}
}

// run255 returns the end of the run of 255s in m starting at i, scanning
// eight bytes at a time.
func run255(m []uint8, i int) int {
	for i+8 <= len(m) && binary.LittleEndian.Uint64(m[i:]) == ^uint64(0) {
		i += 8
	}
	for i < len(m) && m[i] == 255 {
		i++
	}
	return i
}

// srcOverSolidRun composites the translucent premultiplied color c over n
// pixels at full coverage, two pixels per 64-bit step (the arithmetic of
// mul4: 16-bit lanes holding red/blue and green/alpha of two pixels).
func srcOverSolidRun(dst []uint8, c premul, n int) {
	dst = dst[:4*n]
	ia := uint64(255 - c[3])
	if c[0] > c[3] || c[1] > c[3] || c[2] > c[3] {
		// not premultiplied: a lane could carry into its neighbor
		s := unpack4(c[:])
		for i := 0; i < n; i++ {
			d := dst[4*i : 4*i+4 : 4*i+4]
			pack4(d, s+mul4(unpack4(d), ia))
		}
		return
	}
	s1 := uint64(binary.LittleEndian.Uint32(c[:]))
	s2 := s1 | s1<<32
	i := 0
	for ; i+8 <= len(dst); i += 8 {
		v := binary.LittleEndian.Uint64(dst[i:])
		rb := (v&laneMask)*ia + 0x0080008000800080
		rb = ((rb + ((rb >> 8) & laneMask)) >> 8) & laneMask
		ag := ((v>>8)&laneMask)*ia + 0x0080008000800080
		ag = ((ag + ((ag >> 8) & laneMask)) >> 8) & laneMask
		// s + d×(1-sa) ≤ 255 per channel for a premultiplied s: no carries
		binary.LittleEndian.PutUint64(dst[i:], (rb|ag<<8)+s2)
	}
	if i < len(dst) {
		d := dst[i : i+4 : i+4]
		pack4(d, unpack4(c[:])+mul4(unpack4(d), ia))
	}
}

// srcOverSpan composites per-pixel premultiplied source colors.
func srcOverSpan(dst, src []uint8, m []uint8, n int) {
	if n <= 0 {
		return
	}
	dst, src = dst[:4*n], src[:4*n]
	if m == nil {
		const alphaMask64 = 0xFF000000FF000000
		for i := 0; i < n; i++ {
			sv := binary.LittleEndian.Uint32(src[4*i:])
			sa := sv >> 24
			if sa == 255 && spanRuns {
				// a run of opaque pixels is copied (8 pixels per SWAR step)
				j := i + 1
				for j+8 <= n {
					p := src[4*j : 4*j+32 : 4*j+32]
					v0 := binary.LittleEndian.Uint64(p[0:8])
					v1 := binary.LittleEndian.Uint64(p[8:16])
					v2 := binary.LittleEndian.Uint64(p[16:24])
					v3 := binary.LittleEndian.Uint64(p[24:32])
					if (v0&v1&v2&v3)&alphaMask64 != alphaMask64 {
						break
					}
					j += 8
				}
				for j+2 <= n && binary.LittleEndian.Uint64(src[4*j:])&alphaMask64 == alphaMask64 {
					j += 2
				}
				for j < n && src[4*j+3] == 255 {
					j++
				}
				copy(dst[4*i:4*j], src[4*i:4*j])
				i = j - 1
				continue
			}
			if sv == 0 {
				continue
			}
			r := spread4(sv) + mul4(spread4(binary.LittleEndian.Uint32(dst[4*i:])), uint64(255-sa))
			// guard against invalid (non-premultiplied) sources overflowing a lane
			if r&0xFF00FF00FF00FF00 != 0 {
				r = clampLanes(r)
			}
			binary.LittleEndian.PutUint32(dst[4*i:], gather4(r))
		}
		return
	}
	m = m[:n]
	for i := 0; i < n; {
		cv := m[i]
		if cv == 255 {
			// a run of full coverage (the inside of a rectangle, image or
			// clip): as without a mask (same arithmetic)
			j := run255(m, i+1)
			if j-i >= 8 && spanRuns {
				srcOverSpan(dst[4*i:4*j], src[4*i:4*j], nil, j-i)
				i = j
				continue
			}
			for ; i < j; i++ {
				srcOverPix(dst[4*i:4*i+4:4*i+4], src[4*i:4*i+4:4*i+4], 255)
			}
			continue
		}
		if cv != 0 {
			srcOverPix(dst[4*i:4*i+4:4*i+4], src[4*i:4*i+4:4*i+4], cv)
		}
		i++
	}
}

// spanRuns enables the run fast paths of srcOverSpan (copies of opaque
// runs, the unmasked loop for full coverage).
var spanRuns = true

// srcOverPix composites the premultiplied pixel s over d with coverage cv.
func srcOverPix(d, sp []uint8, cv uint8) {
	s := unpack4(sp)
	if cv != 255 {
		s = mul4(s, uint64(cv))
	}
	if s == 0 {
		return
	}
	sa := s >> 48
	if sa == 255 {
		pack4(d, s)
		return
	}
	r := s + mul4(unpack4(d), 255-sa)
	if r&0xFF00FF00FF00FF00 != 0 {
		r = clampLanes(r)
	}
	pack4(d, r)
}

// spread4 is unpack4 of a little-endian 32-bit pixel.
func spread4(v uint32) uint64 {
	x := uint64(v)
	x = (x | x<<16) & 0x0000FFFF0000FFFF
	return (x | x<<8) & laneMask
}

// gather4 is the inverse of spread4 (lanes in [0,255]).
func gather4(x uint64) uint32 {
	x = (x | x>>8) & 0x0000FFFF0000FFFF
	return uint32(x | x>>16)
}

func clampLanes(x uint64) uint64 {
	var out uint64
	for k := 0; k < 4; k++ {
		v := (x >> (16 * k)) & 0xFFFF
		if v > 255 {
			v = 255
		}
		out |= v << (16 * k)
	}
	return out
}

func min32(a, b uint32) uint32 {
	if a < b {
		return a
	}
	return b
}

// ---- general float kernels ----

type fpix [4]float32 // premultiplied, 0..1

const inv255 = 1.0 / 255

func loadPix(p []uint8) fpix {
	return fpix{float32(p[0]) * inv255, float32(p[1]) * inv255, float32(p[2]) * inv255, float32(p[3]) * inv255}
}

func storePix(p []uint8, c fpix) {
	for k := 0; k < 4; k++ {
		v := c[k]*255 + 0.5
		if v <= 0 {
			p[k] = 0
		} else if v >= 255 {
			p[k] = 255
		} else {
			p[k] = uint8(v)
		}
	}
	// keep premultiplied invariant
	if p[0] > p[3] {
		p[0] = p[3]
	}
	if p[1] > p[3] {
		p[1] = p[3]
	}
	if p[2] > p[3] {
		p[2] = p[3]
	}
}

// compositeF applies op to premultiplied source s over destination d.
func compositeF(op CompositeOp, s, d fpix) fpix {
	sa, da := s[3], d[3]
	var fa, fb float32
	switch op {
	case SourceOver:
		fa, fb = 1, 1-sa
	case SourceIn:
		fa, fb = da, 0
	case SourceOut:
		fa, fb = 1-da, 0
	case SourceAtop:
		fa, fb = da, 1-sa
	case DestinationOver:
		fa, fb = 1-da, 1
	case DestinationIn:
		fa, fb = 0, sa
	case DestinationOut:
		fa, fb = 0, 1-sa
	case DestinationAtop:
		fa, fb = 1-da, sa
	case Copy:
		fa, fb = 1, 0
	case Xor:
		fa, fb = 1-da, 1-sa
	case Clear:
		return fpix{}
	case Lighter:
		var r fpix
		for k := 0; k < 4; k++ {
			r[k] = s[k] + d[k]
			if r[k] > 1 {
				r[k] = 1
			}
		}
		return r
	default:
		return blendF(op, s, d)
	}
	return fpix{s[0]*fa + d[0]*fb, s[1]*fa + d[1]*fb, s[2]*fa + d[2]*fb, sa*fa + da*fb}
}

// blendF implements W3C Compositing: co = cs(1-ab) + cb(1-as) + as·ab·B(Cb,Cs).
func blendF(op CompositeOp, s, d fpix) fpix {
	sa, da := s[3], d[3]
	if sa == 0 {
		return d
	}
	if da == 0 {
		return s
	}
	// unpremultiply
	cs := [3]float32{s[0] / sa, s[1] / sa, s[2] / sa}
	cb := [3]float32{d[0] / da, d[1] / da, d[2] / da}
	var b [3]float32
	switch op {
	case Hue, Saturation, Color, Luminosity:
		b = blendNonSep(op, cb, cs)
	default:
		for k := 0; k < 3; k++ {
			b[k] = blendSep(op, cb[k], cs[k])
		}
	}
	var r fpix
	for k := 0; k < 3; k++ {
		r[k] = s[k]*(1-da) + d[k]*(1-sa) + sa*da*b[k]
	}
	r[3] = sa + da - sa*da
	return r
}

func blendSep(op CompositeOp, cb, cs float32) float32 {
	switch op {
	case Multiply:
		return cb * cs
	case Screen:
		return cb + cs - cb*cs
	case Overlay:
		return hardLight(cs, cb)
	case Darken:
		return float32(math.Min(float64(cb), float64(cs)))
	case Lighten:
		return float32(math.Max(float64(cb), float64(cs)))
	case ColorDodge:
		if cb == 0 {
			return 0
		}
		if cs >= 1 {
			return 1
		}
		v := cb / (1 - cs)
		if v > 1 {
			return 1
		}
		return v
	case ColorBurn:
		if cb >= 1 {
			return 1
		}
		if cs <= 0 {
			return 0
		}
		v := (1 - cb) / cs
		if v > 1 {
			return 0
		}
		return 1 - v
	case HardLight:
		return hardLight(cb, cs)
	case SoftLight:
		if cs <= 0.5 {
			return cb - (1-2*cs)*cb*(1-cb)
		}
		var dd float32
		if cb <= 0.25 {
			dd = ((16*cb-12)*cb + 4) * cb
		} else {
			dd = float32(math.Sqrt(float64(cb)))
		}
		return cb + (2*cs-1)*(dd-cb)
	case Difference:
		if cb > cs {
			return cb - cs
		}
		return cs - cb
	case Exclusion:
		return cb + cs - 2*cb*cs
	}
	return cs
}

// hardLight(cb, cs) per spec.
func hardLight(cb, cs float32) float32 {
	if cs <= 0.5 {
		return cb * 2 * cs
	}
	s2 := 2*cs - 1
	return cb + s2 - cb*s2
}

func lum(c [3]float32) float32 { return 0.3*c[0] + 0.59*c[1] + 0.11*c[2] }

func clipColor(c [3]float32) [3]float32 {
	l := lum(c)
	n := min3(c[0], c[1], c[2])
	x := max3(c[0], c[1], c[2])
	if n < 0 && l-n != 0 {
		for k := range c {
			c[k] = l + (c[k]-l)*l/(l-n)
		}
	}
	if x > 1 && x-l != 0 {
		for k := range c {
			c[k] = l + (c[k]-l)*(1-l)/(x-l)
		}
	}
	return c
}

func setLum(c [3]float32, l float32) [3]float32 {
	d := l - lum(c)
	return clipColor([3]float32{c[0] + d, c[1] + d, c[2] + d})
}

func sat(c [3]float32) float32 { return max3(c[0], c[1], c[2]) - min3(c[0], c[1], c[2]) }

func setSat(c [3]float32, s float32) [3]float32 {
	// indices of max, mid, min
	imax, imid, imin := 0, 1, 2
	if c[imax] < c[imid] {
		imax, imid = imid, imax
	}
	if c[imid] < c[imin] {
		imid, imin = imin, imid
	}
	if c[imax] < c[imid] {
		imax, imid = imid, imax
	}
	var r [3]float32
	if c[imax] > c[imin] {
		r[imid] = (c[imid] - c[imin]) * s / (c[imax] - c[imin])
		r[imax] = s
	}
	r[imin] = 0
	return r
}

func blendNonSep(op CompositeOp, cb, cs [3]float32) [3]float32 {
	switch op {
	case Hue:
		return setLum(setSat(cs, sat(cb)), lum(cb))
	case Saturation:
		return setLum(setSat(cb, sat(cs)), lum(cb))
	case Color:
		return setLum(cs, lum(cb))
	default: // Luminosity
		return setLum(cb, lum(cs))
	}
}

func min3(a, b, c float32) float32 {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}

func max3(a, b, c float32) float32 {
	if b > a {
		a = b
	}
	if c > a {
		a = c
	}
	return a
}

// blendBounded composites n pixels for a bounded operator: out =
// lerp(d, op(s, d), m) with m the combined coverage (nil = full). src is the
// per-pixel source (nil → solid).
func blendBounded(op CompositeOp, dst []uint8, solid premul, src []uint8, m []uint8, n int) {
	if op == SourceOver {
		if src == nil {
			srcOverSolid(dst, solid, m, n)
		} else {
			srcOverSpan(dst, src, m, n)
		}
		return
	}
	if op == Clear {
		clearSpan(dst, m, n)
		return
	}
	blendGeneric(op, dst, solid, src, m, n)
}

// clearSpan applies the Clear operator: runs of full coverage are zeroed
// directly, partial coverage goes through the generic blend.
func clearSpan(dst []uint8, m []uint8, n int) {
	if m == nil {
		clear(dst[:4*n])
		return
	}
	m = m[:n]
	for i := 0; i < n; {
		switch m[i] {
		case 0:
			i++
		case 255:
			j := run255(m, i+1)
			clear(dst[4*i : 4*j])
			i = j
		default:
			blendGeneric(Clear, dst[4*i:4*i+4], premul{}, nil, m[i:i+1], 1)
			i++
		}
	}
}

// blendGeneric is blendBounded for any operator, in floating point.
func blendGeneric(op CompositeOp, dst []uint8, solid premul, src []uint8, m []uint8, n int) {
	sp := loadPix(solid[:])
	for i := 0; i < n; i++ {
		cov := float32(1)
		if m != nil {
			if m[i] == 0 {
				continue
			}
			cov = float32(m[i]) * inv255
		}
		if src != nil {
			sp = loadPix(src[4*i:])
		}
		dp := dst[4*i : 4*i+4 : 4*i+4]
		d := loadPix(dp)
		r := compositeF(op, sp, d)
		if cov < 1 {
			for k := 0; k < 4; k++ {
				r[k] = d[k] + (r[k]-d[k])*cov
			}
		}
		storePix(dp, r)
	}
}

// blendUnbounded composites n pixels for any operator with canvas
// semantics: s' = s·cov, r = op(s', d), out = lerp(d, r, clip). cov/clip nil
// mean full coverage.
func blendUnbounded(op CompositeOp, dst []uint8, solid premul, src []uint8, cov, clip []uint8, n int) {
	if op == Copy && src != nil && cov == nil && n > 0 {
		if clip == nil {
			copy(dst[:4*n], src[:4*n])
			return
		}
		_ = clip[n-1]
		_ = src[4*n-1]
		_ = dst[4*n-1]
		for i := 0; i < n; i++ {
			c := clip[i]
			if c == 0 {
				continue
			}
			o := 4 * i
			if c == 255 {
				dst[o], dst[o+1], dst[o+2], dst[o+3] = src[o], src[o+1], src[o+2], src[o+3]
				continue
			}
			ic := uint32(255 - c)
			cu := uint32(c)
			dst[o] = uint8(div255(uint32(src[o])*cu + uint32(dst[o])*ic))
			dst[o+1] = uint8(div255(uint32(src[o+1])*cu + uint32(dst[o+1])*ic))
			dst[o+2] = uint8(div255(uint32(src[o+2])*cu + uint32(dst[o+2])*ic))
			dst[o+3] = uint8(div255(uint32(src[o+3])*cu + uint32(dst[o+3])*ic))
		}
		return
	}
	sp0 := loadPix(solid[:])
	for i := 0; i < n; i++ {
		cl := float32(1)
		if clip != nil {
			if clip[i] == 0 {
				continue
			}
			cl = float32(clip[i]) * inv255
		}
		sp := sp0
		if src != nil {
			sp = loadPix(src[4*i:])
		}
		if cov != nil {
			c := float32(cov[i]) * inv255
			for k := 0; k < 4; k++ {
				sp[k] *= c
			}
		}
		dp := dst[4*i : 4*i+4 : 4*i+4]
		d := loadPix(dp)
		r := compositeF(op, sp, d)
		if cl < 1 {
			for k := 0; k < 4; k++ {
				r[k] = d[k] + (r[k]-d[k])*cl
			}
		}
		storePix(dp, r)
	}
}
