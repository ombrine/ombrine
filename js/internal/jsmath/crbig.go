package jsmath

// Slow paths of the correctly rounded functions (cr.go): the same values
// evaluated with math/big at bigPrec bits, then rounded once. They run when
// the fast double-double result is too close to a rounding boundary (about
// one call in 10^4) and for the argument reduction of huge trigonometric
// arguments. All loops are bounded by the precision.

import (
	"math"
	"math/big"
	"sync"
)

const bigPrec = 320

// piPrec bits of pi cover the reduction of the largest doubles (2^1024)
// with bigPrec+64 bits to spare.
const piPrec = 1024 + bigPrec + 160

var (
	piOnce sync.Once
	piHuge *big.Float // pi at piPrec bits
)

func pi() *big.Float {
	piOnce.Do(func() {
		// Machin: pi = 16 atan(1/5) - 4 atan(1/239)
		a := atanInvBig(5, piPrec+32)
		b := atanInvBig(239, piPrec+32)
		p := newF(piPrec+32).Mul(newF(piPrec+32).SetInt64(16), a)
		p.Sub(p, newF(piPrec+32).Mul(newF(piPrec+32).SetInt64(4), b))
		piHuge = newF(piPrec).Set(p)
	})
	return piHuge
}

func newF(prec uint) *big.Float { return new(big.Float).SetPrec(prec) }

// atanInvBig is atan(1/n) for an integer n > 1 at prec bits.
func atanInvBig(n int64, prec uint) *big.Float {
	x := newF(prec).Quo(newF(prec).SetInt64(1), newF(prec).SetInt64(n))
	n2 := newF(prec).SetInt64(n * n)
	sum := newF(prec).Set(x)
	term := newF(prec).Set(x)
	t := newF(prec)
	for k := int64(1); k < int64(prec); k++ {
		term.Quo(term, n2)
		t.Quo(term, newF(prec).SetInt64(2*k+1))
		if k%2 == 1 {
			sum.Sub(sum, t)
		} else {
			sum.Add(sum, t)
		}
		if t.Sign() == 0 || t.MantExp(nil)-sum.MantExp(nil) < -int(prec)-8 {
			break
		}
	}
	return sum
}

func bf(x float64) *big.Float { return newF(bigPrec).SetFloat64(x) }

func toF64(z *big.Float) float64 {
	f, _ := z.Float64()
	return f
}

// negligible reports whether term no longer changes sum at bigPrec bits.
func negligible(term, sum *big.Float) bool {
	if term.Sign() == 0 {
		return true
	}
	if sum.Sign() == 0 {
		return false
	}
	return term.MantExp(nil)-sum.MantExp(nil) < -bigPrec-8
}

// reduceBig returns r = x - n*pi/2 at bigPrec bits (|r| <= pi/4) and n mod 4,
// for finite x.
func reduceBig(x float64) (*big.Float, int) {
	_, e := math.Frexp(x)
	prec := uint(bigPrec + 128)
	if e > 0 {
		prec += uint(e)
	}
	X := newF(prec).SetFloat64(x)
	halfPi := newF(prec).Quo(pi(), newF(prec).SetInt64(2))
	q := newF(prec).Quo(X, halfPi)
	q.Add(q, newF(prec).SetFloat64(0.5))
	n, _ := q.Int(nil) // truncates toward zero
	if q.Sign() < 0 {
		if f := newF(prec).SetInt(n); f.Cmp(q) != 0 {
			n.Sub(n, big.NewInt(1)) // floor
		}
	}
	r := newF(prec).Sub(X, newF(prec).Mul(newF(prec).SetInt(n), halfPi))
	m := new(big.Int).And(n, big.NewInt(3)).Int64()
	return newF(bigPrec).Set(r), int(m)
}

func sinSeries(r *big.Float) *big.Float {
	if r.Sign() == 0 {
		return newF(bigPrec)
	}
	r2 := newF(bigPrec).Mul(r, r)
	sum := newF(bigPrec).Set(r)
	term := newF(bigPrec).Set(r)
	for k := int64(1); k < 200; k++ {
		term.Mul(term, r2)
		term.Quo(term, newF(bigPrec).SetInt64((2*k)*(2*k+1)))
		term.Neg(term)
		sum.Add(sum, term)
		if negligible(term, sum) {
			break
		}
	}
	return sum
}

func cosSeries(r *big.Float) *big.Float {
	r2 := newF(bigPrec).Mul(r, r)
	sum := newF(bigPrec).SetInt64(1)
	term := newF(bigPrec).SetInt64(1)
	for k := int64(1); k < 200; k++ {
		term.Mul(term, r2)
		term.Quo(term, newF(bigPrec).SetInt64((2*k-1)*(2*k)))
		term.Neg(term)
		sum.Add(sum, term)
		if negligible(term, sum) {
			break
		}
	}
	return sum
}

// sinCosBig returns sin(x) and cos(x) at bigPrec bits.
func sinCosBig(x float64) (s, c *big.Float) {
	r, n := reduceBig(x)
	s, c = sinSeries(r), cosSeries(r)
	switch n {
	case 1:
		s, c = c, s.Neg(s)
	case 2:
		s.Neg(s)
		c.Neg(c)
	case 3:
		s, c = c.Neg(c), s
	}
	return s, c
}

func bigSin(x float64) float64 {
	s, _ := sinCosBig(x)
	return toF64(s)
}

func bigCos(x float64) float64 {
	_, c := sinCosBig(x)
	return toF64(c)
}

func bigTan(x float64) float64 {
	s, c := sinCosBig(x)
	return toF64(s.Quo(s, c))
}

// atanBig is atan(t) at bigPrec bits.
func atanBig(t *big.Float) *big.Float {
	if t.Sign() < 0 {
		r := atanBig(newF(bigPrec).Neg(t))
		return r.Neg(r)
	}
	if t.Sign() == 0 {
		return newF(bigPrec)
	}
	one := newF(bigPrec).SetInt64(1)
	inv := false
	if t.Cmp(one) > 0 {
		t = newF(bigPrec).Quo(one, t)
		inv = true
	}
	// atan(t) = 2 atan(t/(1+sqrt(1+t^2))): halve the argument
	halvings := 0
	small := newF(bigPrec).SetMantExp(one, -10)
	for t.Cmp(small) > 0 && halvings < 16 {
		s := newF(bigPrec).Mul(t, t)
		s.Add(s, one)
		s.Sqrt(s)
		s.Add(s, one)
		t = newF(bigPrec).Quo(t, s)
		halvings++
	}
	t2 := newF(bigPrec).Mul(t, t)
	sum := newF(bigPrec).Set(t)
	term := newF(bigPrec).Set(t)
	q := newF(bigPrec)
	for k := int64(1); k < 200; k++ {
		term.Mul(term, t2)
		term.Neg(term)
		q.Quo(term, newF(bigPrec).SetInt64(2*k+1))
		sum.Add(sum, q)
		if negligible(q, sum) {
			break
		}
	}
	sum.SetMantExp(sum, halvings)
	if inv {
		h := newF(bigPrec).Quo(pi(), newF(bigPrec).SetInt64(2))
		sum = h.Sub(h, sum)
	}
	return sum
}

func bigAtan(x float64) float64 { return toF64(atanBig(bf(x))) }

// bigAtan2 handles finite, non-zero y and x.
func bigAtan2(y, x float64) float64 {
	r := atanBig(newF(bigPrec).Quo(bf(math.Abs(y)), bf(math.Abs(x))))
	if x < 0 {
		r = newF(bigPrec).Sub(pi(), r)
	}
	if y < 0 {
		r.Neg(r)
	}
	return toF64(r)
}

// bigAsin handles |x| < 1.
func bigAsin(x float64) float64 {
	X := bf(x)
	w := newF(bigPrec).Mul(X, X) // exact: 106 bits
	w.Sub(newF(bigPrec).SetInt64(1), w)
	w.Sqrt(w)
	return toF64(atanBig(w.Quo(X, w)))
}

// bigAcos handles |x| < 1: 2 atan(sqrt((1-x)/(1+x))).
func bigAcos(x float64) float64 {
	one := newF(bigPrec).SetInt64(1)
	a := newF(bigPrec).Sub(one, bf(x))
	b := newF(bigPrec).Add(one, bf(x))
	a.Quo(a, b)
	a.Sqrt(a)
	r := atanBig(a)
	return toF64(r.SetMantExp(r, 1))
}

// bigCbrt handles finite non-zero x.
func bigCbrt(x float64) float64 {
	A := bf(math.Abs(x))
	y := bf(math.Cbrt(math.Abs(x)))
	three := newF(bigPrec).SetInt64(3)
	for i := 0; i < 6; i++ {
		// y -= (y^3 - A) / (3 y^2)
		y2 := newF(bigPrec).Mul(y, y)
		num := newF(bigPrec).Mul(y2, y)
		num.Sub(num, A)
		den := y2.Mul(y2, three)
		y.Sub(y, num.Quo(num, den))
	}
	return math.Copysign(toF64(y), x)
}
