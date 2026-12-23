// CELT encoder DSP helpers: a port of the forward MDCT and forward FFT of
// libopus celt/mdct.c and kiss_fft.c, remove_doubling from celt/pitch.c
// and the float math helpers of celt/mathops.h used by the encoder
// (float build).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2003-2004 Mark Borgerding
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import "math"

const (
	combMaxPer = maxPeriod // COMBFILTER_MAXPERIOD
	leakBands  = 19
)

// fftScale is st->scale of the four static FFT states.
var fftScale = [4]float32{0.002083333, 0.004166667, 0.008333333, 0.016666667}

// celtLog2 is celt_log2 with FLOAT_APPROX, which libopus enables by
// default on x86 and ARM builds (the encoder's decisions use it; the
// bitstream does not depend on it).
func celtLog2(x float32) float32 {
	in := math.Float32bits(x)
	integer := int32(in>>23) - 127
	in -= uint32(integer) << 23
	frac := math.Float32frombits(in) - 1.5
	frac = -0.41445418 + frac*(0.95909232+frac*(-0.33951290+frac*0.16541097))
	return 1 + float32(integer) + frac
}

// celtExp2Approx is celt_exp2 with FLOAT_APPROX.
func celtExp2Approx(x float32) float32 {
	integer := int32(math.Floor(float64(x)))
	if integer < -50 {
		return 0
	}
	frac := x - float32(integer)
	f := 0.99992522 + frac*(0.69583354+frac*(0.22606716+0.078024523*frac))
	r := (math.Float32bits(f) + uint32(integer)<<23) & 0x7fffffff
	return math.Float32frombits(r)
}

// fastAtan2f is mathops.h fast_atan2f.
func fastAtan2f(y, x float32) float32 {
	const (
		cA = float32(0.43157974)
		cB = float32(0.67848403)
		cC = float32(0.08595542)
		cE = float32(3.141592653) / 2
	)
	x2 := x * x
	y2 := y * y
	if x2+y2 < 1e-18 {
		return 0
	}
	if x2 < y2 {
		den := (y2 + cB*x2) * (y2 + cC*x2)
		r := -x * y * (y2 + cA*x2) / den
		if y < 0 {
			return r - cE
		}
		return r + cE
	}
	den := (x2 + cB*y2) * (x2 + cC*y2)
	r := x * y * (x2 + cA*y2) / den
	if y < 0 {
		r -= cE
	} else {
		r += cE
	}
	if x*y < 0 {
		return r + cE
	}
	return r - cE
}

// FastAtan2 exposes fast_atan2f to the Opus analysis code.
func FastAtan2(y, x float32) float32 { return fastAtan2f(y, x) }

// celtMaxabs16 is celt_maxabs16.
func celtMaxabs16(x []float32) float32 {
	var maxv, minv float32
	for _, v := range x {
		maxv = max(maxv, v)
		minv = min(minv, v)
	}
	return max(maxv, -minv)
}

// mdctForward is clt_mdct_forward for the static 1920-point MDCT: the
// windowed input in[0:n/2+overlap] gives n/2 coefficients written to
// out[0], out[stride], ... buf is FFT scratch (480 entries).
func mdctForward(in, out []float32, shift, stride int, buf []cpx, f []float32) {
	n := 1920
	trig := mdctTwiddles960[:]
	for i := 0; i < shift; i++ {
		n >>= 1
		trig = trig[n:]
	}
	n2 := n >> 1
	n4 := n >> 2
	st := &fftStates[shift]
	scale := fftScale[shift]
	f = f[:n2]
	w := window120[:]
	// Window, shuffle, fold.
	{
		xp1 := overlap >> 1
		xp2 := n2 - 1 + overlap>>1
		wp1 := overlap >> 1
		wp2 := overlap>>1 - 1
		yp := 0
		i := 0
		for ; i < (overlap+3)>>2; i++ {
			f[yp] = w[wp2]*in[xp1+n2] + w[wp1]*in[xp2]
			f[yp+1] = w[wp1]*in[xp1] - w[wp2]*in[xp2-n2]
			yp += 2
			xp1 += 2
			xp2 -= 2
			wp1 += 2
			wp2 -= 2
		}
		wp1 = 0
		wp2 = overlap - 1
		for ; i < n4-((overlap+3)>>2); i++ {
			f[yp] = in[xp2]
			f[yp+1] = in[xp1]
			yp += 2
			xp1 += 2
			xp2 -= 2
		}
		for ; i < n4; i++ {
			f[yp] = -(w[wp1] * in[xp1-n2]) + w[wp2]*in[xp2]
			f[yp+1] = w[wp2]*in[xp1] + w[wp1]*in[xp2+n2]
			yp += 2
			xp1 += 2
			xp2 -= 2
			wp1 += 2
			wp2 -= 2
		}
	}
	// Pre-rotation.
	f2 := buf[:n4]
	bitrev := st.bitrev[:n4]
	for i := 0; i < n4; i++ {
		t0 := trig[i]
		t1 := trig[n4+i]
		re := f[2*i]
		im := f[2*i+1]
		yr := re*t0 - im*t1
		yi := im*t0 + re*t1
		f2[bitrev[i]] = cpx{scale * yr, scale * yi}
	}
	fftImpl(st, f2)
	// Post-rotation.
	yp1 := 0
	yp2 := stride * (n2 - 1)
	for i := 0; i < n4; i++ {
		fp := f2[i]
		yr := fp.i*trig[n4+i] - fp.r*trig[i]
		yi := fp.r*trig[n4+i] + fp.i*trig[i]
		out[yp1] = yr
		out[yp2] = yi
		yp1 += 2 * stride
		yp2 -= 2 * stride
	}
}

// FFT480 is opus_fft on the 480-point state (used by the Opus tonality
// analysis): in and out hold interleaved re/im pairs.
func FFT480(in, out []float32) {
	st := &fftStates[0]
	var buf [480]cpx
	scale := fftScale[0]
	for i := 0; i < 480; i++ {
		buf[st.bitrev[i]] = cpx{scale * in[2*i], scale * in[2*i+1]}
	}
	fftImpl(st, buf[:])
	for i := 0; i < 480; i++ {
		out[2*i] = buf[i].r
		out[2*i+1] = buf[i].i
	}
}

// encPitchScratch is pitch_search working memory sized for the encoder's
// prefilter search (len 960, max_pitch 979).
type encPitchScratch struct {
	xlp4  [maxFrame >> 2]float32
	ylp4  [(maxFrame + combMaxPer) >> 2]float32
	xcorr [combMaxPer >> 1]float32
}

// encPitchSearch is pitch_search (float) with encoder-sized scratch.
func encPitchSearch(xlp, y []float32, length, maxPitch int, s *encPitchScratch) int {
	var bestPitch [2]int
	lag := length + maxPitch
	xlp4 := s.xlp4[:length>>2]
	ylp4 := s.ylp4[:lag>>2]
	xcorr := s.xcorr[:maxPitch>>1]
	for j := range xlp4 {
		xlp4[j] = xlp[2*j]
	}
	for j := range ylp4 {
		ylp4[j] = y[2*j]
	}
	pitchXcorr(xlp4, ylp4, xcorr, length>>2, maxPitch>>2)
	findBestPitch(xcorr, ylp4, length>>2, maxPitch>>2, &bestPitch)
	for i := 0; i < maxPitch>>1; i++ {
		xcorr[i] = 0
		if abs(i-2*bestPitch[0]) > 2 && abs(i-2*bestPitch[1]) > 2 {
			continue
		}
		sum := innerProd(xlp, y[i:], length>>1)
		xcorr[i] = max(-1, sum)
	}
	findBestPitch(xcorr, y, length>>1, maxPitch>>1, &bestPitch)
	offset := 0
	if bestPitch[0] > 0 && bestPitch[0] < (maxPitch>>1)-1 {
		a := xcorr[bestPitch[0]-1]
		b := xcorr[bestPitch[0]]
		c := xcorr[bestPitch[0]+1]
		if c-a > .7*(b-a) {
			offset = 1
		} else if a-c > .7*(b-c) {
			offset = -1
		}
	}
	return 2*bestPitch[0] - offset
}

func dualInnerProd(x, y01, y02 []float32, n int) (xy1, xy2 float32) {
	x = x[:n]
	y01 = y01[:n]
	y02 = y02[:n]
	for i := range x {
		xy1 += x[i] * y01[i]
		xy2 += x[i] * y02[i]
	}
	return
}

func computePitchGain(xy, xx, yy float32) float32 {
	return xy / celtSqrt(1+xx*yy)
}

var secondCheck = [16]int{0, 0, 3, 2, 3, 2, 5, 2, 3, 2, 3, 2, 5, 2, 3, 2}

// removeDoubling is remove_doubling (float). x is the downsampled signal
// with maxperiod/2 samples of history before the analysed part.
func removeDoubling(x []float32, maxperiod, minperiod, n int, t0p *int, prevPeriod int, prevGain float32, yyLookup []float32) float32 {
	minperiod0 := minperiod
	maxperiod /= 2
	minperiod /= 2
	*t0p /= 2
	prevPeriod /= 2
	n /= 2
	xo := maxperiod // x[xo] is C's x after x += maxperiod
	if *t0p >= maxperiod {
		*t0p = maxperiod - 1
	}
	t := *t0p
	t0 := t
	yyLookup = yyLookup[:maxperiod+1]
	xx, xy := dualInnerProd(x[xo:], x[xo:], x[xo-t0:], n)
	yyLookup[0] = xx
	yy := xx
	for i := 1; i <= maxperiod; i++ {
		yy = yy + x[xo-i]*x[xo-i] - x[xo+n-i]*x[xo+n-i]
		yyLookup[i] = max(0, yy)
	}
	yy = yyLookup[t0]
	bestXY := xy
	bestYY := yy
	g0 := computePitchGain(xy, xx, yy)
	g := g0
	for k := 2; k <= 15; k++ {
		t1 := int(uint32(2*t0+k) / uint32(2*k))
		if t1 < minperiod {
			break
		}
		var t1b int
		if k == 2 {
			if t1+t0 > maxperiod {
				t1b = t0
			} else {
				t1b = t0 + t1
			}
		} else {
			t1b = int(uint32(2*secondCheck[k]*t0+k) / uint32(2*k))
		}
		var xy2 float32
		xy, xy2 = dualInnerProd(x[xo:], x[xo-t1:], x[xo-t1b:], n)
		xy = .5 * (xy + xy2)
		yy = .5 * (yyLookup[t1] + yyLookup[t1b])
		g1 := computePitchGain(xy, xx, yy)
		var cont float32
		if abs(t1-prevPeriod) <= 1 {
			cont = prevGain
		} else if abs(t1-prevPeriod) <= 2 && 5*k*k < t0 {
			cont = .5 * prevGain
		}
		thresh := max(.3, .7*g0-cont)
		if t1 < 3*minperiod {
			thresh = max(.4, .85*g0-cont)
		} else if t1 < 2*minperiod {
			thresh = max(.5, .9*g0-cont)
		}
		if g1 > thresh {
			bestXY = xy
			bestYY = yy
			t = t1
			g = g1
		}
	}
	bestXY = max(0, bestXY)
	var pg float32
	if bestYY <= bestXY {
		pg = 1
	} else {
		pg = bestXY / (bestYY + 1)
	}
	var xcorr [3]float32
	for k := 0; k < 3; k++ {
		xcorr[k] = innerProd(x[xo:], x[xo-(t+k-1):], n)
	}
	offset := 0
	if xcorr[2]-xcorr[0] > .7*(xcorr[1]-xcorr[0]) {
		offset = 1
	} else if xcorr[0]-xcorr[2] > .7*(xcorr[1]-xcorr[2]) {
		offset = -1
	}
	if pg > g {
		pg = g
	}
	*t0p = 2*t + offset
	if *t0p < minperiod0 {
		*t0p = minperiod0
	}
	return pg
}
