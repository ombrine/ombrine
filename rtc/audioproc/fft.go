package audioproc

import "math"

// fft is a precomputed mixed-radix (2, 3, 4, 5) complex FFT of a fixed size,
// in the Stockham autosort form: each stage reads one buffer and writes the
// other, so no bit reversal is needed. Not safe for concurrent use (it owns
// its scratch buffer).
type fft struct {
	n      int
	stages []fftStage
	work   []complex128
}

type fftStage struct {
	radix, m, s int          // m = sub-length after this stage, s = stride
	tw          []complex128 // tw[p*radix+k] = w^(p*k), w = exp(-2*pi*i/(m*radix))
}

// factorize splits n into radices 4, 2, 3, 5 (4 first: fewest stages).
// It returns nil if n has another prime factor.
func factorize(n int) []int {
	f := []int{}
	for n%4 == 0 {
		f = append(f, 4)
		n /= 4
	}
	for _, r := range []int{2, 3, 5} {
		for n%r == 0 {
			f = append(f, r)
			n /= r
		}
	}
	if n != 1 {
		return nil
	}
	return f
}

func newFFT(n int) *fft {
	f := &fft{n: n, work: make([]complex128, n)}
	fac := factorize(n)
	if fac == nil {
		panic("audioproc: unsupported FFT size") // sizes are internal constants
	}
	cur, s := n, 1
	for _, r := range fac {
		m := cur / r
		st := fftStage{radix: r, m: m, s: s, tw: make([]complex128, m*r)}
		for p := 0; p < m; p++ {
			for k := 0; k < r; k++ {
				a := -2 * math.Pi * float64(p*k) / float64(cur)
				st.tw[p*r+k] = complex(math.Cos(a), math.Sin(a))
			}
		}
		f.stages = append(f.stages, st)
		cur, s = m, s*r
	}
	return f
}

const (
	c3  = -0.5                // cos(2pi/3)
	s3  = 0.86602540378443865 // sin(2pi/3)
	c51 = 0.30901699437494742 // cos(2pi/5)
	c52 = -0.80901699437494742
	s51 = 0.95105651629515357
	s52 = 0.58778525229247313
)

// forward computes the unnormalized DFT of x in place (X[k] = sum x[n] e^{-2pi i nk/N}).
func (f *fft) forward(x []complex128) {
	src, dst := x[:f.n], f.work
	for i := range f.stages {
		st := &f.stages[i]
		r, m, s := st.radix, st.m, st.s
		ms := m * s
		switch r {
		case 2:
			for p := 0; p < m; p++ {
				w1 := st.tw[p*2+1]
				for q := 0; q < s; q++ {
					a := src[q+s*p]
					b := src[q+s*p+ms]
					o := q + s*2*p
					dst[o] = a + b
					dst[o+s] = (a - b) * w1
				}
			}
		case 4:
			for p := 0; p < m; p++ {
				w1, w2, w3 := st.tw[p*4+1], st.tw[p*4+2], st.tw[p*4+3]
				for q := 0; q < s; q++ {
					i0 := q + s*p
					a0, a1, a2, a3 := src[i0], src[i0+ms], src[i0+2*ms], src[i0+3*ms]
					t0, t1 := a0+a2, a0-a2
					t2, t3 := a1+a3, a1-a3
					t3 = complex(imag(t3), -real(t3)) // -i * t3
					o := q + s*4*p
					dst[o] = t0 + t2
					dst[o+s] = (t1 + t3) * w1
					dst[o+2*s] = (t0 - t2) * w2
					dst[o+3*s] = (t1 - t3) * w3
				}
			}
		case 3:
			for p := 0; p < m; p++ {
				w1, w2 := st.tw[p*3+1], st.tw[p*3+2]
				for q := 0; q < s; q++ {
					i0 := q + s*p
					a0, a1, a2 := src[i0], src[i0+ms], src[i0+2*ms]
					t1 := a1 + a2
					t2 := a0 + complex(c3, 0)*t1
					d := a1 - a2
					t3 := complex(s3*imag(d), -s3*real(d)) // -i*s3*d
					o := q + s*3*p
					dst[o] = a0 + t1
					dst[o+s] = (t2 + t3) * w1
					dst[o+2*s] = (t2 - t3) * w2
				}
			}
		case 5:
			for p := 0; p < m; p++ {
				w1, w2, w3, w4 := st.tw[p*5+1], st.tw[p*5+2], st.tw[p*5+3], st.tw[p*5+4]
				for q := 0; q < s; q++ {
					i0 := q + s*p
					a0, a1, a2, a3, a4 := src[i0], src[i0+ms], src[i0+2*ms], src[i0+3*ms], src[i0+4*ms]
					b1, b4 := a1+a4, a1-a4
					b2, b3 := a2+a3, a2-a3
					r1 := a0 + complex(c51, 0)*b1 + complex(c52, 0)*b2
					r2 := a0 + complex(c52, 0)*b1 + complex(c51, 0)*b2
					// -i*(s51*b4 + s52*b3) and -i*(s52*b4 - s51*b3)
					i1 := complex(s51, 0)*b4 + complex(s52, 0)*b3
					i2 := complex(s52, 0)*b4 - complex(s51, 0)*b3
					i1 = complex(imag(i1), -real(i1))
					i2 = complex(imag(i2), -real(i2))
					o := q + s*5*p
					dst[o] = a0 + b1 + b2
					dst[o+s] = (r1 + i1) * w1
					dst[o+2*s] = (r2 + i2) * w2
					dst[o+3*s] = (r2 - i2) * w3
					dst[o+4*s] = (r1 - i1) * w4
				}
			}
		}
		src, dst = dst, src
	}
	if &src[0] != &x[0] {
		copy(x, src)
	}
}

// rfft is a real FFT of even size n built on a complex FFT of size n/2.
// Spectra have n/2+1 bins.
type rfft struct {
	n   int
	c   *fft
	buf []complex128
	tw  []complex128 // exp(-2*pi*i*k/n), k = 0..n/2
}

func newRFFT(n int) *rfft {
	r := &rfft{n: n, c: newFFT(n / 2), buf: make([]complex128, n/2), tw: make([]complex128, n/2+1)}
	for k := range r.tw {
		a := -2 * math.Pi * float64(k) / float64(n)
		r.tw[k] = complex(math.Cos(a), math.Sin(a))
	}
	return r
}

// forward: x has n samples, X receives n/2+1 bins (unnormalized).
func (r *rfft) forward(x []float64, X []complex128) {
	h := r.n / 2
	z := r.buf
	for i := 0; i < h; i++ {
		z[i] = complex(x[2*i], x[2*i+1])
	}
	r.c.forward(z)
	X[0] = complex(real(z[0])+imag(z[0]), 0)
	X[h] = complex(real(z[0])-imag(z[0]), 0)
	for k := 1; k < h; k++ {
		a := z[k]
		b := z[h-k]
		b = complex(real(b), -imag(b))
		e := (a + b) * 0.5
		o := (a - b) * complex(0, -0.5)
		X[k] = e + r.tw[k]*o
	}
}

// inverse: X has n/2+1 bins, x receives n samples scaled by 1/n (so
// inverse(forward(x)) == x).
func (r *rfft) inverse(X []complex128, x []float64) {
	h := r.n / 2
	z := r.buf
	for k := 0; k < h; k++ {
		a := X[k]
		b := X[h-k]
		b = complex(real(b), -imag(b))
		e := a + b
		// o = (a - b) * conj(tw[k]); z = e + i*o
		o := (a - b) * complex(real(r.tw[k]), -imag(r.tw[k]))
		zk := e + complex(-imag(o), real(o))
		z[k] = complex(real(zk), -imag(zk)) // conjugate for inverse via forward
	}
	r.c.forward(z)
	s := 1 / float64(r.n)
	for i := 0; i < h; i++ {
		v := z[i]
		x[2*i] = real(v) * s
		x[2*i+1] = -imag(v) * s
	}
}
