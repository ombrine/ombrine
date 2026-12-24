// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import "math"

// HF generation (ISO/IEC 14496-3 4.6.18.6) and HF adjustment (4.6.18.7).
//
// Buffers, in QMF subsamples ("slots" below; one SBR time slot is RATE = 2
// subsamples):
//
//   - xLow[0..39][k] is XLow: slots 0..7 are the last tHFGen slots of the
//     previous frame's analysis, slots 8..39 this frame's analysis.
//   - xh[s][k] holds XHigh and, after the adjustment, Y, both at index
//     l + tHFAdj for subsample l of the frame. The adjustment of a frame
//     may run past its end (up to tE(LE) = numTimeSlots+3); that part is
//     kept for the next frame (Y' in 4.6.18.5).

// newBw is Table 4.175, indexed by the previous and the current
// bs_invf_mode.
var newBw = [4][4]float32{
	{0.0, 0.6, 0.9, 0.98},
	{0.6, 0.75, 0.9, 0.98},
	{0.0, 0.75, 0.9, 0.98},
	{0.0, 0.75, 0.9, 0.98},
}

// limGain is limGain of 4.6.18.7.5, indexed by bs_limiter_gains.
var limGain = [4]float64{0.70795, 1.0, 1.41254, 1e10}

// hSmooth is the gain smoothing filter of 4.6.18.7.6; hSmooth[j]
// weights the gain j subsamples back.
var hSmooth = [5]float32{0.33333333333333, 0.30150283239582, 0.21816949906249, 0.11516383427084, 0.03183050093751}

const xhSlots = 2*(sbrSlots+3) + sbrHFAdj + 2 // highest Y index plus margin

// hfGenerate computes the chirp factors and fills XHigh for the frame's
// envelope span (4.6.18.6).
func (t *sbrElem) hfGenerate(c *sbrChan) {
	f := &t.freq
	d := &c.fd
	// Chirp factors (4.6.18.6.2).
	for i := 0; i < f.nQ; i++ {
		nb := newBw[c.prevInvf[i]][d.invf[i]]
		var tmp float32
		if nb < c.bw[i] {
			tmp = 0.75*nb + 0.25*c.bw[i]
		} else {
			tmp = 0.90625*nb + 0.09375*c.bw[i]
		}
		if tmp < 0.015625 {
			tmp = 0
		}
		c.bw[i] = tmp
		c.prevInvf[i] = d.invf[i]
	}
	// Linear prediction coefficients of the source subbands (covariance
	// method, 4.6.18.6.2).
	var a0, a1 [32]complex64
	for p := 0; p < f.k0; p++ {
		a0[p], a1[p] = lpcCoefs(&c.xLow, p)
	}
	// Patching (4.6.18.6.3).
	g := &d.grid
	from, to := sbrRate*g.tE[0], sbrRate*g.tE[g.numEnv]
	k := f.kx
	for i := 0; i < f.numPatches; i++ {
		for x := 0; x < f.patchNum[i]; x++ {
			p := f.patchStart[i] + x
			bw := c.bw[f.noiseOf[k]]
			c0 := complex(bw, 0) * a0[p]
			c1 := complex(bw*bw, 0) * a1[p]
			for l := from; l < to; l++ {
				s := l + sbrHFAdj
				c.xh[s][k] = c.xLow[s][p] + c0*c.xLow[s-1][p] + c1*c.xLow[s-2][p]
			}
			k++
		}
	}
}

const sbrRate = 2 // RATE: QMF subsamples per time slot

// lpcCoefs returns alpha0 and alpha1 of subband p.
func lpcCoefs(x *[sbrCols + sbrHFGen][32]complex64, p int) (complex64, complex64) {
	// phi(i,j) = sum_{n=0}^{37} X(n-i+2) conj(X(n-j+2)).
	var r01, r02, r12 complex128
	var r11, r22 float64
	for n := 0; n < sbrCols+6; n++ {
		x0 := complex128(x[n+2][p])
		x1 := complex128(x[n+1][p])
		x2 := complex128(x[n][p])
		r01 += x0 * cmplxConj(x1)
		r02 += x0 * cmplxConj(x2)
		r12 += x1 * cmplxConj(x2)
		r11 += real(x1)*real(x1) + imag(x1)*imag(x1)
		r22 += real(x2)*real(x2) + imag(x2)*imag(x2)
	}
	det := r22*r11 - (real(r12)*real(r12)+imag(r12)*imag(r12))/(1+1e-6)
	var a0, a1 complex128
	if det != 0 {
		a1 = (r01*r12 - r02*complex(r11, 0)) / complex(det, 0)
	}
	if r11 != 0 {
		a0 = -(r01 + a1*cmplxConj(r12)) / complex(r11, 0)
	}
	if cabs2(a0) >= 16 || cabs2(a1) >= 16 || a0 != a0 || a1 != a1 {
		return 0, 0
	}
	return complex64(a0), complex64(a1)
}

func cmplxConj(z complex128) complex128 { return complex(real(z), -imag(z)) }

func cabs2(z complex128) float64 { return real(z)*real(z) + imag(z)*imag(z) }

// hfAdjust turns XHigh into Y in place for the frame's envelopes
// (4.6.18.7).
func (t *sbrElem) hfAdjust(c *sbrChan, reset bool) {
	f := &t.freq
	d := &c.fd
	g := &d.grid
	kx, M := f.kx, f.m
	le := g.numEnv

	lAPrev := -1
	if c.prevLA == c.prevLE {
		lAPrev = 0
	}
	hsl := 4
	if t.hdr.smoothing == 1 {
		hsl = 0
	}
	if reset {
		c.indexNoise = 0
	}
	// High resolution band of each subband carrying a sinusoid, and the
	// subband in its middle (4.6.18.7.2).
	var sineIdx [sbrMaxBands]bool // S_IndexMapped for the current envelope
	var gl, ql, sl [sbrMaxBands]float32
	i0 := sbrRate * g.tE[0]
	firstGain := true

	for l := 0; l < le; l++ {
		r := g.freqRes[l]
		lo, hi := sbrRate*g.tE[l], sbrRate*g.tE[l+1]
		// Noise floor of this envelope.
		nq := 0
		if g.numNoise == 2 && g.tE[l] >= g.tQ[1] {
			nq = 1
		}
		noAttack := l != g.lA && l != lAPrev
		// Sinusoid mapping.
		for k := kx; k < kx+M; k++ {
			sineIdx[k] = false
		}
		for j := 0; j < f.n[1]; j++ {
			if !d.harmonic[j] {
				continue
			}
			mid := (f.fTable[1][j+1] + f.fTable[1][j]) / 2
			if l >= g.lA || c.sinePrev[mid] {
				sineIdx[mid] = true
			}
		}
		// Current envelope estimate (4.6.18.7.3) and per-subband levels
		// (4.6.18.7.4, 4.6.18.7.5).
		var eCurr, eOrig, qm, sm, gain [sbrMaxBands]float64
		var sMapped [sbrMaxBands]bool
		inv := 1 / float64(hi-lo)
		for k := kx; k < kx+M; k++ {
			var e float64
			for s := lo + sbrHFAdj; s < hi+sbrHFAdj; s++ {
				v := c.xh[s][k]
				e += float64(real(v))*float64(real(v)) + float64(imag(v))*float64(imag(v))
			}
			eCurr[k] = e * inv
		}
		for b := 0; b < f.n[r]; b++ {
			k0, k1 := f.fTable[r][b], f.fTable[r][b+1]
			if t.hdr.interpolFreq == 0 {
				var e float64
				for k := k0; k < k1; k++ {
					e += eCurr[k]
				}
				e /= float64(k1 - k0)
				for k := k0; k < k1; k++ {
					eCurr[k] = e
				}
			}
			any := false
			for k := k0; k < k1; k++ {
				any = any || sineIdx[k]
			}
			for k := k0; k < k1; k++ {
				eOrig[k] = float64(d.eOrig[l][b])
				sMapped[k] = any
			}
		}
		for k := kx; k < kx+M; k++ {
			q := float64(d.qOrig[nq][f.noiseOf[k]])
			qm[k] = math.Sqrt(eOrig[k] * q / (1 + q))
			if sineIdx[k] {
				sm[k] = math.Sqrt(eOrig[k] / (1 + q))
			}
			if !sMapped[k] {
				dl := 1.0
				if !noAttack {
					dl = 0
				}
				gain[k] = math.Sqrt(eOrig[k] / ((1 + eCurr[k]) * (1 + dl*q)))
			} else {
				gain[k] = math.Sqrt(eOrig[k] / (1 + eCurr[k]) * q / (1 + q))
			}
		}
		// Limiter (4.6.18.7.5).
		var sumOrig, sumCurr, sumOut [sbrMaxLim + 1]float64
		for k := kx; k < kx+M; k++ {
			b := f.limOf[k]
			sumOrig[b] += eOrig[k]
			sumCurr[b] += eCurr[k]
		}
		const eps0 = 1e-12
		for k := kx; k < kx+M; k++ {
			b := f.limOf[k]
			gMax := math.Min(math.Sqrt((eps0+sumOrig[b])/(eps0+sumCurr[b]))*limGain[t.hdr.limiterGains], 1e5)
			if gain[k] > 0 {
				qm[k] = math.Min(qm[k], qm[k]*gMax/gain[k])
			}
			gain[k] = math.Min(gain[k], gMax)
			out := eCurr[k]*gain[k]*gain[k] + sm[k]*sm[k]
			if sm[k] == 0 && noAttack {
				out += qm[k] * qm[k]
			}
			sumOut[b] += out
		}
		for k := kx; k < kx+M; k++ {
			b := f.limOf[k]
			boost := math.Min(math.Sqrt((eps0+sumOrig[b])/(eps0+sumOut[b])), 1.584893192)
			gl[k] = float32(gain[k] * boost)
			ql[k] = float32(qm[k] * boost)
			sl[k] = float32(sm[k] * boost)
		}
		// Gain smoothing history (4.6.18.7.6): on reset the history
		// starts with the first envelope's values.
		if firstGain {
			firstGain = false
			if reset || !c.histOK {
				for h := 0; h < 4; h++ {
					for k := kx; k < kx+M; k++ {
						c.gHist[h][k] = gl[k]
						c.qHist[h][k] = ql[k]
					}
				}
				c.histOK = true
			}
		}
		// Assemble (4.6.18.7.6).
		smooth := hsl != 0 && noAttack
		for i := lo; i < hi; i++ {
			s := i + sbrHFAdj
			fs := (c.indexSine + i - i0) & 3
			// gHist[0] is the newest of the last four gains.
			for k := kx; k < kx+M; k++ {
				gc, qc := gl[k], ql[k]
				gf, qf := gc, qc
				if smooth {
					gf = hSmooth[0]*gc + hSmooth[1]*c.gHist[0][k] + hSmooth[2]*c.gHist[1][k] +
						hSmooth[3]*c.gHist[2][k] + hSmooth[4]*c.gHist[3][k]
					qf = hSmooth[0]*qc + hSmooth[1]*c.qHist[0][k] + hSmooth[2]*c.qHist[1][k] +
						hSmooth[3]*c.qHist[2][k] + hSmooth[4]*c.qHist[3][k]
				}
				c.gHist[3][k], c.gHist[2][k], c.gHist[1][k], c.gHist[0][k] = c.gHist[2][k], c.gHist[1][k], c.gHist[0][k], gc
				c.qHist[3][k], c.qHist[2][k], c.qHist[1][k], c.qHist[0][k] = c.qHist[2][k], c.qHist[1][k], c.qHist[0][k], qc
				if !noAttack || sl[k] != 0 {
					qf = 0
				}
				y := c.xh[s][k] * complex(gf, 0)
				m := k - kx
				ni := (c.indexNoise + (i-i0)*M + m + 1) & 511
				y += complex(qf*sbrNoiseTable[2*ni], qf*sbrNoiseTable[2*ni+1])
				if sl[k] != 0 {
					re, im := sinRe[fs], sinIm[fs]
					if k&1 != 0 {
						im = -im
					}
					y += complex(sl[k]*re, sl[k]*im)
				}
				c.xh[s][k] = y
			}
		}
		if l == le-1 {
			for k := range c.sinePrev {
				c.sinePrev[k] = false
			}
			for k := kx; k < kx+M; k++ {
				c.sinePrev[k] = sineIdx[k]
			}
		}
	}
	n := sbrRate*g.tE[le] - i0
	c.indexNoise = (c.indexNoise + n*M) & 511
	c.indexSine = (c.indexSine + n) & 3
	c.prevLA, c.prevLE = g.lA, le
}

// phi_Re,sin and phi_Im,sin of 4.6.18.7.6.
var (
	sinRe = [4]float32{1, 0, -1, 0}
	sinIm = [4]float32{0, 1, 0, -1}
)
