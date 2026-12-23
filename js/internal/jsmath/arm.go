// exp, log, log2 and pow: ports of the Arm optimized-routines scalar
// implementations (math/scalar/ha/{exp,log,log2,pow}.c and their data
// files), which glibc uses for these functions, so the results match
// Chromium on Linux bit for bit.
//
// Copyright (c) 2018-2026, Arm Limited.
// SPDX-License-Identifier: MIT OR Apache-2.0 WITH LLVM-exception
//
// MIT License: Permission is hereby granted, free of charge, to any person
// obtaining a copy of this software and associated documentation files (the
// "Software"), to deal in the Software without restriction, including
// without limitation the rights to use, copy, modify, merge, publish,
// distribute, sublicense, and/or sell copies of the Software, and to permit
// persons to whom the Software is furnished to do so, subject to the
// following conditions: The above copyright notice and this permission
// notice shall be included in all copies or substantial portions of the
// Software. THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
// EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN
// NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM,
// DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR
// OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE
// USE OR OTHER DEALINGS IN THE SOFTWARE.

package jsmath

import "math"

// glibc on x86-64 picks variants of these functions compiled with -mfma
// when the CPU has FMA (every x86-64 CPU since 2013, and all arm64), where
// the compiler contracts a*b+c into fused operations. madd reproduces those
// contractions: a*b+c with a single rounding. Go itself fuses a*b+c on
// arm64 (and amd64 with GOAMD64=v3) whenever it sees a product feeding an
// addition, even one with other uses, but never across an explicit
// float64() conversion: products whose fusion would change the result are
// written float64(a*b) (products by powers of two are exact either way).
func madd(a, b, c float64) float64 { return math.FMA(a, b, c) }

func asU64(x float64) uint64 { return math.Float64bits(x) }
func asF64(u uint64) float64 { return math.Float64frombits(u) }
func top12(x float64) uint32 { return uint32(asU64(x) >> 52) }

const expN = 1 << 7

// expSpecial handles results that may overflow or underflow: scale*(1+tmp)
// where the exponent of scale (bits sbits) may have wrapped.
func expSpecial(tmp float64, sbits, ki uint64, isPow bool) float64 {
	if ki&0x80000000 == 0 {
		// k > 0: the exponent of scale might have overflowed by <= 460.
		sbits -= 1009 << 52
		scale := asF64(sbits)
		return 0x1p1009 * madd(scale, tmp, scale)
	}
	// k < 0: care is needed in the subnormal range.
	sbits += 1022 << 52
	scale := asF64(sbits)
	y := scale + float64(scale*tmp)
	ay := y
	if isPow {
		ay = math.Abs(y)
	}
	if ay < 1.0 {
		// round y to the right precision before scaling it into the
		// subnormal range (avoids double rounding)
		one := 1.0
		if y < 0 {
			one = -1.0
		}
		lo := madd(scale, tmp, scale-y)
		hi := one + y
		lo = one - hi + y + lo
		y = (hi + lo) - one
		if y == 0 {
			y = asF64(sbits & 0x8000000000000000)
		}
	}
	return 0x1p-1022 * y
}

// expInline computes sign*exp(x+xtail) where |xtail| < 2^-8/N and
// |xtail| <= |x|; signBias is 0 or 0x800<<7 (negative result).
func expInline(x, xtail float64, signBias uint64, isPow bool) float64 {
	abstop := top12(x) & 0x7ff
	if abstop-top12(0x1p-54) >= top12(512.0)-top12(0x1p-54) {
		if int32(abstop-top12(0x1p-54)) < 0 {
			// tiny x (0 is a common input)
			one := 1.0 + x
			if signBias != 0 {
				return -one
			}
			return one
		}
		if abstop >= top12(1024.0) {
			if !isPow {
				if asU64(x) == asU64(math.Inf(-1)) {
					return 0
				}
				if abstop >= top12(math.Inf(1)) {
					return 1.0 + x
				}
			}
			r := math.Inf(1)
			if asU64(x)>>63 != 0 {
				r = 0
			}
			if signBias != 0 {
				r = -r
			}
			return r
		}
		// large x is handled by expSpecial below
		abstop = 0
	}
	// exp(x) = 2^(k/N) * exp(r), with exp(r) in [2^(-1/2N),2^(1/2N)]
	kd := float64(expInvln2N*x) + expShift
	ki := asU64(kd)
	kd -= expShift
	r := madd(kd, expNegln2loN, madd(kd, expNegln2hiN, x))
	r += xtail
	idx := 2 * (ki % expN)
	top := (ki + signBias) << (52 - 7)
	tail := asF64(expTab[idx])
	sbits := expTab[idx+1] + top
	r2 := r * r
	tmp := madd(r2*r2, madd(r, expPoly[3], expPoly[2]), madd(r2, madd(r, expPoly[1], expPoly[0]), tail+r))
	if abstop == 0 {
		return expSpecial(tmp, sbits, ki, isPow)
	}
	scale := asF64(sbits)
	return madd(scale, tmp, scale)
}

// Exp is e**x.
func Exp(x float64) float64 { return expInline(x, 0, 0, false) }

const logOff = 0x3fe6000000000000

// Log is the natural logarithm.
func Log(x float64) float64 {
	ix := asU64(x)
	top := uint32(ix >> 48)
	const lo1, hi1 = 0x3fee000000000000, 0x3ff1090000000000 // 1-0x1p-4, 1+0x1.09p-4
	if ix-lo1 < hi1-lo1 {
		// close to 1.0
		if ix == asU64(1.0) {
			return 0
		}
		r := x - 1.0
		r2 := r * r
		r3 := r * r2
		B := &logPoly1
		i3 := madd(r3, B[10], madd(r2, B[9], madd(r, B[8], B[7])))
		i2 := madd(r3, i3, madd(r2, B[6], madd(r, B[5], B[4])))
		i1 := madd(r3, i2, madd(r2, B[3], madd(r, B[2], B[1])))
		w := r * 0x1p27
		rhi := r + w - w
		rlo := r - rhi
		w = rhi * rhi * B[0] // exact
		hi := r + w
		lo := r - hi + w
		lo = madd(B[0]*rlo, rhi+r, lo)
		y := madd(r3, i1, lo)
		y += hi
		return y
	}
	if top-0x0010 >= 0x7ff0-0x0010 {
		// x < 0x1p-1022 or inf or nan
		if ix*2 == 0 {
			return math.Inf(-1)
		}
		if ix == asU64(math.Inf(1)) {
			return x
		}
		if top&0x8000 != 0 || top&0x7ff0 == 0x7ff0 {
			return math.NaN()
		}
		// subnormal: normalize
		ix = asU64(x * 0x1p52)
		ix -= 52 << 52
	}
	tmp := ix - logOff
	i := (tmp >> (52 - 7)) % 128
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	invc := logTab[i].invc
	logc := logTab[i].logc
	z := asF64(iz)
	r := math.FMA(z, invc, -1.0)
	kd := float64(k)
	w := madd(kd, logLn2hi, logc)
	hi := w + r
	lo := madd(kd, logLn2lo, w-hi+r)
	r2 := r * r
	A := &logPoly
	q := madd(r2, madd(r, A[4], A[3]), madd(r, A[2], A[1]))
	y := madd(r*r2, q, madd(r2, A[0], lo))
	return y + hi
}

const log2Off = 0x3fe6000000000000

// Log2 is the base-2 logarithm.
func Log2(x float64) float64 {
	ix := asU64(x)
	top := uint32(ix >> 48)
	lo1, hi1 := asU64(1.0-0x1.5b51p-5), asU64(1.0+0x1.6ab2p-5)
	if ix-lo1 < hi1-lo1 {
		if ix == asU64(1.0) {
			return 0
		}
		r := x - 1.0
		hi := float64(r * log2InvLn2hi)
		lo := madd(r, log2InvLn2lo, math.FMA(r, log2InvLn2hi, -hi))
		r2 := r * r
		r4 := r2 * r2
		B := &log2Poly1
		q := madd(r, B[1], B[0])
		y := madd(r2, q, hi)
		lo += madd(r2, q, hi-y)
		in1 := madd(r4, madd(r2, madd(r, B[9], B[8]), madd(r, B[7], B[6])), madd(r2, madd(r, B[5], B[4]), madd(r, B[3], B[2])))
		lo = madd(r4, in1, lo)
		y += lo
		return y
	}
	if top-0x0010 >= 0x7ff0-0x0010 {
		if ix*2 == 0 {
			return math.Inf(-1)
		}
		if ix == asU64(math.Inf(1)) {
			return x
		}
		if top&0x8000 != 0 || top&0x7ff0 == 0x7ff0 {
			return math.NaN()
		}
		ix = asU64(x * 0x1p52)
		ix -= 52 << 52
	}
	tmp := ix - log2Off
	i := (tmp >> (52 - 6)) % 64
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	invc := log2Tab[i].invc
	logc := log2Tab[i].logc
	z := asF64(iz)
	kd := float64(k)
	r := math.FMA(z, invc, -1.0)
	t1 := float64(r * log2InvLn2hi)
	t2 := madd(r, log2InvLn2lo, math.FMA(r, log2InvLn2hi, -t1))
	t3 := kd + logc
	hi := t3 + t1
	lo := t3 - hi + t1 + t2
	r2 := r * r
	r4 := r2 * r2
	A := &log2Poly
	p := madd(r4, madd(r, A[5], A[4]), madd(r2, madd(r, A[3], A[2]), madd(r, A[1], A[0])))
	y := madd(r2, p, lo) + hi
	return y
}

const powOff = 0x3fe6955500000000

// powLog computes y+tail = log(x) where the rounded result is y and tail
// has about 15 bits more precision; ix is the bit pattern of x, normalized
// in the subnormal range using the sign bit for the exponent.
func powLog(ix uint64) (y, tail float64) {
	tmp := ix - powOff
	i := (tmp >> (52 - 7)) % 128
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	z := asF64(iz)
	kd := float64(k)
	invc := powLogTab[i].invc
	logc := powLogTab[i].logc
	logctail := powLogTab[i].logctail
	r := math.FMA(z, invc, -1.0)
	t1 := madd(kd, powLn2hi, logc)
	t2 := t1 + r
	lo1 := madd(kd, powLn2lo, logctail)
	lo2 := t1 - t2 + r
	A := &powLogPoly
	ar := A[0] * r
	ar2 := float64(r * ar)
	ar3 := r * ar2
	hi := t2 + ar2
	lo3 := math.FMA(ar, r, -ar2)
	lo4 := t2 - hi + ar2
	q := madd(ar2, madd(ar2, madd(r, A[6], A[5]), madd(r, A[4], A[3])), madd(r, A[2], A[1]))
	lo := madd(ar3, q, lo1+lo2+lo3+lo4)
	y = hi + lo
	tail = hi - y + lo
	return y, tail
}

// checkint returns 0 if iy is not an integral value, 1 if it is odd, 2 if
// it is even.
func checkint(iy uint64) int {
	e := int(iy >> 52 & 0x7ff)
	if e < 0x3ff {
		return 0
	}
	if e > 0x3ff+52 {
		return 2
	}
	if iy&(1<<(0x3ff+52-e)-1) != 0 {
		return 0
	}
	if iy&(1<<(0x3ff+52-e)) != 0 {
		return 1
	}
	return 2
}

// zeroinfnan reports whether the bit pattern i is ±0, ±inf or NaN.
func zeroinfnan(i uint64) bool { return 2*i-1 >= 2*asU64(math.Inf(1))-1 }

const signBias = 0x800 << 7

// powC is C's pow (IEEE 754 semantics; JavaScript's differences are
// handled by Pow).
func powC(x, y float64) float64 {
	var sb uint64
	ix, iy := asU64(x), asU64(y)
	topx, topy := top12(x), top12(y)
	if topx-0x001 >= 0x7ff-0x001 || (topy&0x7ff)-0x3be >= 0x43e-0x3be {
		if zeroinfnan(iy) {
			if 2*iy == 0 {
				return 1.0
			}
			if ix == asU64(1.0) {
				return 1.0
			}
			if 2*ix > 2*asU64(math.Inf(1)) || 2*iy > 2*asU64(math.Inf(1)) {
				return x + y
			}
			if 2*ix == 2*asU64(1.0) {
				return 1.0
			}
			if (2*ix < 2*asU64(1.0)) == (iy>>63 == 0) {
				return 0.0
			}
			return y * y
		}
		if zeroinfnan(ix) {
			x2 := x * x
			if ix>>63 != 0 && checkint(iy) == 1 {
				x2 = -x2
			}
			if iy>>63 != 0 {
				return 1 / x2
			}
			return x2
		}
		// x and y are non-zero finite
		if ix>>63 != 0 {
			yint := checkint(iy)
			if yint == 0 {
				return math.NaN()
			}
			if yint == 1 {
				sb = signBias
			}
			ix &= 0x7fffffffffffffff
			topx &= 0x7ff
		}
		if (topy&0x7ff)-0x3be >= 0x43e-0x3be {
			// sb == 0 here because y is not odd
			if ix == asU64(1.0) {
				return 1.0
			}
			if topy&0x7ff < 0x3be {
				// |y| < 2^-65: x^y ~= 1 + y*log(x)
				if ix > asU64(1.0) {
					return 1.0 + y
				}
				return 1.0 - y
			}
			if (ix > asU64(1.0)) == (topy < 0x800) {
				return math.Inf(1)
			}
			return 0
		}
		if topx == 0 {
			// normalize subnormal x so the exponent becomes negative
			ix = asU64(asF64(ix) * 0x1p52)
			ix &= 0x7fffffffffffffff
			ix -= 52 << 52
		}
	}
	hi, lo := powLog(ix)
	ehi := y * hi
	elo := madd(y, lo, math.FMA(y, hi, -ehi))
	return expInline(ehi, elo, sb, true)
}

// Pow is JavaScript's Number::exponentiate (Math.pow and **), as V8
// computes it: NaN for a NaN exponent and for ±1 ** ±Infinity, x*x for an
// exponent of 2, sqrt for 0.5 (non-negative base), else C's pow.
func Pow(x, y float64) float64 {
	if y != y {
		return y
	}
	if y == 0 {
		return 1
	}
	if (x == 1 || x == -1) && math.IsInf(y, 0) {
		return math.NaN()
	}
	if y == 2 {
		return x * x
	}
	if y == 0.5 && !math.Signbit(x) {
		return math.Sqrt(x)
	}
	return powC(x, y)
}
