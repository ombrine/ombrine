// expm1, log1p, sinh, cosh, tanh, asinh, acosh, atanh and log10: ports of
// Sun's fdlibm 5.3 (netlib.org/fdlibm; FreeBSD msun carries the same
// code), on top of this package's Exp and Log, so the results match
// Chromium on Linux. Expm1 and Log1p evaluate their polynomials in the
// split order of Naohiko Shimizu's 1997 modification of s_expm1.c and
// s_log1p.c (distributed with fdlibm's notice, e.g. in glibc's dbl-64
// files), which the Chromium results depend on; nothing else is taken
// from glibc.
//
// Products that feed an addition are written float64(a*b): Go fuses a*b+c
// into one FMA on arm64 (and GOAMD64=v3), even when the product has other
// uses, which would change the results; the conversion forces the separate
// rounding (see madd in arm.go). glibc
// builds expm1 and log1p (and the Arm routines, see arm.go) for x86-64 with
// FMA contraction, which madd reproduces where GCC fuses.
//
// Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.
//
// Developed at SunPro, a Sun Microsystems, Inc. business.
// Permission to use, copy, modify, and distribute this
// software is freely granted, provided that this notice
// is preserved.
//
// Modified by Naohiko Shimizu/Tokai University, Japan 1997/08/25,
// for performance improvement on pipelined processors.

package jsmath

import "math"

func hiWord(x float64) int32  { return int32(math.Float64bits(x) >> 32) }
func loWord(x float64) uint32 { return uint32(math.Float64bits(x)) }
func withHi(x float64, hi uint32) float64 {
	return math.Float64frombits(uint64(hi)<<32 | math.Float64bits(x)&0xffffffff)
}

// Expm1 is e**x - 1.
func Expm1(x float64) float64 {
	const (
		oThreshold = 7.09782712893383973096e+02
		ln2Hi      = 6.93147180369123816490e-01
		ln2Lo      = 1.90821492927058770002e-10
		invln2     = 1.44269504088896338700e+00
		Q1         = -3.33333333333331316428e-02
		Q2         = 1.58730158725481460165e-03
		Q3         = -7.93650757867487942473e-05
		Q4         = 4.00821782732936239552e-06
		Q5         = -2.01099218183624371326e-07
	)
	var hi, lo, c, t float64
	var k int32
	hx := uint32(hiWord(x))
	xsb := hx & 0x80000000
	hx &= 0x7fffffff
	if hx >= 0x4043687A { // |x| >= 56*ln2
		if hx >= 0x40862E42 { // |x| >= 709.78...
			if hx >= 0x7ff00000 {
				if math.IsNaN(x) {
					return x + x
				}
				if xsb == 0 {
					return x
				}
				return -1.0
			}
			if x > oThreshold {
				return math.Inf(1)
			}
		}
		if xsb != 0 { // x < -56*ln2: -1
			return -1.0
		}
	}
	// argument reduction
	if hx > 0x3fd62e42 { // |x| > 0.5 ln2
		if hx < 0x3FF0A2B2 { // and |x| < 1.5 ln2
			if xsb == 0 {
				hi, lo, k = x-ln2Hi, ln2Lo, 1
			} else {
				hi, lo, k = x+ln2Hi, -ln2Lo, -1
			}
		} else {
			h := 0.5
			if xsb != 0 {
				h = -0.5
			}
			k = int32(madd(invln2, x, h))
			t = float64(k)
			hi = x - float64(t*ln2Hi) // t*ln2Hi is exact here
			lo = float64(t * ln2Lo)
		}
		x = hi - lo
		c = (hi - x) - lo
	} else if hx < 0x3c900000 { // |x| < 2**-54: x
		return x
	} else {
		k = 0
	}
	// x is now in primary range
	hfx := 0.5 * x
	hxs := float64(x * hfx)
	// glibc's evaluation order (Estrin-like, for pipelined processors)
	R1 := madd(hxs, Q1, 1.0)
	h2 := hxs * hxs
	R2 := madd(hxs, Q3, Q2)
	h4 := h2 * h2
	R3 := madd(hxs, Q5, Q4)
	r1 := madd(h4, R3, madd(h2, R2, R1))
	t = madd(-r1, hfx, 3.0)
	e := float64(hxs * ((r1 - t) / madd(-x, t, 6.0)))
	if k == 0 {
		return x - madd(x, e, -hxs)
	}
	e = madd(x, e-c, -c)
	e -= hxs
	if k == -1 {
		return float64(0.5*(x-e)) - 0.5
	}
	if k == 1 {
		if x < -0.25 {
			return -2.0 * (e - (x + 0.5))
		}
		return 1.0 + float64(2.0*(x-e))
	}
	if k <= -2 || k > 56 { // exp(x)-1 suffices
		y := 1.0 - (e - x)
		y = withHi(y, uint32(hiWord(y)+k<<20))
		return y - 1.0
	}
	var y float64
	if k < 20 {
		t = withHi(0, uint32(0x3ff00000-(0x200000>>k))) // 1-2^-k
		y = t - (e - x)
		y = withHi(y, uint32(hiWord(y)+k<<20))
	} else {
		t = withHi(0, uint32((0x3ff-k)<<20)) // 2^-k
		y = x - (e + t)
		y += 1.0
		y = withHi(y, uint32(hiWord(y)+k<<20))
	}
	return y
}

// Log1p is log(1+x).
func Log1p(x float64) float64 {
	const (
		ln2Hi = 6.93147180369123816490e-01
		ln2Lo = 1.90821492927058770002e-10
		Lp1   = 6.666666666666735130e-01
		Lp2   = 3.999999999940941908e-01
		Lp3   = 2.857142874366239149e-01
		Lp4   = 2.222219843214978396e-01
		Lp5   = 1.818357216161805012e-01
		Lp6   = 1.531383769920937332e-01
		Lp7   = 1.479819860511658591e-01
	)
	var f, c float64
	var hu int32
	hx := hiWord(x)
	ax := hx & 0x7fffffff
	k := int32(1)
	if hx < 0x3FDA827A { // x < 0.41422
		if ax >= 0x3ff00000 { // x <= -1.0
			if x == -1.0 {
				return math.Inf(-1)
			}
			return math.NaN()
		}
		if ax < 0x3e200000 { // |x| < 2**-29
			if ax < 0x3c900000 { // |x| < 2**-54
				return x
			}
			return x - float64(float64(x*x)*0.5)
		}
		if hx > 0 || hx <= int32(-1076707645) { // 0xbfd2bec3: -0.2929<x<0.41422
			k, f, hu = 0, x, 1
		}
	}
	if hx >= 0x7ff00000 {
		return x + x
	}
	if k != 0 {
		var u float64
		if hx < 0x43400000 {
			u = 1.0 + x
			hu = hiWord(u)
			k = (hu >> 20) - 1023
			if k > 0 {
				c = 1.0 - (u - x)
			} else {
				c = x - (u - 1.0)
			}
			c /= u
		} else {
			u = x
			hu = hiWord(u)
			k = (hu >> 20) - 1023
			c = 0
		}
		hu &= 0x000fffff
		if hu < 0x6a09e {
			u = withHi(u, uint32(hu|0x3ff00000)) // normalize u
		} else {
			k++
			u = withHi(u, uint32(hu|0x3fe00000)) // normalize u/2
			hu = (0x00100000 - hu) >> 2
		}
		f = u - 1.0
	}
	hfsq := float64(0.5 * f * f)
	kd := float64(k)
	if hu == 0 { // |f| < 2**-20
		if f == 0 {
			if k == 0 {
				return 0
			}
			c = madd(kd, ln2Lo, c)
			return madd(kd, ln2Hi, c)
		}
		R := float64(hfsq * madd(-0.66666666666666666, f, 1.0))
		if k == 0 {
			return f - R
		}
		return float64(kd*ln2Hi) - ((R - madd(kd, ln2Lo, c)) - f)
	}
	s := f / (2.0 + f)
	z := s * s
	// glibc's evaluation order (Shimizu's, for pipelined processors).
	// GCC hoists s*(hfsq+R) above the branch, where it is not fused.
	z2 := z * z
	R2 := madd(z, Lp3, Lp2)
	z4 := z2 * z2
	R3 := madd(z, Lp5, Lp4)
	z6 := z4 * z2
	R4 := madd(z, Lp7, Lp6)
	R := madd(z6, R4, madd(z4, R3, madd(z, Lp1, float64(z2*R2))))
	sR := float64(s * (hfsq + R))
	if k == 0 {
		return f - (hfsq - sR)
	}
	return float64(kd*ln2Hi) - ((hfsq - (sR + madd(kd, ln2Lo, c))) - f)
}

// Sinh is the hyperbolic sine.
func Sinh(x float64) float64 {
	jx := hiWord(x)
	ix := jx & 0x7fffffff
	if ix >= 0x7ff00000 {
		return x + x
	}
	h := 0.5
	if jx < 0 {
		h = -h
	}
	if ix < 0x40360000 { // |x| < 22
		if ix < 0x3e300000 { // |x| < 2**-28
			return x
		}
		t := Expm1(math.Abs(x))
		if ix < 0x3ff00000 {
			return h * (2.0*t - float64(t*t)/(t+1.0))
		}
		return h * (t + t/(t+1.0))
	}
	if ix < 0x40862E42 { // |x| in [22, log(maxdouble)]
		return h * Exp(math.Abs(x))
	}
	if math.Abs(x) <= 0x1.633ce8fb9f87dp+9 { // overflow threshold
		w := Exp(0.5 * math.Abs(x))
		t := h * w
		return t * w
	}
	return x * 1.0e307
}

// Cosh is the hyperbolic cosine.
func Cosh(x float64) float64 {
	ix := hiWord(x) & 0x7fffffff
	if ix >= 0x7ff00000 { // Inf or NaN
		return x * x
	}
	if ix < 0x3fd62e43 { // |x| < 0.5*ln2: 1 + expm1(|x|)^2/(2*exp(|x|))
		t := Expm1(math.Abs(x))
		w := 1.0 + t
		if ix < 0x3c800000 {
			return w // cosh(tiny) = 1
		}
		return 1.0 + float64(t*t)/(w+w)
	}
	if ix < 0x40360000 { // |x| < 22: (exp(|x|) + 1/exp(|x|))/2
		t := Exp(math.Abs(x))
		return float64(0.5*t) + 0.5/t
	}
	if ix < 0x40862E42 { // |x| < log(maxdouble)
		return 0.5 * Exp(math.Abs(x))
	}
	if math.Abs(x) <= 0x1.633ce8fb9f87dp+9 { // overflow threshold
		w := Exp(0.5 * math.Abs(x))
		t := 0.5 * w
		return t * w
	}
	return math.Inf(1)
}

// Tanh is the hyperbolic tangent.
func Tanh(x float64) float64 {
	jx := hiWord(x)
	ix := jx & 0x7fffffff
	if ix >= 0x7ff00000 {
		if math.IsNaN(x) {
			return x
		}
		return math.Copysign(1, x)
	}
	var z float64
	if ix < 0x40360000 { // |x| < 22
		if ix < 0x3c800000 { // |x| < 2**-55
			return x * (1.0 + x)
		}
		if ix >= 0x3ff00000 { // |x| >= 1
			t := Expm1(2.0 * math.Abs(x))
			z = 1.0 - 2.0/(t+2.0)
		} else {
			t := Expm1(-2.0 * math.Abs(x))
			z = -t / (t + 2.0)
		}
	} else {
		z = 1.0
	}
	if jx >= 0 {
		return z
	}
	return -z
}

const ln2 = 6.93147180559945286227e-01

// Asinh is the inverse hyperbolic sine.
func Asinh(x float64) float64 {
	hx := hiWord(x)
	ix := hx & 0x7fffffff
	if ix >= 0x7ff00000 {
		return x + x
	}
	if ix < 0x3e300000 { // |x| < 2**-28
		return x
	}
	var w float64
	if ix > 0x41b00000 { // |x| > 2**28
		w = Log(math.Abs(x)) + ln2
	} else if ix > 0x40000000 { // 2**28 > |x| > 2.0
		t := math.Abs(x)
		w = Log(2.0*t + 1.0/(math.Sqrt(float64(x*x)+1.0)+t))
	} else { // 2.0 > |x| > 2**-28
		t := float64(x * x)
		w = Log1p(math.Abs(x) + t/(1.0+math.Sqrt(1.0+t)))
	}
	if hx > 0 {
		return w
	}
	return -w
}

// Acosh is the inverse hyperbolic cosine.
func Acosh(x float64) float64 {
	hx := hiWord(x)
	switch {
	case hx < 0x3ff00000: // x < 1
		return math.NaN()
	case hx >= 0x41b00000: // x > 2**28
		if hx >= 0x7ff00000 {
			return x + x
		}
		return Log(x) + ln2
	case x == 1:
		return 0
	case hx > 0x40000000: // 2**28 > x > 2
		t := float64(x * x)
		return Log(2.0*x - 1.0/(x+math.Sqrt(t-1.0)))
	}
	t := x - 1.0
	return Log1p(t + math.Sqrt(2.0*t+float64(t*t)))
}

// Atanh is the inverse hyperbolic tangent.
func Atanh(x float64) float64 {
	hx := hiWord(x)
	lx := loWord(x)
	ix := hx & 0x7fffffff
	if uint32(ix)|(lx|-lx)>>31 > 0x3ff00000 { // |x| > 1 or NaN
		return (x - x) / (x - x)
	}
	if ix == 0x3ff00000 { // |x| = 1
		return x / zero
	}
	if ix < 0x3e300000 { // |x| < 2**-28
		return x
	}
	ax := withHi(x, uint32(ix)) // |x|
	var t float64
	if ix < 0x3fe00000 { // |x| < 0.5
		t = ax + ax
		t = 0.5 * Log1p(t+float64(t*ax)/(1.0-ax))
	} else {
		t = 0.5 * Log1p((ax+ax)/(1.0-ax))
	}
	if hx >= 0 {
		return t
	}
	return -t
}

// zero is a variable so that x/zero is not a constant division.
var zero = 0.0

// Log10 is the base-10 logarithm.
func Log10(x float64) float64 {
	const (
		two54    = 1.80143985094819840000e+16
		ivln10   = 4.34294481903251816668e-01
		log102hi = 3.01029995663611771306e-01
		log102lo = 3.69423907715893078616e-13
	)
	hx := hiWord(x)
	lx := loWord(x)
	k := int32(0)
	if hx < 0x00100000 { // x < 2**-1022
		if (hx&0x7fffffff)|int32(lx) == 0 {
			return math.Inf(-1)
		}
		if hx < 0 {
			return math.NaN()
		}
		k -= 54
		x *= two54
		hx = hiWord(x)
	}
	if hx >= 0x7ff00000 {
		return x + x
	}
	k += (hx >> 20) - 1023
	i := int32(uint32(k) & 0x80000000 >> 31)
	hx = (hx & 0x000fffff) | ((0x3ff - i) << 20)
	y := float64(k + i)
	x = withHi(x, uint32(hx))
	z := float64(y*log102lo) + float64(ivln10*Log(x))
	return z + float64(y*log102hi)
}
