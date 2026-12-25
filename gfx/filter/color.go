package filter

import (
	"image"
	"math"
)

// IsIdentityMatrix reports whether m is effectively the identity color matrix.
func IsIdentityMatrix(m [20]float64) bool {
	for i, v := range m {
		if !(math.Abs(v-IdentityMatrix[i]) <= 1e-9) {
			return false
		}
	}
	return true
}

// MatrixInUnitCube reports whether m maps every color in [0,1]^4 into [0,1]^4
// without clamping, so a following color matrix can be composed with m without
// changing the result.
func MatrixInUnitCube(m [20]float64) bool {
	for row := 0; row < 4; row++ {
		off := m[row*5+4]
		if off != off || math.IsInf(off, 0) {
			return false
		}
		lo, hi := off, off
		for col := 0; col < 4; col++ {
			v := m[row*5+col]
			if v != v || math.IsInf(v, 0) {
				return false
			}
			if v < 0 {
				lo += v
			} else {
				hi += v
			}
		}
		if lo < -1e-9 || hi > 1+1e-9 {
			return false
		}
	}
	return true
}

// MulColorMatrix returns the 4x5 affine color matrix applying a then b (b * a).
func MulColorMatrix(b, a [20]float64) [20]float64 {
	var out [20]float64
	for r := 0; r < 4; r++ {
		br := r * 5
		for c := 0; c < 4; c++ {
			out[br+c] = b[br]*a[c] + b[br+1]*a[5+c] + b[br+2]*a[10+c] + b[br+3]*a[15+c]
		}
		out[br+4] = b[br]*a[4] + b[br+1]*a[9] + b[br+2]*a[14] + b[br+3]*a[19] + b[br+4]
	}
	return out
}

func sanitizeMatrix(m [20]float64) [20]float64 {
	for i, v := range m {
		if v != v || math.IsInf(v, 0) {
			m[i] = 0
		}
	}
	return m
}

// ColorMatrix implements feColorMatrix with a full 4x5 row-major matrix.
// The matrix is applied to unpremultiplied components in [0,1] (the fifth
// column is an offset in the same [0,1] scale); results are clamped and
// re-premultiplied. Transparent pixels (including those outside src) are
// processed too, so an alpha offset can make them visible.
func ColorMatrix(src *image.RGBA, r image.Rectangle, m [20]float64) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() {
		return dst
	}
	m = sanitizeMatrix(m)
	if IsIdentityMatrix(m) {
		copyRegion(dst, src)
		return dst
	}
	applyColorMatrix(dst, src, r, m)
	return dst
}

// ColorMatrixInPlace applies ColorMatrix m directly to img in place.
func ColorMatrixInPlace(img *image.RGBA, m [20]float64) {
	if img == nil || img.Rect.Empty() {
		return
	}
	m = sanitizeMatrix(m)
	if IsIdentityMatrix(m) {
		return
	}
	applyColorMatrix(img, img, img.Rect, m)
}

func applyColorMatrix(dst, src *image.RGBA, r image.Rectangle, m [20]float64) {
	applyFloat := func(cr, cg, cb, ca float64) (uint8, uint8, uint8, uint8) {
		nr := m[0]*cr + m[1]*cg + m[2]*cb + m[3]*ca + m[4]
		ng := m[5]*cr + m[6]*cg + m[7]*cb + m[8]*ca + m[9]
		nb := m[10]*cr + m[11]*cg + m[12]*cb + m[13]*ca + m[14]
		na := m[15]*cr + m[16]*cg + m[17]*cb + m[18]*ca + m[19]
		return premul8(nr, ng, nb, na)
	}
	tr, tg, tb, ta := applyFloat(0, 0, 0, 0)
	if src == nil || r.Intersect(src.Rect).Empty() {
		if ta != 0 {
			fillRGBA(dst, r, tr, tg, tb, ta)
		} else if dst == src {
			clearRGBA(dst, r)
		}
		return
	}
	in := r.Intersect(src.Rect)
	if ta != 0 && in != r {
		fillRGBA(dst, r, tr, tg, tb, ta)
	}

	scaleAlpha := m[15] == 0 && m[16] == 0 && m[17] == 0 && m[19] == 0 && m[18] >= 0 && m[18] <= 1
	identityAlpha := scaleAlpha && m[18] == 1
	alphaScaleOnly := scaleAlpha &&
		m[0] == 1 && m[1] == 0 && m[2] == 0 && m[3] == 0 && m[4] == 0 &&
		m[5] == 0 && m[6] == 1 && m[7] == 0 && m[8] == 0 && m[9] == 0 &&
		m[10] == 0 && m[11] == 0 && m[12] == 1 && m[13] == 0 && m[14] == 0

	runRows := func(fn func(y0, y1 int)) {
		h := in.Dy()
		if in.Dx()*h*4 < parallelMin {
			fn(in.Min.Y, in.Max.Y)
		} else {
			parallelFor(h, max(1, parallelMin/(4*in.Dx())), func(lo, hi int) {
				fn(in.Min.Y+lo, in.Min.Y+hi)
			})
		}
	}

	// Zero alpha scaling clears all output pixels regardless of RGB terms.
	if scaleAlpha && m[18] == 0 {
		if dst == src {
			clearRGBA(dst, in)
		}
		return
	}

	// Fast path 1: pure opacity(a) scaling.
	if alphaScaleOnly {
		scale := m[18]
		var aLUT [256]uint8
		for i := 0; i < 256; i++ {
			aLUT[i] = uint8(float64(i)*scale + 0.5)
		}
		f := uint32(math.Round(scale * 65536))
		runRows(func(y0, y1 int) {
			n := in.Dx() * 4
			for y := y0; y < y1; y++ {
				sp := src.Pix[src.PixOffset(in.Min.X, y) : src.PixOffset(in.Min.X, y)+n]
				dp := dst.Pix[dst.PixOffset(in.Min.X, y) : dst.PixOffset(in.Min.X, y)+n]
				for i := 0; i < n; i += 4 {
					pa := sp[i+3]
					if pa == 0 {
						dp[i], dp[i+1], dp[i+2], dp[i+3] = 0, 0, 0, 0
						continue
					}
					na := aLUT[pa]
					nr := uint8((uint32(sp[i])*f + 32768) >> 16)
					ng := uint8((uint32(sp[i+1])*f + 32768) >> 16)
					nb := uint8((uint32(sp[i+2])*f + 32768) >> 16)
					dp[i], dp[i+1], dp[i+2], dp[i+3] = min(nr, na), min(ng, na), min(nb, na), na
				}
			}
		})
		return
	}

	// Fast path 2: diagonal RGB + optional offset, identity alpha
	// (brightness, contrast, invert, fused brightness+invert).
	diagRGB := identityAlpha &&
		m[1] == 0 && m[2] == 0 && m[3] == 0 &&
		m[5] == 0 && m[7] == 0 && m[8] == 0 &&
		m[10] == 0 && m[11] == 0 && m[13] == 0
	if diagRGB {
		var lr, lg, lb [256]uint8
		for i := 0; i < 256; i++ {
			c := float64(i) / 255
			lr[i] = to8(m[0]*c + m[4])
			lg[i] = to8(m[6]*c + m[9])
			lb[i] = to8(m[12]*c + m[14])
		}
		zeroOff := m[4] == 0 && m[9] == 0 && m[14] == 0
		if zeroOff && m[0] >= 0 && m[6] >= 0 && m[12] >= 0 {
			// Pure non-negative channel scaling (brightness): clamp(k*p, 0, a)
			// equals min(lut[p], a) for every alpha.
			runRows(func(y0, y1 int) {
				n := in.Dx() * 4
				for y := y0; y < y1; y++ {
					sp := src.Pix[src.PixOffset(in.Min.X, y) : src.PixOffset(in.Min.X, y)+n]
					dp := dst.Pix[dst.PixOffset(in.Min.X, y) : dst.PixOffset(in.Min.X, y)+n]
					for i := 0; i < n; i += 4 {
						pa := sp[i+3]
						if pa == 255 {
							dp[i], dp[i+1], dp[i+2], dp[i+3] = lr[sp[i]], lg[sp[i+1]], lb[sp[i+2]], 255
						} else if pa == 0 {
							dp[i], dp[i+1], dp[i+2], dp[i+3] = 0, 0, 0, 0
						} else {
							dp[i] = min(lr[min(sp[i], pa)], pa)
							dp[i+1] = min(lg[min(sp[i+1], pa)], pa)
							dp[i+2] = min(lb[min(sp[i+2], pa)], pa)
							dp[i+3] = pa
						}
					}
				}
			})
			return
		}
		// Diagonal with offsets (contrast, invert): LUT for opaque, fixed-point
		// for semi-transparent when coefficients fit int32 without overflow.
		maxAbs := max(math.Abs(m[0]), max(math.Abs(m[6]), max(math.Abs(m[12]),
			max(math.Abs(m[4]), max(math.Abs(m[9]), math.Abs(m[14]))))))
		if maxAbs <= 64 {
			sr, sg, sb := int32(math.Round(m[0]*16384)), int32(math.Round(m[6]*16384)), int32(math.Round(m[12]*16384))
			or, og, ob := int32(math.Round(m[4]*16384)), int32(math.Round(m[9]*16384)), int32(math.Round(m[14]*16384))
			runRows(func(y0, y1 int) {
				n := in.Dx() * 4
				for y := y0; y < y1; y++ {
					sp := src.Pix[src.PixOffset(in.Min.X, y) : src.PixOffset(in.Min.X, y)+n]
					dp := dst.Pix[dst.PixOffset(in.Min.X, y) : dst.PixOffset(in.Min.X, y)+n]
					for i := 0; i < n; i += 4 {
						pa := sp[i+3]
						if pa == 255 {
							dp[i], dp[i+1], dp[i+2], dp[i+3] = lr[sp[i]], lg[sp[i+1]], lb[sp[i+2]], 255
						} else if pa == 0 {
							dp[i], dp[i+1], dp[i+2], dp[i+3] = 0, 0, 0, 0
						} else {
							a := int32(pa)
							pr, pg, pb := int32(min(sp[i], pa)), int32(min(sp[i+1], pa)), int32(min(sp[i+2], pa))
							dp[i] = clampI32((sr*pr+or*a+8192)>>14, a)
							dp[i+1] = clampI32((sg*pg+og*a+8192)>>14, a)
							dp[i+2] = clampI32((sb*pb+ob*a+8192)>>14, a)
							dp[i+3] = pa
						}
					}
				}
			})
			return
		}
	}

	// Fast path 3: general 3x3 RGB + optional offset, no alpha-to-RGB coupling,
	// identity alpha (saturate, grayscale, sepia, hue-rotate, composed matrices).
	// Operates directly on premultiplied pixels in Q14 fixed-point: no division.
	if identityAlpha && m[3] == 0 && m[8] == 0 && m[13] == 0 {
		maxAbs := 0.0
		for _, idx := range [12]int{0, 1, 2, 4, 5, 6, 7, 9, 10, 11, 12, 14} {
			if v := math.Abs(m[idx]); v > maxAbs {
				maxAbs = v
			}
		}
		if maxAbs <= 64 {
			c0, c1, c2, c4 := int32(math.Round(m[0]*16384)), int32(math.Round(m[1]*16384)), int32(math.Round(m[2]*16384)), int32(math.Round(m[4]*16384))
			c5, c6, c7, c9 := int32(math.Round(m[5]*16384)), int32(math.Round(m[6]*16384)), int32(math.Round(m[7]*16384)), int32(math.Round(m[9]*16384))
			c10, c11, c12, c14 := int32(math.Round(m[10]*16384)), int32(math.Round(m[11]*16384)), int32(math.Round(m[12]*16384)), int32(math.Round(m[14]*16384))
			hasOff := c4 != 0 || c9 != 0 || c14 != 0
			runRows(func(y0, y1 int) {
				n := in.Dx() * 4
				for y := y0; y < y1; y++ {
					sp := src.Pix[src.PixOffset(in.Min.X, y) : src.PixOffset(in.Min.X, y)+n]
					dp := dst.Pix[dst.PixOffset(in.Min.X, y) : dst.PixOffset(in.Min.X, y)+n]
					if !hasOff {
						for i := 0; i < n; i += 4 {
							pa := sp[i+3]
							if pa == 0 {
								dp[i], dp[i+1], dp[i+2], dp[i+3] = 0, 0, 0, 0
								continue
							}
							a := int32(pa)
							pr, pg, pb := int32(min(sp[i], pa)), int32(min(sp[i+1], pa)), int32(min(sp[i+2], pa))
							dp[i] = clampI32((c0*pr+c1*pg+c2*pb+8192)>>14, a)
							dp[i+1] = clampI32((c5*pr+c6*pg+c7*pb+8192)>>14, a)
							dp[i+2] = clampI32((c10*pr+c11*pg+c12*pb+8192)>>14, a)
							dp[i+3] = pa
						}
					} else {
						for i := 0; i < n; i += 4 {
							pa := sp[i+3]
							if pa == 0 {
								dp[i], dp[i+1], dp[i+2], dp[i+3] = 0, 0, 0, 0
								continue
							}
							a := int32(pa)
							pr, pg, pb := int32(min(sp[i], pa)), int32(min(sp[i+1], pa)), int32(min(sp[i+2], pa))
							dp[i] = clampI32((c0*pr+c1*pg+c2*pb+c4*a+8192)>>14, a)
							dp[i+1] = clampI32((c5*pr+c6*pg+c7*pb+c9*a+8192)>>14, a)
							dp[i+2] = clampI32((c10*pr+c11*pg+c12*pb+c14*a+8192)>>14, a)
							dp[i+3] = pa
						}
					}
				}
			})
			return
		}
	}

	// Fast path 4: 3x3 RGB + optional offset with pure alpha scaling in (0, 1)
	// (e.g. fused opacity(<1) + brightness/contrast/saturate/hue-rotate).
	if scaleAlpha && m[3] == 0 && m[8] == 0 && m[13] == 0 {
		maxAbs := 0.0
		for _, idx := range [12]int{0, 1, 2, 4, 5, 6, 7, 9, 10, 11, 12, 14} {
			if v := math.Abs(m[idx]); v > maxAbs {
				maxAbs = v
			}
		}
		if maxAbs <= 64 {
			scale := m[18]
			var aLUT [256]uint8
			for i := 0; i < 256; i++ {
				aLUT[i] = uint8(float64(i)*scale + 0.5)
			}
			f14 := uint64(math.Round(scale * 16384))
			c0, c1, c2, c4 := int32(math.Round(m[0]*16384)), int32(math.Round(m[1]*16384)), int32(math.Round(m[2]*16384)), int32(math.Round(m[4]*16384))
			c5, c6, c7, c9 := int32(math.Round(m[5]*16384)), int32(math.Round(m[6]*16384)), int32(math.Round(m[7]*16384)), int32(math.Round(m[9]*16384))
			c10, c11, c12, c14 := int32(math.Round(m[10]*16384)), int32(math.Round(m[11]*16384)), int32(math.Round(m[12]*16384)), int32(math.Round(m[14]*16384))
			runRows(func(y0, y1 int) {
				n := in.Dx() * 4
				for y := y0; y < y1; y++ {
					sp := src.Pix[src.PixOffset(in.Min.X, y) : src.PixOffset(in.Min.X, y)+n]
					dp := dst.Pix[dst.PixOffset(in.Min.X, y) : dst.PixOffset(in.Min.X, y)+n]
					for i := 0; i < n; i += 4 {
						pa := sp[i+3]
						if pa == 0 {
							dp[i], dp[i+1], dp[i+2], dp[i+3] = 0, 0, 0, 0
							continue
						}
						a := int32(pa)
						hi := a << 14
						pr, pg, pb := int32(min(sp[i], pa)), int32(min(sp[i+1], pa)), int32(min(sp[i+2], pa))
						vr := clampI32Range(c0*pr+c1*pg+c2*pb+c4*a, hi)
						vg := clampI32Range(c5*pr+c6*pg+c7*pb+c9*a, hi)
						vb := clampI32Range(c10*pr+c11*pg+c12*pb+c14*a, hi)
						na := aLUT[pa]
						nr := uint8((uint64(vr)*f14 + (1 << 27)) >> 28)
						ng := uint8((uint64(vg)*f14 + (1 << 27)) >> 28)
						nb := uint8((uint64(vb)*f14 + (1 << 27)) >> 28)
						dp[i], dp[i+1], dp[i+2], dp[i+3] = min(nr, na), min(ng, na), min(nb, na), na
					}
				}
			})
			return
		}
	}

	// General 4x5 fallback (luminanceToAlpha, alpha offsets, huge coefficients).
	runRows(func(y0, y1 int) {
		n := in.Dx() * 4
		for y := y0; y < y1; y++ {
			sp := src.Pix[src.PixOffset(in.Min.X, y) : src.PixOffset(in.Min.X, y)+n]
			dp := dst.Pix[dst.PixOffset(in.Min.X, y) : dst.PixOffset(in.Min.X, y)+n]
			for i := 0; i < n; i += 4 {
				pa := sp[i+3]
				if pa == 0 {
					dp[i], dp[i+1], dp[i+2], dp[i+3] = tr, tg, tb, ta
				} else if pa == 255 {
					o0, o1, o2, o3 := applyFloat(float64(sp[i])/255, float64(sp[i+1])/255, float64(sp[i+2])/255, 1)
					dp[i], dp[i+1], dp[i+2], dp[i+3] = o0, o1, o2, o3
				} else {
					o0, o1, o2, o3 := applyFloat(unpremul(sp[i], sp[i+1], sp[i+2], pa))
					dp[i], dp[i+1], dp[i+2], dp[i+3] = o0, o1, o2, o3
				}
			}
		}
	})
}

func clampI32(v, hi int32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= hi {
		return uint8(hi)
	}
	return uint8(v)
}

func clampI32Range(v, hi int32) int32 {
	if v <= 0 {
		return 0
	}
	if v >= hi {
		return hi
	}
	return v
}

func fillRGBA(dst *image.RGBA, r image.Rectangle, cr, cg, cb, ca uint8) {
	in := r.Intersect(dst.Rect)
	if in.Empty() {
		return
	}
	n := in.Dx() * 4
	first := dst.Pix[dst.PixOffset(in.Min.X, in.Min.Y) : dst.PixOffset(in.Min.X, in.Min.Y)+n]
	for i := 0; i < n; i += 4 {
		first[i], first[i+1], first[i+2], first[i+3] = cr, cg, cb, ca
	}
	for y := in.Min.Y + 1; y < in.Max.Y; y++ {
		off := dst.PixOffset(in.Min.X, y)
		copy(dst.Pix[off:off+n], first)
	}
}

func clearRGBA(dst *image.RGBA, r image.Rectangle) {
	in := r.Intersect(dst.Rect)
	if in.Empty() {
		return
	}
	n := in.Dx() * 4
	for y := in.Min.Y; y < in.Max.Y; y++ {
		off := dst.PixOffset(in.Min.X, y)
		clear(dst.Pix[off : off+n])
	}
}

// IdentityMatrix is the identity color matrix.
var IdentityMatrix = [20]float64{
	1, 0, 0, 0, 0,
	0, 1, 0, 0, 0,
	0, 0, 1, 0, 0,
	0, 0, 0, 1, 0,
}

// SaturateMatrix returns the feColorMatrix type="saturate" matrix (also CSS
// saturate()).
func SaturateMatrix(s float64) [20]float64 {
	return [20]float64{
		0.213 + 0.787*s, 0.715 - 0.715*s, 0.072 - 0.072*s, 0, 0,
		0.213 - 0.213*s, 0.715 + 0.285*s, 0.072 - 0.072*s, 0, 0,
		0.213 - 0.213*s, 0.715 - 0.715*s, 0.072 + 0.928*s, 0, 0,
		0, 0, 0, 1, 0,
	}
}

// HueRotateMatrix returns the feColorMatrix type="hueRotate" matrix (also
// CSS hue-rotate()); deg is in degrees.
func HueRotateMatrix(deg float64) [20]float64 {
	s, c := math.Sincos(deg * math.Pi / 180)
	return [20]float64{
		0.213 + c*0.787 - s*0.213, 0.715 - c*0.715 - s*0.715, 0.072 - c*0.072 + s*0.928, 0, 0,
		0.213 - c*0.213 + s*0.143, 0.715 + c*0.285 + s*0.140, 0.072 - c*0.072 - s*0.283, 0, 0,
		0.213 - c*0.213 - s*0.787, 0.715 - c*0.715 + s*0.715, 0.072 + c*0.928 + s*0.072, 0, 0,
		0, 0, 0, 1, 0,
	}
}

// LuminanceToAlphaMatrix returns the feColorMatrix type="luminanceToAlpha"
// matrix.
func LuminanceToAlphaMatrix() [20]float64 {
	return [20]float64{
		0, 0, 0, 0, 0,
		0, 0, 0, 0, 0,
		0, 0, 0, 0, 0,
		0.2125, 0.7154, 0.0721, 0, 0,
	}
}

// Grayscale returns the CSS grayscale(a) matrix (a clamped to [0,1]).
func Grayscale(a float64) [20]float64 {
	g := 1 - clamp01(a)
	return [20]float64{
		0.2126 + 0.7874*g, 0.7152 - 0.7152*g, 0.0722 - 0.0722*g, 0, 0,
		0.2126 - 0.2126*g, 0.7152 + 0.2848*g, 0.0722 - 0.0722*g, 0, 0,
		0.2126 - 0.2126*g, 0.7152 - 0.7152*g, 0.0722 + 0.9278*g, 0, 0,
		0, 0, 0, 1, 0,
	}
}

// Sepia returns the CSS sepia(a) matrix (a clamped to [0,1]).
func Sepia(a float64) [20]float64 {
	g := 1 - clamp01(a)
	return [20]float64{
		0.393 + 0.607*g, 0.769 - 0.769*g, 0.189 - 0.189*g, 0, 0,
		0.349 - 0.349*g, 0.686 + 0.314*g, 0.168 - 0.168*g, 0, 0,
		0.272 - 0.272*g, 0.534 - 0.534*g, 0.131 + 0.869*g, 0, 0,
		0, 0, 0, 1, 0,
	}
}

// Saturate returns the CSS saturate(a) matrix (alias of SaturateMatrix).
func Saturate(a float64) [20]float64 { return SaturateMatrix(math.Max(a, 0)) }

// HueRotate returns the CSS hue-rotate(deg) matrix.
func HueRotate(deg float64) [20]float64 { return HueRotateMatrix(deg) }

func linearMatrix(slope, intercept float64, alpha bool) [20]float64 {
	m := IdentityMatrix
	m[0], m[6], m[12] = slope, slope, slope
	m[4], m[9], m[14] = intercept, intercept, intercept
	if alpha {
		m[18] = slope
		m[19] = intercept
	}
	return m
}

// Brightness returns the CSS brightness(a) matrix.
func Brightness(a float64) [20]float64 { return linearMatrix(math.Max(a, 0), 0, false) }

// Contrast returns the CSS contrast(a) matrix.
func Contrast(a float64) [20]float64 {
	a = math.Max(a, 0)
	return linearMatrix(a, -0.5*a+0.5, false)
}

// Invert returns the CSS invert(a) matrix (a clamped to [0,1]).
func Invert(a float64) [20]float64 {
	a = clamp01(a)
	return linearMatrix(1-2*a, a, false)
}

// Opacity returns the CSS opacity(a) matrix (a clamped to [0,1]).
func Opacity(a float64) [20]float64 {
	m := IdentityMatrix
	m[18] = clamp01(a)
	return m
}

// TransferType selects a feComponentTransfer function.
type TransferType int

const (
	TransferIdentity TransferType = iota
	TransferTable
	TransferDiscrete
	TransferLinear
	TransferGamma
)

// TransferFunc is one feFuncR/G/B/A. Fields have no implicit defaults:
// use DefaultTransfer to get the spec's attribute defaults (slope=1,
// amplitude=1, exponent=1).
type TransferFunc struct {
	Type        TransferType
	TableValues []float64
	Slope       float64
	Intercept   float64
	Amplitude   float64
	Exponent    float64
	Offset      float64
}

// DefaultTransfer returns a TransferFunc of type t with the SVG attribute
// defaults filled in.
func DefaultTransfer(t TransferType) TransferFunc {
	return TransferFunc{Type: t, Slope: 1, Amplitude: 1, Exponent: 1}
}

func (f *TransferFunc) eval(c float64) float64 {
	switch f.Type {
	case TransferTable:
		n := len(f.TableValues) - 1
		if n < 0 {
			return c
		}
		if n == 0 {
			return f.TableValues[0]
		}
		k := int(math.Floor(c * float64(n)))
		if k >= n {
			return f.TableValues[n]
		}
		if k < 0 {
			k = 0
		}
		v0, v1 := f.TableValues[k], f.TableValues[k+1]
		return v0 + (c-float64(k)/float64(n))*float64(n)*(v1-v0)
	case TransferDiscrete:
		n := len(f.TableValues)
		if n == 0 {
			return c
		}
		k := int(math.Floor(c * float64(n)))
		if k >= n {
			k = n - 1
		}
		if k < 0 {
			k = 0
		}
		return f.TableValues[k]
	case TransferLinear:
		return f.Slope*c + f.Intercept
	case TransferGamma:
		return f.Amplitude*math.Pow(c, f.Exponent) + f.Offset
	}
	return c
}

func (f *TransferFunc) lut() *[256]uint8 {
	var t [256]uint8
	for i := range t {
		v := f.eval(float64(i) / 255)
		t[i] = to8(v)
	}
	return &t
}

// ComponentTransfer implements feComponentTransfer. The functions apply to
// unpremultiplied 8-bit components via 256-entry lookup tables.
func ComponentTransfer(src *image.RGBA, r image.Rectangle, fr, fg, fb, fa TransferFunc) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() {
		return dst
	}
	lr, lg, lb, la := fr.lut(), fg.lut(), fb.lut(), fa.lut()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		for x := r.Min.X; x < r.Max.X; x++ {
			pr, pg, pb, pa := at(src, x, y, EdgeNone)
			ur, ug, ub := unpremulByte(pr, pa), unpremulByte(pg, pa), unpremulByte(pb, pa)
			a := la[pa]
			dst.Pix[di] = mul8(lr[ur], a)
			dst.Pix[di+1] = mul8(lg[ug], a)
			dst.Pix[di+2] = mul8(lb[ub], a)
			dst.Pix[di+3] = a
			di += 4
		}
	}
	return dst
}

func unpremulByte(c, a uint8) uint8 {
	if a == 0 {
		return 0
	}
	if c >= a {
		return 255
	}
	return uint8((uint32(c)*255 + uint32(a)/2) / uint32(a))
}

func mul8(a, b uint8) uint8 {
	t := uint32(a)*uint32(b) + 128
	return uint8((t + t>>8) >> 8)
}

var srgbToLinear, linearToSRGB [256]uint8

func init() {
	for i := range srgbToLinear {
		c := float64(i) / 255
		var l float64
		if c <= 0.04045 {
			l = c / 12.92
		} else {
			l = math.Pow((c+0.055)/1.055, 2.4)
		}
		srgbToLinear[i] = uint8(l*255 + 0.5)
		var s float64
		if c <= 0.0031308 {
			s = c * 12.92
		} else {
			s = 1.055*math.Pow(c, 1/2.4) - 0.055
		}
		linearToSRGB[i] = uint8(s*255 + 0.5)
	}
}

func convertInPlace(img *image.RGBA, lut *[256]uint8) {
	if img == nil {
		return
	}
	w := img.Rect.Dx()
	for y := 0; y < img.Rect.Dy(); y++ {
		row := img.Pix[y*img.Stride : y*img.Stride+w*4]
		for i := 0; i < len(row); i += 4 {
			a := row[i+3]
			if a == 0 {
				continue
			}
			if a == 255 {
				row[i], row[i+1], row[i+2] = lut[row[i]], lut[row[i+1]], lut[row[i+2]]
				continue
			}
			row[i] = mul8(lut[unpremulByte(row[i], a)], a)
			row[i+1] = mul8(lut[unpremulByte(row[i+1], a)], a)
			row[i+2] = mul8(lut[unpremulByte(row[i+2], a)], a)
		}
	}
}

// ToLinearRGB converts a premultiplied sRGB image to premultiplied linearRGB
// in place (8-bit lookup; dark values lose precision as in other browsers).
func ToLinearRGB(img *image.RGBA) { convertInPlace(img, &srgbToLinear) }

// ToSRGB converts a premultiplied linearRGB image to premultiplied sRGB in
// place.
func ToSRGB(img *image.RGBA) { convertInPlace(img, &linearToSRGB) }
