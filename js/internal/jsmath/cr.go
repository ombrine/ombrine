package jsmath

// Correctly rounded sin, cos, tan, atan, atan2, asin, acos and cbrt.
//
// glibc's versions of these (which Chromium uses on Linux) are correctly
// rounded except for roughly one argument in 1000, so a correctly rounded
// implementation matches V8 for nearly every argument (and, unlike porting
// one libm, gives the same results on every platform). Each function first
// computes the result as a double-double hi+lo with a relative error below
// crEps; when every value within that error rounds to the same double, that
// double is the correctly rounded result. Otherwise (about one argument in
// 10^4) the value is recomputed with math/big (crbig.go).

import "math"

// crEps bounds the relative error of the double-double fast paths (about
// 2^-71 by their analysis and measured against math/big in the tests).
const crEps = 0x1p-68

// crRound returns the double nearest hi+lo if the whole interval
// hi+lo ± crEps*|hi| rounds to it.
func crRound(hi, lo float64) (float64, bool) {
	a := math.Abs(hi)
	if !(a > 0x1p-960 && a < 0x1p1020) {
		return 0, false
	}
	e := a * crEps
	r := hi + (lo - e)
	return r, r == hi+(lo+e)
}

func twoSum(a, b float64) (s, e float64) {
	s = a + b
	bb := s - a
	e = (a - (s - bb)) + (b - bb)
	return
}

// fastTwoSum requires |a| >= |b| (or a == 0).
func fastTwoSum(a, b float64) (s, e float64) {
	s = a + b
	e = b - (s - a)
	return
}

// twoProd: p+e == a*b exactly. p is rounded on its own (float64()) so
// that Go does not fuse it into a later a - p, which would break the
// double-double identities on arm64.
func twoProd(a, b float64) (p, e float64) {
	p = float64(a * b)
	e = math.FMA(a, b, -p)
	return
}

func ddAdd(ah, al, bh, bl float64) (float64, float64) {
	s, e := twoSum(ah, bh)
	t, f := twoSum(al, bl)
	e += t
	s, e = fastTwoSum(s, e)
	e += f
	return fastTwoSum(s, e)
}

func ddMul(ah, al, bh, bl float64) (float64, float64) {
	p, e := twoProd(ah, bh)
	e += ah*bl + al*bh
	return fastTwoSum(p, e)
}

func ddDiv(ah, al, bh, bl float64) (float64, float64) {
	q := ah / bh
	p, e := twoProd(q, bh)
	r := ((ah - p) - e) + (al - q*bl)
	return fastTwoSum(q, r/bh)
}

// ddSqrt is the square root of a positive double-double.
func ddSqrt(ah, al float64) (float64, float64) {
	s := math.Sqrt(ah)
	p, e := twoProd(s, s)
	return fastTwoSum(s, ((ah-p)-e+al)/(2*s))
}

// ---- argument reduction ----

// reduce returns r = x - n*pi/2 as a double-double (|r| <= pi/4 + 2^-40)
// and n mod 4, for finite |x| >= pi/4.
func reduce(x float64) (rh, rl float64, n int) {
	if math.Abs(x) < 0x1p20 {
		nf := math.Round(x * twoOverPi)
		// x - nf*p1 is exact (Sterbenz); the products are exact
		// double-doubles, and pio2C4 bounds what is left out.
		p1, e1 := twoProd(nf, pio2C1)
		t := x - p1
		p2, e2 := twoProd(nf, pio2C2)
		wh, wl := twoSum(e1, p2)
		wl += e2 + nf*pio2C3
		rh, rl = twoSum(t, -wh)
		rl -= wl
		rh, rl = fastTwoSum(rh, rl)
		return rh, rl, int(int64(nf) & 3)
	}
	r, m := reduceBig(x)
	rh = toF64(r)
	rl = toF64(newF(bigPrec).Sub(r, newF(bigPrec).SetFloat64(rh)))
	return rh, rl, m
}

// sincosDD returns sin(r) and cos(r) as double-doubles for |r| <= pi/4 +
// 2^-40: sin(a+d) and cos(a+d) from tables at a = k/256 and Taylor series
// in d, |d| <= 2^-9.
// need says which to compute: bit 0 sine, bit 1 cosine.
func sincosDD(rh, rl float64, need int) (sh, sl, ch, cl float64) {
	neg := rh < 0
	if neg {
		rh, rl = -rh, -rl
	}
	k := int(rh*256 + 0.5)
	a := float64(k) * (1.0 / 256)
	dh, dl := twoSum(rh-a, rl) // rh-a is exact
	d2h, d2l := twoProd(dh, dh)
	d2l += 2 * dh * dl
	z := d2h
	// sin d = d + t1
	t1 := dh * z * (-1.0/6 + z*(1.0/120+z*(-1.0/5040+z*(1.0/362880))))
	t1 -= 0.5 * z * dl
	// cos d - 1 = v
	v2 := z * z * (1.0/24 + z*(-1.0/720+z*(1.0/40320+z*(-1.0/3628800))))
	vh, vl := fastTwoSum(-0.5*d2h, v2)
	vl -= 0.5 * d2l
	S, C := sinTab[k], cosTab[k]
	// sin(a+d) = S + C d + S v + C t1; cos(a+d) = C - S d + C v - S t1
	if need&1 != 0 {
		cdh, cdl := ddMul(C[0], C[1], dh, dl)
		svh, svl := ddMul(S[0], S[1], vh, vl)
		sh, sl = ddAdd(S[0], S[1], cdh, cdl)
		sh, sl = ddAdd(sh, sl, svh, svl+C[0]*t1)
	}
	if need&2 != 0 {
		sdh, sdl := ddMul(S[0], S[1], dh, dl)
		cvh, cvl := ddMul(C[0], C[1], vh, vl)
		ch, cl = ddAdd(C[0], C[1], -sdh, -sdl)
		ch, cl = ddAdd(ch, cl, cvh, cvl-S[0]*t1)
	}
	if neg {
		sh, sl = -sh, -sl
	}
	return
}

// trigDD returns sin(x) (op 0), cos(x) (op 1) or tan(x) (op 2) as a
// double-double, for finite x.
func trigDD(x float64, op int) (float64, float64) {
	rh, rl, n := x, 0.0, 0
	if math.Abs(x) > math.Pi/4 {
		rh, rl, n = reduce(x)
	}
	need := 3
	if op < 2 {
		need = 1 << ((op + n) & 1)
	}
	sh, sl, ch, cl := sincosDD(rh, rl, need)
	switch op {
	case 0:
		switch n {
		case 1:
			return ch, cl
		case 2:
			return -sh, -sl
		case 3:
			return -ch, -cl
		}
		return sh, sl
	case 1:
		switch n {
		case 1:
			return -sh, -sl
		case 2:
			return -ch, -cl
		case 3:
			return sh, sl
		}
		return ch, cl
	}
	if n&1 == 0 {
		return ddDiv(sh, sl, ch, cl)
	}
	return ddDiv(-ch, -cl, sh, sl)
}

// Sin is the sine, correctly rounded.
func Sin(x float64) float64 {
	ax := math.Abs(x)
	if ax < 0x1p-27 {
		return x // |sin x - x| < half an ulp
	}
	if !(ax < math.Inf(1)) {
		return math.NaN()
	}
	if y, ok := crRound(trigDD(x, 0)); ok {
		return y
	}
	return bigSin(x)
}

// Cos is the cosine, correctly rounded.
func Cos(x float64) float64 {
	ax := math.Abs(x)
	if ax < 0x1p-27 {
		return 1
	}
	if !(ax < math.Inf(1)) {
		return math.NaN()
	}
	if y, ok := crRound(trigDD(x, 1)); ok {
		return y
	}
	return bigCos(x)
}

// Tan is the tangent, correctly rounded.
func Tan(x float64) float64 {
	ax := math.Abs(x)
	if ax < 0x1p-27 {
		return x
	}
	if !(ax < math.Inf(1)) {
		return math.NaN()
	}
	if y, ok := crRound(trigDD(x, 2)); ok {
		return y
	}
	return bigTan(x)
}

// atanDD returns atan(t) as a double-double for a non-negative
// double-double t (any magnitude).
func atanDD(th, tl float64) (float64, float64) {
	inv := th > 1
	if inv {
		th, tl = ddDiv(1, 0, th, tl)
	}
	// atan(t) = atan(a) + atan(u), a = k/256, u = (t-a)/(1+t*a)
	k := int(th*256 + 0.5)
	a := float64(k) * (1.0 / 256)
	nh, nl := twoSum(th-a, tl) // th-a is exact
	dh, dl := twoProd(th, a)
	dl += tl * a
	dh, dl = ddAdd(1, 0, dh, dl)
	uh, ul := ddDiv(nh, nl, dh, dl)
	z := uh * uh
	t1 := uh * z * (-1.0/3 + z*(1.0/5+z*(-1.0/7+z*(1.0/9+z*(-1.0/11)))))
	t1 -= z * ul
	A := atanTab[k]
	rh, rl := ddAdd(A[0], A[1], uh, ul+t1)
	if inv {
		rh, rl = ddAdd(pio2H, pio2L, -rh, -rl)
	}
	return rh, rl
}

// Atan is the arctangent, correctly rounded.
func Atan(x float64) float64 {
	ax := math.Abs(x)
	if ax < 0x1p-27 || x != x {
		return x
	}
	if ax > 0x1p60 {
		return math.Copysign(math.Pi/2, x) // also ±Infinity
	}
	rh, rl := atanDD(ax, 0)
	if y, ok := crRound(rh, rl); ok {
		return math.Copysign(y, x)
	}
	return bigAtan(x)
}

// atan2DD returns atan2(y, x) as a double-double for y >= 0 and x of any
// sign, both double-doubles of comparable scale (no overflow in y/x or
// x/y).
func atan2DD(yh, yl, xh, xl float64) (float64, float64) {
	axh, axl := xh, xl
	if xh < 0 {
		axh, axl = -xh, -xl
	}
	var rh, rl float64
	if yh <= axh {
		th, tl := ddDiv(yh, yl, axh, axl)
		rh, rl = atanDD(th, tl)
		if xh < 0 {
			rh, rl = ddAdd(piH, piL, -rh, -rl)
		}
	} else {
		th, tl := ddDiv(axh, axl, yh, yl)
		rh, rl = atanDD(th, tl)
		if xh < 0 {
			rh, rl = ddAdd(pio2H, pio2L, rh, rl)
		} else {
			rh, rl = ddAdd(pio2H, pio2L, -rh, -rl)
		}
	}
	return rh, rl
}

// Atan2 is the arctangent of y/x in (-pi, pi], correctly rounded, with
// ECMAScript's special cases.
func Atan2(y, x float64) float64 {
	if y != y || x != x {
		return math.NaN()
	}
	if y == 0 {
		if x > 0 || x == 0 && !math.Signbit(x) {
			return y
		}
		return math.Copysign(math.Pi, y)
	}
	if math.IsInf(y, 0) {
		switch {
		case math.IsInf(x, 1):
			return math.Copysign(math.Pi/4, y)
		case math.IsInf(x, -1):
			return math.Copysign(threePio4, y)
		}
		return math.Copysign(math.Pi/2, y)
	}
	if x == 0 {
		return math.Copysign(math.Pi/2, y)
	}
	if math.IsInf(x, 0) {
		if x > 0 {
			return math.Copysign(0, y)
		}
		return math.Copysign(math.Pi, y)
	}
	rh, rl, ok := atan2Scaled(y, x)
	if ok {
		if r, ok := crRound(rh, rl); ok {
			return math.Copysign(r, y)
		}
	}
	return bigAtan2(y, x)
}

// atan2Scaled returns atan2(|y|, x) as a double-double for finite non-zero
// y and x, or false when the ratio is too small for the fast path.
func atan2Scaled(y, x float64) (float64, float64, bool) {
	// scale so that the larger of |x|, |y| is in [0.5, 1)
	ay, axx := math.Abs(y), math.Abs(x)
	_, e := math.Frexp(math.Max(ay, axx))
	sy, sx := math.Ldexp(ay, -e), math.Ldexp(axx, -e)
	if math.Min(sy, sx) < 0x1p-900 {
		return 0, 0, false
	}
	if x < 0 {
		sx = -sx
	}
	rh, rl := atan2DD(sy, 0, sx, 0)
	return rh, rl, true
}

// Asin is the arcsine, correctly rounded: atan2(x, sqrt(1-x^2)).
func Asin(x float64) float64 {
	ax := math.Abs(x)
	if ax < 0x1p-27 || x != x {
		return x // |asin x - x| < half an ulp
	}
	if ax >= 1 {
		if ax == 1 {
			return math.Copysign(math.Pi/2, x)
		}
		return math.NaN()
	}
	if r, ok := crRound(asinDD(ax)); ok {
		return math.Copysign(r, x)
	}
	return bigAsin(x)
}

// Acos is the arccosine, correctly rounded: atan2(sqrt(1-x^2), x).
func Acos(x float64) float64 {
	ax := math.Abs(x)
	if x != x || ax > 1 {
		return math.NaN()
	}
	if ax == 1 {
		if x > 0 {
			return 0
		}
		return math.Pi
	}
	if ax < 0x1p-60 {
		return math.Pi / 2
	}
	if r, ok := crRound(acosDD(x)); ok {
		return r
	}
	return bigAcos(x)
}

// sqrt1mx2 is sqrt(1-x^2) as a double-double, for |x| < 1.
func sqrt1mx2(x float64) (float64, float64) {
	ax := math.Abs(x)
	ah, al := twoSum(1, -ax) // exact
	bh, bl := twoSum(1, ax)
	wh, wl := ddMul(ah, al, bh, bl)
	return ddSqrt(wh, wl)
}

// asinDD is asin(ax) for 0 <= ax < 1.
func asinDD(ax float64) (float64, float64) {
	sh, sl := sqrt1mx2(ax)
	return atan2DD(ax, 0, sh, sl)
}

// acosDD is acos(x) for |x| < 1.
func acosDD(x float64) (float64, float64) {
	sh, sl := sqrt1mx2(x)
	return atan2DD(sh, sl, x, 0)
}

// Cbrt is the cube root, correctly rounded.
func Cbrt(x float64) float64 {
	if x == 0 || x != x || math.IsInf(x, 0) {
		return x
	}
	ax := math.Abs(x)
	// scale to [1, 8) by a power of 8
	m, e := math.Frexp(ax) // ax = m * 2^e, m in [0.5, 1)
	e3 := (e + 2999) / 3   // ceil-ish, keeps the remainder non-negative
	e3 -= 1000
	ms := math.Ldexp(m, e-3*e3) // in [1, 8)
	if r, ok := crRound(cbrtDD(ms)); ok {
		return math.Copysign(math.Ldexp(r, e3), x)
	}
	return bigCbrt(x)
}

// cbrtDD is the cube root of m in [1, 8) as a double-double: one Newton
// step in double-double from math.Cbrt, y + (m - y^3) / (3 y^2).
func cbrtDD(m float64) (float64, float64) {
	y := math.Cbrt(m)
	y2h, y2l := twoProd(y, y)
	y3h, y3l := ddMul(y2h, y2l, y, 0)
	rh, rl := ddAdd(m, 0, -y3h, -y3l)
	return fastTwoSum(y, (rh+rl)/(3*y2h))
}

// Hypot is Math.hypot of the (already converted) arguments, computed as V8
// does: Infinity wins over NaN, then the squares scaled by the largest
// magnitude are summed with Kahan compensation.
func Hypot(xs []float64) float64 {
	inf, nan := false, false
	max := 0.0
	for _, x := range xs {
		if x != x {
			nan = true
			continue
		}
		a := math.Abs(x)
		if a > max {
			max = a
		}
		if math.IsInf(x, 0) {
			inf = true
		}
	}
	if inf {
		return math.Inf(1)
	}
	if nan {
		return math.NaN()
	}
	if max == 0 {
		return 0
	}
	sum, comp := 0.0, 0.0
	for _, x := range xs {
		n := math.Abs(x) / max
		summand := float64(n*n) - comp
		pre := sum + summand
		comp = (pre - sum) - summand
		sum = pre
	}
	return math.Sqrt(sum) * max
}
