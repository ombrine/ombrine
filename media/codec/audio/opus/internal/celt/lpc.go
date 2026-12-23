// LPC and pitch analysis used by the packet loss concealment: a port of
// libopus celt/celt_lpc.c and celt/pitch.c (float build, generic C).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2009 Timothy B. Terriberry
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

// celtLPC is _celt_lpc (Levinson-Durbin).
func celtLPC(lpc []float32, ac []float32, p int) {
	errv := ac[0]
	clear(lpc[:p])
	if ac[0] > 1e-10 {
		for i := 0; i < p; i++ {
			var rr float32
			for j := 0; j < i; j++ {
				rr += lpc[j] * ac[i-j]
			}
			rr += ac[i+1]
			r := -(rr / errv)
			lpc[i] = r
			for j := 0; j < (i+1)>>1; j++ {
				tmp1 := lpc[j]
				tmp2 := lpc[i-1-j]
				lpc[j] = tmp1 + r*tmp2
				lpc[i-1-j] = tmp2 + r*tmp1
			}
			errv = errv - r*r*errv
			if errv <= .001*ac[0] {
				break
			}
		}
	}
}

// xcorrKernel is xcorr_kernel_c: sum[k] += x[j]*y[j+k] for k < 4.
func xcorrKernel(x, y []float32, sum *[4]float32, n int) {
	s0, s1, s2, s3 := sum[0], sum[1], sum[2], sum[3]
	y = y[:n+3]
	x = x[:n]
	for j := 0; j < n; j++ {
		t := x[j]
		s0 += t * y[j]
		s1 += t * y[j+1]
		s2 += t * y[j+2]
		s3 += t * y[j+3]
	}
	sum[0], sum[1], sum[2], sum[3] = s0, s1, s2, s3
}

// celtFIR is celt_fir_c: y[i] = x[i] + sum num[j]*x[i-j-1]; x must have
// ord samples of history before xi.
func celtFIR(x []float32, xi int, num []float32, y []float32, n, ord int) {
	var rnum [lpcOrder]float32
	for i := 0; i < ord; i++ {
		rnum[i] = num[ord-i-1]
	}
	i := 0
	for ; i < n-3; i += 4 {
		sum := [4]float32{x[xi+i], x[xi+i+1], x[xi+i+2], x[xi+i+3]}
		xcorrKernel(rnum[:ord], x[xi+i-ord:], &sum, ord)
		y[i] = sum[0]
		y[i+1] = sum[1]
		y[i+2] = sum[2]
		y[i+3] = sum[3]
	}
	for ; i < n; i++ {
		sum := x[xi+i]
		for j := 0; j < ord; j++ {
			sum += rnum[j] * x[xi+i+j-ord]
		}
		y[i] = sum
	}
}

// celtIIR is celt_iir (non-SMALL_FOOTPRINT); x and y may alias. ybuf is
// scratch of at least n+ord entries.
func celtIIR(x []float32, den []float32, y []float32, n, ord int, mem []float32, ybuf []float32) {
	var rden [lpcOrder]float32
	for i := 0; i < ord; i++ {
		rden[i] = den[ord-i-1]
	}
	yy := ybuf[:n+ord]
	i := 0
	for ; i < ord; i++ {
		yy[i] = -mem[ord-i-1]
	}
	for ; i < n+ord; i++ {
		yy[i] = 0
	}
	i = 0
	for ; i < n-3; i += 4 {
		sum := [4]float32{x[i], x[i+1], x[i+2], x[i+3]}
		xcorrKernel(rden[:ord], yy[i:], &sum, ord)
		yy[i+ord] = -sum[0]
		y[i] = sum[0]
		sum[1] += yy[i+ord] * den[0]
		yy[i+ord+1] = -sum[1]
		y[i+1] = sum[1]
		sum[2] += yy[i+ord+1] * den[0]
		sum[2] += yy[i+ord] * den[1]
		yy[i+ord+2] = -sum[2]
		y[i+2] = sum[2]
		sum[3] += yy[i+ord+2] * den[0]
		sum[3] += yy[i+ord+1] * den[1]
		sum[3] += yy[i+ord] * den[2]
		yy[i+ord+3] = -sum[3]
		y[i+3] = sum[3]
	}
	for ; i < n; i++ {
		sum := x[i]
		for j := 0; j < ord; j++ {
			sum -= rden[j] * yy[i+j]
		}
		yy[i+ord] = sum
		y[i] = sum
	}
	for i := 0; i < ord; i++ {
		mem[i] = y[n-i-1]
	}
}

// celtAutocorr is _celt_autocorr (float). xx is scratch of n entries.
func celtAutocorr(x []float32, ac []float32, window []float32, ovl, lag, n int, xx []float32) {
	fastN := n - lag
	xp := x[:n]
	if ovl != 0 {
		copy(xx[:n], x[:n])
		for i := 0; i < ovl; i++ {
			xx[i] = x[i] * window[i]
			xx[n-i-1] = x[n-i-1] * window[i]
		}
		xp = xx[:n]
	}
	pitchXcorr(xp, xp, ac, fastN, lag+1)
	for k := 0; k <= lag; k++ {
		var d float32
		for i := k + fastN; i < n; i++ {
			d += xp[i] * xp[i-k]
		}
		ac[k] += d
	}
}

// pitchXcorr is celt_pitch_xcorr_c (unrolled version).
func pitchXcorr(x, y []float32, xcorr []float32, n, maxPitch int) {
	i := 0
	for ; i < maxPitch-3; i += 4 {
		var sum [4]float32
		xcorrKernel(x, y[i:], &sum, n)
		xcorr[i] = sum[0]
		xcorr[i+1] = sum[1]
		xcorr[i+2] = sum[2]
		xcorr[i+3] = sum[3]
	}
	for ; i < maxPitch; i++ {
		xcorr[i] = innerProd(x, y[i:], n)
	}
}

func findBestPitch(xcorr []float32, y []float32, n, maxPitch int, bestPitch *[2]int) {
	syy := float32(1)
	bestNum := [2]float32{-1, -1}
	bestDen := [2]float32{0, 0}
	bestPitch[0] = 0
	bestPitch[1] = 1
	for j := 0; j < n; j++ {
		syy += y[j] * y[j]
	}
	for i := 0; i < maxPitch; i++ {
		if xcorr[i] > 0 {
			xc := xcorr[i]
			xc *= 1e-12
			num := xc * xc
			if num*bestDen[1] > bestNum[1]*syy {
				if num*bestDen[0] > bestNum[0]*syy {
					bestNum[1] = bestNum[0]
					bestDen[1] = bestDen[0]
					bestPitch[1] = bestPitch[0]
					bestNum[0] = num
					bestDen[0] = syy
					bestPitch[0] = i
				} else {
					bestNum[1] = num
					bestDen[1] = syy
					bestPitch[1] = i
				}
			}
		}
		syy += y[i+n]*y[i+n] - y[i]*y[i]
		syy = max(1, syy)
	}
}

func celtFIR5(x []float32, num *[5]float32, n int) {
	num0, num1, num2, num3, num4 := num[0], num[1], num[2], num[3], num[4]
	var mem0, mem1, mem2, mem3, mem4 float32
	for i := 0; i < n; i++ {
		sum := x[i]
		sum += num0 * mem0
		sum += num1 * mem1
		sum += num2 * mem2
		sum += num3 * mem3
		sum += num4 * mem4
		mem4 = mem3
		mem3 = mem2
		mem2 = mem1
		mem1 = mem0
		mem0 = x[i]
		x[i] = sum
	}
}

// pitchDownsample is pitch_downsample (float).
func pitchDownsample(x [][]float32, xlp []float32, length, c int, xx []float32) {
	var ac [5]float32
	tmp := float32(1)
	var lpc [4]float32
	var lpc2 [5]float32
	c1 := float32(.8)
	x0 := x[0]
	for i := 1; i < length>>1; i++ {
		xlp[i] = .25*x0[2*i-1] + .25*x0[2*i+1] + .5*x0[2*i]
	}
	xlp[0] = .25*x0[1] + .5*x0[0]
	if c == 2 {
		x1 := x[1]
		for i := 1; i < length>>1; i++ {
			xlp[i] += .25*x1[2*i-1] + .25*x1[2*i+1] + .5*x1[2*i]
		}
		xlp[0] += .25*x1[1] + .5*x1[0]
	}
	celtAutocorr(xlp, ac[:], nil, 0, 4, length>>1, xx)
	ac[0] *= 1.0001
	for i := 1; i <= 4; i++ {
		k := float32(.008) * float32(i)
		ac[i] -= ac[i] * k * k
	}
	celtLPC(lpc[:], ac[:], 4)
	for i := 0; i < 4; i++ {
		tmp = .9 * tmp
		lpc[i] = lpc[i] * tmp
	}
	lpc2[0] = lpc[0] + .8
	lpc2[1] = lpc[1] + c1*lpc[0]
	lpc2[2] = lpc[2] + c1*lpc[1]
	lpc2[3] = lpc[3] + c1*lpc[2]
	lpc2[4] = c1 * lpc[3]
	celtFIR5(xlp, &lpc2, length>>1)
}

type pitchScratch struct {
	xlp4  [decodeBufSz >> 2]float32
	ylp4  [decodeBufSz >> 2]float32
	xcorr [plcPitchLagMax >> 1]float32
}

// pitchSearch is pitch_search (float).
func pitchSearch(xlp, y []float32, length, maxPitch int, s *pitchScratch) int {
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

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
