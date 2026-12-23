package opus

import (
	"errors"
	"math"
	"math/cmplx"
)

// opusCompare is the RFC 6716 opus_compare quality metric (src/
// opus_compare.c): ref is the 48 kHz stereo reference decode, dec the
// decoder under test at rate with nch channels. It returns the quality Q
// (pass when Q >= 0) and the internal weighted error.
func opusCompare(ref []int16, dec []int16, nch, rate int) (q float64, werr float64, err error) {
	const (
		nbands  = 21
		nfreqs  = 240
		winSize = 480
		winStep = 120
	)
	bands := [nbands + 1]int{0, 2, 4, 6, 8, 10, 12, 14, 16, 20, 24, 28, 32, 40, 48, 56, 68, 80, 96, 120, 156, 200}
	ybands := nbands
	yfreqs := nfreqs
	downsample := 1
	switch rate {
	case 48000:
	case 8000:
		ybands = 13
	case 12000:
		ybands = 15
	case 16000:
		ybands = 17
	case 24000:
		ybands = 19
	default:
		return 0, 0, errors.New("bad rate")
	}
	downsample = 48000 / rate
	yfreqs = nfreqs / downsample

	xlength := len(ref) / 2
	x := make([]float32, 2*xlength)
	for i := range x {
		x[i] = float32(ref[i])
	}
	if nch == 1 {
		for i := 0; i < xlength; i++ {
			x[i] = .5 * (x[2*i] + x[2*i+1])
		}
		x = x[:xlength]
	}
	ylength := len(dec) / nch
	y := make([]float32, ylength*nch)
	for i := range y {
		y[i] = float32(dec[i])
	}
	if xlength != ylength*downsample {
		return 0, 0, errors.New("sample counts do not match")
	}
	if xlength < winSize {
		return 0, 0, errors.New("too short")
	}
	nframes := (xlength - winSize + winStep) / winStep
	xb := make([]float32, nframes*nbands*nch)
	X := make([]float32, nframes*nfreqs*nch)
	Y := make([]float32, nframes*yfreqs*nch)
	bandEnergy(xb, X, bands[:], nbands, x, nch, nframes, winSize, winStep, 1)
	bandEnergy(nil, Y, bands[:], ybands, y, nch, nframes, winSize/downsample, winStep/downsample, downsample)
	for xi := 0; xi < nframes; xi++ {
		for bi := 1; bi < nbands; bi++ {
			for ci := 0; ci < nch; ci++ {
				xb[(xi*nbands+bi)*nch+ci] += 0.1 * xb[(xi*nbands+bi-1)*nch+ci]
			}
		}
		for bi := nbands - 1; bi > 0; {
			bi--
			for ci := 0; ci < nch; ci++ {
				xb[(xi*nbands+bi)*nch+ci] += 0.03 * xb[(xi*nbands+bi+1)*nch+ci]
			}
		}
		if xi > 0 {
			for bi := 0; bi < nbands; bi++ {
				for ci := 0; ci < nch; ci++ {
					xb[(xi*nbands+bi)*nch+ci] += 0.5 * xb[((xi-1)*nbands+bi)*nch+ci]
				}
			}
		}
		if nch == 2 {
			for bi := 0; bi < nbands; bi++ {
				l := xb[(xi*nbands+bi)*nch]
				r := xb[(xi*nbands+bi)*nch+1]
				xb[(xi*nbands+bi)*nch] += 0.01 * r
				xb[(xi*nbands+bi)*nch+1] += 0.01 * l
			}
		}
		for bi := 0; bi < ybands; bi++ {
			for xj := bands[bi]; xj < bands[bi+1]; xj++ {
				for ci := 0; ci < nch; ci++ {
					X[(xi*nfreqs+xj)*nch+ci] += 0.1 * xb[(xi*nbands+bi)*nch+ci]
					Y[(xi*yfreqs+xj)*nch+ci] += 0.1 * xb[(xi*nbands+bi)*nch+ci]
				}
			}
		}
	}
	for bi := 0; bi < ybands; bi++ {
		for xj := bands[bi]; xj < bands[bi+1]; xj++ {
			for ci := 0; ci < nch; ci++ {
				xtmp := X[xj*nch+ci]
				ytmp := Y[xj*nch+ci]
				for xi := 1; xi < nframes; xi++ {
					xtmp2 := X[(xi*nfreqs+xj)*nch+ci]
					ytmp2 := Y[(xi*yfreqs+xj)*nch+ci]
					X[(xi*nfreqs+xj)*nch+ci] += xtmp
					Y[(xi*yfreqs+xj)*nch+ci] += ytmp
					xtmp = xtmp2
					ytmp = ytmp2
				}
			}
		}
	}
	var maxCompare int
	switch rate {
	case 48000:
		maxCompare = bands[nbands]
	case 12000:
		maxCompare = bands[ybands]
	default:
		maxCompare = bands[ybands] - 3
	}
	e := 0.0
	for xi := 0; xi < nframes; xi++ {
		ef := 0.0
		for bi := 0; bi < ybands; bi++ {
			eb := 0.0
			for xj := bands[bi]; xj < bands[bi+1] && xj < maxCompare; xj++ {
				for ci := 0; ci < nch; ci++ {
					re := Y[(xi*yfreqs+xj)*nch+ci] / X[(xi*nfreqs+xj)*nch+ci]
					im := float32(float64(re) - math.Log(float64(re)) - 1)
					if xj >= 79 && xj <= 81 {
						im *= 0.1
					}
					if xj == 80 {
						im *= 0.1
					}
					eb += float64(im)
				}
			}
			eb /= float64((bands[bi+1] - bands[bi]) * nch)
			ef += eb * eb
		}
		ef /= nbands
		ef *= ef
		e += ef * ef
	}
	e = math.Pow(e/float64(nframes), 1.0/16)
	q = 100 * (1 - 0.5*math.Log(1+e)/math.Log(1.13))
	return q, e, nil
}

func bandEnergy(out, ps []float32, bands []int, nb int, in []float32, nch, nframes, winSz, step, downsample int) {
	window := make([]float32, winSz)
	x := make([]float32, nch*winSz)
	buf := make([]complex128, winSz)
	plan := newFFT(winSz)
	scratch := make([]complex128, 4*winSz)
	spec := make([]complex128, nch*winSz)
	psSz := winSz / 2
	const pi = float32(3.14159265)
	for j := 0; j < winSz; j++ {
		window[j] = 0.5 - 0.5*float32(math.Cos(float64((2*pi/float32(winSz-1))*float32(j))))
	}
	for xi := 0; xi < nframes; xi++ {
		for ci := 0; ci < nch; ci++ {
			for k := 0; k < winSz; k++ {
				x[ci*winSz+k] = window[k] * in[(xi*step+k)*nch+ci]
			}
		}
		for ci := 0; ci < nch; ci++ {
			for k := 0; k < winSz; k++ {
				buf[k] = complex(float64(x[ci*winSz+k]), 0)
			}
			plan.run(spec[ci*winSz:(ci+1)*winSz], buf, winSz, 1, scratch)
		}
		xj := 0
		for bi := 0; bi < nb; bi++ {
			var p [2]float32
			for ; xj < bands[bi+1]; xj++ {
				for ci := 0; ci < nch; ci++ {
					v := spec[ci*winSz+xj]
					re := float32(real(v)) * float32(downsample)
					im := float32(imag(v)) * float32(downsample)
					e := re*re + im*im + 100000
					ps[(xi*psSz+xj)*nch+ci] = e
					p[ci] += e
				}
			}
			if out != nil {
				out[(xi*nb+bi)*nch] = p[0] / float32(bands[bi+1]-bands[bi])
				if nch == 2 {
					out[(xi*nb+bi)*nch+1] = p[1] / float32(bands[bi+1]-bands[bi])
				}
			}
		}
	}
}

// fftPlan is a mixed-radix (2, 3, 5) DFT of size n (test helper
// replacing opus_compare's direct O(N^2) DFT; same values to float
// precision).
type fftPlan struct {
	n   int
	tw  []complex128 // exp(-2 pi i k / n)
	buf []complex128
}

func newFFT(n int) *fftPlan {
	p := &fftPlan{n: n, tw: make([]complex128, n), buf: make([]complex128, 2*n)}
	for k := range p.tw {
		p.tw[k] = cmplx.Exp(complex(0, -2*math.Pi*float64(k)/float64(n)))
	}
	return p
}

// run transforms in (read with stride) of length n into out.
func (p *fftPlan) run(out, in []complex128, n, stride int, scratch []complex128) {
	if n == 1 {
		out[0] = in[0]
		return
	}
	r := 0
	for _, f := range []int{2, 3, 5} {
		if n%f == 0 {
			r = f
			break
		}
	}
	step := p.n / n
	if r == 0 {
		for k := 0; k < n; k++ {
			var acc complex128
			for j := 0; j < n; j++ {
				acc += in[j*stride] * p.tw[(j*k*step)%p.n]
			}
			out[k] = acc
		}
		return
	}
	m := n / r
	sub := scratch[:n]
	for q := 0; q < r; q++ {
		p.run(sub[q*m:(q+1)*m], in[q*stride:], m, stride*r, scratch[n:])
	}
	for k := 0; k < n; k++ {
		acc := sub[k%m]
		for q := 1; q < r; q++ {
			acc += p.tw[(q*k*step)%p.n] * sub[q*m+k%m]
		}
		out[k] = acc
	}
}
