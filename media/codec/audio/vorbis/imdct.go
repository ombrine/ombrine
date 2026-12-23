package vorbis

import "math"

// imdct is the inverse MDCT of one block size n (spec 4.3.7):
//
//	y[i] = sum_{k<n/2} X[k] cos(2pi/n (i + 1/2 + n/4)(k + 1/2)),  i < n
//
// computed as a DCT-IV of size n/2 through an n/4-point complex FFT.
type imdct struct {
	n, m, h        int
	rev            []int32
	preRe, preIm   []float32   // exp(-i pi p / m)
	postRe, postIm []float32   // exp(-i pi (q + 1/4) / m)
	twRe, twIm     []float32   // exp(-2 pi i k / h)
	stRe, stIm     [][]float32 // per-stage twiddles from size 8 up
	re, im         []float32
	u              []float32
}

func newIMDCT(n int) *imdct {
	t := &imdct{n: n, m: n / 2, h: n / 4}
	h, m := t.h, t.m
	t.rev = make([]int32, h)
	bitsN := ilog(h) - 1
	for i := range t.rev {
		r := 0
		for b := uint(0); b < bitsN; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bitsN - 1 - b)
			}
		}
		t.rev[i] = int32(r)
	}
	t.preRe, t.preIm = make([]float32, h), make([]float32, h)
	t.postRe, t.postIm = make([]float32, h), make([]float32, h)
	for p := 0; p < h; p++ {
		a := math.Pi * float64(p) / float64(m)
		t.preRe[p], t.preIm[p] = float32(math.Cos(a)), float32(-math.Sin(a))
		a = math.Pi * (float64(p) + 0.25) / float64(m)
		t.postRe[p], t.postIm[p] = float32(math.Cos(a)), float32(-math.Sin(a))
	}
	t.twRe, t.twIm = make([]float32, h/2), make([]float32, h/2)
	for k := 0; k < h/2; k++ {
		a := 2 * math.Pi * float64(k) / float64(h)
		t.twRe[k], t.twIm[k] = float32(math.Cos(a)), float32(-math.Sin(a))
	}
	for size := 8; size <= h; size <<= 1 {
		half := size / 2
		wr, wi := make([]float32, half), make([]float32, half)
		for k := range wr {
			wr[k], wi[k] = t.twRe[k*(h/size)], t.twIm[k*(h/size)]
		}
		t.stRe = append(t.stRe, wr)
		t.stIm = append(t.stIm, wi)
	}
	t.re, t.im = make([]float32, h), make([]float32, h)
	t.u = make([]float32, m)
	return t
}

// dct4 computes u = DCT-IV(x), len(x) = m.
func (t *imdct) dct4(x []float32) {
	m, h := t.m, t.h
	re, im := t.re[:h], t.im[:h]
	x = x[:m]
	for p := 0; p < h; p++ {
		zr, zi := x[2*p], x[m-1-2*p]
		cr, ci := t.preRe[p], t.preIm[p]
		r := t.rev[p]
		re[r] = zr*cr - zi*ci
		im[r] = zr*ci + zi*cr
	}
	// Iterative radix-2 decimation in time; the first two stages have
	// trivial twiddles.
	for a := 0; a+1 < h; a += 2 {
		r0, i0, r1, i1 := re[a], im[a], re[a+1], im[a+1]
		re[a], im[a] = r0+r1, i0+i1
		re[a+1], im[a+1] = r0-r1, i0-i1
	}
	if h >= 4 {
		for a := 0; a+3 < h; a += 4 {
			r0, i0, r1, i1 := re[a], im[a], re[a+1], im[a+1]
			r2, i2, r3, i3 := re[a+2], im[a+2], re[a+3], im[a+3]
			re[a], im[a] = r0+r2, i0+i2
			re[a+2], im[a+2] = r0-r2, i0-i2
			// w = -i: (r3 + i i3)(-i) = i3 - i r3
			re[a+1], im[a+1] = r1+i3, i1-r3
			re[a+3], im[a+3] = r1-i3, i1+r3
		}
	}
	for si, size := 0, 8; size <= h; si, size = si+1, size<<1 {
		half := size >> 1
		twr, twi := t.stRe[si][:half], t.stIm[si][:half]
		for start := 0; start < h; start += size {
			ar, ai := re[start:start+half], im[start:start+half]
			br, bi := re[start+half:start+size], im[start+half:start+size]
			br, bi = br[:len(ar)], bi[:len(ar)]
			twr, twi := twr[:len(ar)], twi[:len(ar)]
			for k := range ar {
				wr, wi := twr[k], twi[k]
				xr, xi := br[k], bi[k]
				tr := xr*wr - xi*wi
				ti := xr*wi + xi*wr
				yr, yi := ar[k], ai[k]
				br[k], bi[k] = yr-tr, yi-ti
				ar[k], ai[k] = yr+tr, yi+ti
			}
		}
	}
	u := t.u[:m]
	for q := 0; q < h; q++ {
		cr, ci := t.postRe[q], t.postIm[q]
		vr, vi := re[q], im[q]
		u[2*q] = vr*cr - vi*ci
		u[m-1-2*q] = -(vr*ci + vi*cr)
	}
}

// inverse writes the n-sample IMDCT of x (n/2 coefficients) to y.
func (t *imdct) inverse(x, y []float32) {
	t.dct4(x)
	m := t.m
	u := t.u[:m]
	y = y[:2*m]
	q := m / 2
	for i := 0; i < q; i++ {
		y[i] = u[i+q]
	}
	for i := q; i < 3*q; i++ {
		y[i] = -u[3*q-1-i]
	}
	for i := 3 * q; i < 2*m; i++ {
		y[i] = -u[i-3*q]
	}
}
