package aac

import "math"

// fft is a forward complex FFT (X[k] = sum x[n] e^{-2 pi i nk/N}) of a
// fixed size whose factors are 2, 3, 4 and 5: an in-place mixed-radix
// decimation-in-time transform after a digit-reversal permutation.
type fft struct {
	n      int
	perm   []int32
	stages []fftStage
	tre    []float32 // scratch for the permutation
	tim    []float32
}

type fftStage struct {
	p   int       // radix
	m   int       // sub-transform length before this stage
	twr []float32 // twiddles W_{p*m}^{r*k1}: index k1*(p-1)+(r-1)
	twi []float32
}

func newFFT(n int) *fft {
	f := &fft{n: n}
	var radices []int
	rem := n
	for rem%4 == 0 {
		radices = append(radices, 4)
		rem /= 4
	}
	for _, p := range []int{2, 3, 5} {
		for rem%p == 0 {
			radices = append(radices, p)
			rem /= p
		}
	}
	if rem != 1 {
		panic("aac: unsupported FFT size")
	}
	// Put the radix-2 stage first: it is the cheapest one to run with
	// trivial twiddles.
	for i, p := range radices {
		if p == 2 {
			copy(radices[1:i+1], radices[:i])
			radices[0] = 2
			break
		}
	}
	f.perm = make([]int32, n)
	for i := 0; i < n; i++ {
		f.perm[i] = int32(permIndex(i, n, radices))
	}
	m := 1
	for _, p := range radices {
		st := fftStage{p: p, m: m}
		L := p * m
		st.twr = make([]float32, m*(p-1))
		st.twi = make([]float32, m*(p-1))
		for k1 := 0; k1 < m; k1++ {
			for r := 1; r < p; r++ {
				a := -2 * math.Pi * float64(r*k1) / float64(L)
				st.twr[k1*(p-1)+r-1] = float32(math.Cos(a))
				st.twi[k1*(p-1)+r-1] = float32(math.Sin(a))
			}
		}
		f.stages = append(f.stages, st)
		m = L
	}
	f.tre = make([]float32, n)
	f.tim = make([]float32, n)
	return f
}

// permIndex returns the position input index i takes before the
// butterflies: the last stage's radix p splits x into p decimated
// subsequences laid out as consecutive blocks.
func permIndex(i, n int, radices []int) int {
	pos := 0
	for k := len(radices) - 1; k >= 0; k-- {
		p := radices[k]
		m := n / p
		pos += (i % p) * m
		i /= p
		n = m
	}
	return pos
}

// transform runs the FFT in place on (re, im).
func (f *fft) transform(re, im []float32) {
	n := f.n
	re, im = re[:n], im[:n]
	tr, ti := f.tre[:n], f.tim[:n]
	for i, p := range f.perm {
		tr[p] = re[i]
		ti[p] = im[i]
	}
	copy(re, tr)
	copy(im, ti)
	for si := range f.stages {
		st := &f.stages[si]
		switch st.p {
		case 2:
			radix2(re, im, st)
		case 4:
			radix4(re, im, st)
		case 3:
			radix3(re, im, st)
		case 5:
			radix5(re, im, st)
		}
	}
}

func radix2(re, im []float32, st *fftStage) {
	m := st.m
	L := 2 * m
	for g := 0; g+L <= len(re); g += L {
		for k := 0; k < m; k++ {
			i0, i1 := g+k, g+k+m
			wr, wi := st.twr[k], st.twi[k]
			br := re[i1]*wr - im[i1]*wi
			bi := re[i1]*wi + im[i1]*wr
			ar, ai := re[i0], im[i0]
			re[i0], im[i0] = ar+br, ai+bi
			re[i1], im[i1] = ar-br, ai-bi
		}
	}
}

func radix4(re, im []float32, st *fftStage) {
	m := st.m
	L := 4 * m
	tw := st.twr
	twi := st.twi
	for g := 0; g+L <= len(re); g += L {
		for k := 0; k < m; k++ {
			i0, i1, i2, i3 := g+k, g+k+m, g+k+2*m, g+k+3*m
			t := k * 3
			ar, ai := re[i0], im[i0]
			br := re[i1]*tw[t] - im[i1]*twi[t]
			bi := re[i1]*twi[t] + im[i1]*tw[t]
			cr := re[i2]*tw[t+1] - im[i2]*twi[t+1]
			ci := re[i2]*twi[t+1] + im[i2]*tw[t+1]
			dr := re[i3]*tw[t+2] - im[i3]*twi[t+2]
			di := re[i3]*twi[t+2] + im[i3]*tw[t+2]
			s0r, s0i := ar+cr, ai+ci
			s1r, s1i := ar-cr, ai-ci
			s2r, s2i := br+dr, bi+di
			s3r, s3i := br-dr, bi-di
			re[i0], im[i0] = s0r+s2r, s0i+s2i
			re[i2], im[i2] = s0r-s2r, s0i-s2i
			// (b-d) * -i
			re[i1], im[i1] = s1r+s3i, s1i-s3r
			re[i3], im[i3] = s1r-s3i, s1i+s3r
		}
	}
}

func radix3(re, im []float32, st *fftStage) {
	const c = -0.5
	const s = -0.86602540378443864676 // sin(-2pi/3)
	m := st.m
	L := 3 * m
	for g := 0; g+L <= len(re); g += L {
		for k := 0; k < m; k++ {
			i0, i1, i2 := g+k, g+k+m, g+k+2*m
			t := k * 2
			ar, ai := re[i0], im[i0]
			br := re[i1]*st.twr[t] - im[i1]*st.twi[t]
			bi := re[i1]*st.twi[t] + im[i1]*st.twr[t]
			cr := re[i2]*st.twr[t+1] - im[i2]*st.twi[t+1]
			ci := re[i2]*st.twi[t+1] + im[i2]*st.twr[t+1]
			sr, si := br+cr, bi+ci
			dr, di := br-cr, bi-ci
			re[i0], im[i0] = ar+sr, ai+si
			mr, mi := ar+c*sr, ai+c*si
			// i*s*(b-c)
			re[i1], im[i1] = mr-s*di, mi+s*dr
			re[i2], im[i2] = mr+s*di, mi-s*dr
		}
	}
}

func radix5(re, im []float32, st *fftStage) {
	var c1 = float32(math.Cos(2 * math.Pi / 5))
	var c2 = float32(math.Cos(4 * math.Pi / 5))
	var s1 = float32(-math.Sin(2 * math.Pi / 5))
	var s2 = float32(-math.Sin(4 * math.Pi / 5))
	m := st.m
	L := 5 * m
	for g := 0; g+L <= len(re); g += L {
		for k := 0; k < m; k++ {
			var xr, xi [5]float32
			xr[0], xi[0] = re[g+k], im[g+k]
			t := k * 4
			for r := 1; r < 5; r++ {
				i := g + k + r*m
				wr, wi := st.twr[t+r-1], st.twi[t+r-1]
				xr[r] = re[i]*wr - im[i]*wi
				xi[r] = re[i]*wi + im[i]*wr
			}
			ar, ai := xr[1]+xr[4], xi[1]+xi[4]
			br, bi := xr[1]-xr[4], xi[1]-xi[4]
			cr, ci := xr[2]+xr[3], xi[2]+xi[3]
			dr, di := xr[2]-xr[3], xi[2]-xi[3]
			re[g+k], im[g+k] = xr[0]+ar+cr, xi[0]+ai+ci
			m1r, m1i := xr[0]+c1*ar+c2*cr, xi[0]+c1*ai+c2*ci
			m2r, m2i := xr[0]+c2*ar+c1*cr, xi[0]+c2*ai+c1*ci
			// i*(s1*b + s2*d), i*(s2*b - s1*d)
			n1r, n1i := s1*br+s2*dr, s1*bi+s2*di
			n2r, n2i := s2*br-s1*dr, s2*bi-s1*di
			re[g+k+m], im[g+k+m] = m1r-n1i, m1i+n1r
			re[g+k+4*m], im[g+k+4*m] = m1r+n1i, m1i-n1r
			re[g+k+2*m], im[g+k+2*m] = m2r-n2i, m2i+n2r
			re[g+k+3*m], im[g+k+3*m] = m2r+n2i, m2i-n2r
		}
	}
}

// imdct computes the inverse MDCT of n/2 coefficients into n samples:
// y[i] = scale * sum_k X[k] cos(2pi/n (i + n/4 + 1/2)(k + 1/2)).
type imdct struct {
	n          int
	tcos, tsin []float32
	f          *fft
	zr, zi     []float32
	half       []float32
}

func newIMDCT(n int, scale float64) *imdct {
	m := &imdct{n: n}
	n4 := n / 4
	m.tcos = make([]float32, n4)
	m.tsin = make([]float32, n4)
	for i := 0; i < n4; i++ {
		a := 2 * math.Pi * (float64(i) + 1.0/8) / float64(n)
		m.tcos[i] = float32(-math.Cos(a) * math.Sqrt(scale))
		m.tsin[i] = float32(-math.Sin(a) * math.Sqrt(scale))
	}
	m.f = newFFT(n4)
	m.zr = make([]float32, n4)
	m.zi = make([]float32, n4)
	m.half = make([]float32, n/2)
	return m
}

// transform writes n samples to out from n/2 coefficients in.
func (m *imdct) transform(out, in []float32) {
	n := m.n
	n2, n4 := n/2, n/4
	out = out[:n]
	h := m.half[:n2]
	m.transformHalf(h, in)
	// out[n4:n4+n2] = h; the outer quarters follow from symmetry.
	copy(out[n4:n4+n2], h)
	for k := 0; k < n4; k++ {
		out[k] = -h[n4-k-1]
		out[n-k-1] = h[n4+k]
	}
}

// transformHalf computes the middle half out[n/4:3n/4] of the IMDCT
// output into h (n/2 samples).
func (m *imdct) transformHalf(h, in []float32) {
	n := m.n
	n2, n4, n8 := n/2, n/4, n/8
	in = in[:n2]
	h = h[:n2]
	zr, zi := m.zr[:n4], m.zi[:n4]
	tc, ts := m.tcos[:n4], m.tsin[:n4]
	for k := 0; k < n4; k++ {
		a := in[n2-1-2*k]
		b := in[2*k]
		// Negated pre-rotation: the transform below runs in the inverse
		// direction (re/im swapped), which mirrors the output sign.
		zr[k] = b*ts[k] - a*tc[k]
		zi[k] = -(a*ts[k] + b*tc[k])
	}
	m.f.transform(zi, zr) // swapped: inverse-direction FFT
	for k := 0; k < n8; k++ {
		j0 := n8 - k - 1
		j1 := n8 + k
		r0 := zi[j0]*ts[j0] - zr[j0]*tc[j0]
		i1 := zi[j0]*tc[j0] + zr[j0]*ts[j0]
		r1 := zi[j1]*ts[j1] - zr[j1]*tc[j1]
		i0 := zi[j1]*tc[j1] + zr[j1]*ts[j1]
		h[2*j0], h[2*j0+1] = r0, i0
		h[2*j1], h[2*j1+1] = r1, i1
	}
}
