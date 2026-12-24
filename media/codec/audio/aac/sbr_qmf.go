// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import "math"

// The complex QMF banks of the SBR tool (ISO/IEC 14496-3 4.6.18.4): the
// 32-band analysis bank (Figure 4.42), the 64-band synthesis bank (Figure
// 4.43) and the 32-band downsampled synthesis bank (Figure 4.44). The
// window c is Table 4.A.89 (qmfWindow in tables_gen.go).
//
// The modulation matrices are evaluated with FFTs. For the analysis,
//
//	W[k] = 2 sum_n u[n] exp(i pi (k+0.5)(2n-0.5)/64)
//	     = 2 exp(-i pi (k+0.5)/128) sum_n (u[n] exp(i pi n/64)) exp(2 pi i kn/64),
//
// a 64-point inverse DFT between two twiddle steps. The synthesis matrix
// N(k,n) = exp(i pi (k+0.5)(2n-255)/128)/64 factors the same way into a
// 128-point inverse DFT of the 64 band samples (zero padded), and the
// downsampled one (2n-127.5, 32 bands) into a 64-point inverse DFT.

// sbrQMF holds the transforms and twiddles of the banks; each tool owns
// one (the FFTs keep scratch buffers).
type sbrQMF struct {
	f64, f128 *fft
	anaPre    [64]complex64  // exp(i pi n/64)
	anaPost   [32]complex64  // 2 exp(-i pi (k+0.5)/128)
	synPre    [64]complex64  // exp(-i pi (k+0.5) 255/128)/64
	synPost   [128]complex64 // exp(i pi n/128)
	dsPre     [32]complex64  // exp(-i pi (k+0.5) 127.5/64)/64
	dsPost    [64]complex64  // exp(i pi n/64)
	re, im    [128]float32
}

func cis(a float64) complex64 { return complex(float32(math.Cos(a)), float32(math.Sin(a))) }

func newSBRQMF() *sbrQMF {
	q := &sbrQMF{f64: newFFT(64), f128: newFFT(128)}
	for n := 0; n < 64; n++ {
		q.anaPre[n] = cis(math.Pi * float64(n) / 64)
		q.dsPost[n] = cis(math.Pi * float64(n) / 64)
		q.synPre[n] = cis(-math.Pi*(float64(n)+0.5)*255/128) / 64
	}
	for k := 0; k < 32; k++ {
		q.anaPost[k] = 2 * cis(-math.Pi*(float64(k)+0.5)/128)
		q.dsPre[k] = cis(-math.Pi*(float64(k)+0.5)*127.5/64) / 64
	}
	for n := 0; n < 128; n++ {
		q.synPost[n] = cis(math.Pi * float64(n) / 128)
	}
	return q
}

// analyze runs one step of the analysis bank: in holds the next 32 time
// samples (oldest first), x is the 320-sample delay line (index 0
// newest) and out receives the 32 subband samples of the slot.
func (q *sbrQMF) analyze(x *[320]float32, in []float32, out []complex64) {
	copy(x[32:], x[:288])
	for n := 0; n < 32; n++ {
		x[n] = in[31-n]
	}
	re, im := q.re[:64], q.im[:64]
	for n := 0; n < 64; n++ {
		u := x[n]*qmfWindow[2*n] + x[n+64]*qmfWindow[2*(n+64)] +
			x[n+128]*qmfWindow[2*(n+128)] + x[n+192]*qmfWindow[2*(n+192)] +
			x[n+256]*qmfWindow[2*(n+256)]
		// conj(u * anaPre[n]) for the inverse DFT via a forward FFT.
		re[n] = u * real(q.anaPre[n])
		im[n] = -u * imag(q.anaPre[n])
	}
	q.f64.transform(re, im)
	for k := 0; k < 32; k++ {
		out[k] = q.anaPost[k] * complex(re[k], -im[k])
	}
}

// synthesize runs one step of the 64-band synthesis bank on the 64
// subband samples X of a slot, with v the 1280-sample delay line, and
// writes 64 output samples.
func (q *sbrQMF) synthesize(v *[1280]float32, X []complex64, out []float32) {
	copy(v[128:], v[:1152])
	re, im := q.re[:128], q.im[:128]
	for k := 0; k < 64; k++ {
		z := X[k] * q.synPre[k]
		re[k], im[k] = real(z), -imag(z)
	}
	for k := 64; k < 128; k++ {
		re[k], im[k] = 0, 0
	}
	q.f128.transform(re, im)
	for n := 0; n < 128; n++ {
		p := q.synPost[n]
		v[n] = real(p)*re[n] + imag(p)*im[n]
	}
	c := qmfWindow[:]
	for k := 0; k < 64; k++ {
		var s float32
		for n := 0; n < 5; n++ {
			s += v[256*n+k]*c[128*n+k] + v[256*n+192+k]*c[128*n+64+k]
		}
		out[k] = s
	}
}

// synthesizeDown runs one step of the 32-band downsampled synthesis bank
// on the 32 lowest subband samples of X, with v the 640-sample delay
// line, and writes 32 output samples.
func (q *sbrQMF) synthesizeDown(v *[1280]float32, X []complex64, out []float32) {
	copy(v[64:640], v[:576])
	re, im := q.re[:64], q.im[:64]
	for k := 0; k < 32; k++ {
		z := X[k] * q.dsPre[k]
		re[k], im[k] = real(z), -imag(z)
	}
	for k := 32; k < 64; k++ {
		re[k], im[k] = 0, 0
	}
	q.f64.transform(re, im)
	for n := 0; n < 64; n++ {
		p := q.dsPost[n]
		v[n] = real(p)*re[n] + imag(p)*im[n]
	}
	c := qmfWindow[:]
	for k := 0; k < 32; k++ {
		var s float32
		for n := 0; n < 5; n++ {
			s += v[128*n+k]*c[2*(64*n+k)] + v[128*n+96+k]*c[2*(64*n+32+k)]
		}
		out[k] = s
	}
}
