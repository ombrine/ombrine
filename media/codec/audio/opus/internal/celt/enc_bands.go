// Band analysis and PVQ encoding: a port of the encoder paths of libopus
// celt/bands.c, vq.c and cwrs.c (float build).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2007-2009 Timothy B. Terriberry
// Copyright (c) 2008-2009 Gregory Maxwell
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import (
	"math"

	"browser/media/codec/audio/opus/internal/ec"
)

// computeBandEnergies is compute_band_energies (float).
func computeBandEnergies(x []float32, bandE []float32, end, c, lm int) {
	n := shortMdct << uint(lm)
	for ch := 0; ch < c; ch++ {
		for i := 0; i < end; i++ {
			lo := ch*n + int(eBands[i])<<uint(lm)
			w := int(eBands[i+1]-eBands[i]) << uint(lm)
			sum := 1e-27 + innerProd(x[lo:], x[lo:], w)
			bandE[i+ch*nbEBands] = celtSqrt(sum)
		}
	}
}

// normaliseBands is normalise_bands (float).
func normaliseBands(freq, x []float32, bandE []float32, end, c, m int) {
	n := m * shortMdct
	for ch := 0; ch < c; ch++ {
		for i := 0; i < end; i++ {
			g := 1 / (1e-27 + bandE[i+ch*nbEBands])
			for j := m * int(eBands[i]); j < m*int(eBands[i+1]); j++ {
				x[j+ch*n] = freq[j+ch*n] * g
			}
		}
	}
}

// amp2Log2 is amp2Log2 (float).
func amp2Log2(effEnd, end int, bandE, bandLogE []float32, c int) {
	for ch := 0; ch < c; ch++ {
		for i := 0; i < effEnd; i++ {
			bandLogE[i+ch*nbEBands] = celtLog2(bandE[i+ch*nbEBands]) - eMeans[i]
		}
		for i := effEnd; i < end; i++ {
			bandLogE[ch*nbEBands+i] = -14
		}
	}
}

func hysteresisDecision(val float32, thresholds, hysteresis []float32, n, prev int) int {
	i := 0
	for ; i < n; i++ {
		if val < thresholds[i] {
			break
		}
	}
	if i > prev && val < thresholds[prev]+hysteresis[prev] {
		i = prev
	}
	if i < prev && val > thresholds[prev-1]-hysteresis[prev-1] {
		i = prev
	}
	return i
}

// spreadingDecision is spreading_decision.
func spreadingDecision(x []float32, average *int, lastDecision int, hfAverage *int, tapsetDecision *int,
	updateHF bool, end, c, m int, spreadWeight *[nbEBands]int) int {
	n0 := m * shortMdct
	if m*int(eBands[end]-eBands[end-1]) <= 8 {
		return spreadNone
	}
	sum, nbBands, hfSum := 0, 0, 0
	for ch := 0; ch < c; ch++ {
		for i := 0; i < end; i++ {
			var tcount [3]int
			xs := x[m*int(eBands[i])+ch*n0:]
			n := m * int(eBands[i+1]-eBands[i])
			if n <= 8 {
				continue
			}
			for j := 0; j < n; j++ {
				x2N := (xs[j] * xs[j]) * float32(n)
				if x2N < 0.25 {
					tcount[0]++
				}
				if x2N < 0.0625 {
					tcount[1]++
				}
				if x2N < 0.015625 {
					tcount[2]++
				}
			}
			if i > nbEBands-4 {
				hfSum += int(uint32(32*(tcount[1]+tcount[0])) / uint32(n))
			}
			tmp := b2i(2*tcount[2] >= n) + b2i(2*tcount[1] >= n) + b2i(2*tcount[0] >= n)
			sum += tmp * spreadWeight[i]
			nbBands += spreadWeight[i]
		}
	}
	if updateHF {
		if hfSum != 0 {
			hfSum = int(uint32(hfSum) / uint32(c*(4-nbEBands+end)))
		}
		*hfAverage = (*hfAverage + hfSum) >> 1
		hfSum = *hfAverage
		if *tapsetDecision == 2 {
			hfSum += 4
		} else if *tapsetDecision == 0 {
			hfSum -= 4
		}
		if hfSum > 22 {
			*tapsetDecision = 2
		} else if hfSum > 18 {
			*tapsetDecision = 1
		} else {
			*tapsetDecision = 0
		}
	}
	if nbBands <= 0 {
		return spreadNormal
	}
	sum = int(uint32(sum<<8) / uint32(nbBands))
	sum = (sum + *average) >> 1
	*average = sum
	sum = (3*sum + (((3 - lastDecision) << 7) + 64) + 2) >> 2
	switch {
	case sum < 80:
		return spreadAggressive
	case sum < 256:
		return spreadNormal
	case sum < 384:
		return spreadLight
	}
	return spreadNone
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// icwrs is the PVQ codeword index of y (cwrs.c, table version).
func icwrs(n int, y []int) uint32 {
	j := n - 1
	var i uint32
	if y[j] < 0 {
		i = 1
	}
	k := abs(y[j])
	for {
		j--
		i += pvqU(n-j, k)
		k += abs(y[j])
		if y[j] < 0 {
			i += pvqU(n-j, k+1)
		}
		if j <= 0 {
			break
		}
	}
	return i
}

func encodePulses(y []int, n, k int, enc *ec.Encoder) {
	enc.Uint(icwrs(n, y), pvqV(n, k))
}

// pvqSearch is op_pvq_search_c (float).
func pvqSearch(x []float32, iy []int, k, n int, yv []float32, signx []int) float32 {
	x = x[:n]
	iy = iy[:n]
	y := yv[:n]
	signx = signx[:n]
	for j := 0; j < n; j++ {
		if x[j] < 0 {
			signx[j] = 1
		} else {
			signx[j] = 0
		}
		x[j] = float32(math.Abs(float64(x[j])))
		iy[j] = 0
		y[j] = 0
	}
	var xy, yy float32
	pulsesLeft := k
	if k > n>>1 {
		var sum float32
		for j := 0; j < n; j++ {
			sum += x[j]
		}
		if !(sum > epsilon && sum < 64) {
			x[0] = 1
			for j := 1; j < n; j++ {
				x[j] = 0
			}
			sum = 1
		}
		rcp := (float32(k) + 0.8) * (1 / sum)
		for j := 0; j < n; j++ {
			iy[j] = int(math.Floor(float64(rcp * x[j])))
			y[j] = float32(iy[j])
			yy = yy + y[j]*y[j]
			xy = xy + x[j]*y[j]
			y[j] *= 2
			pulsesLeft -= iy[j]
		}
	}
	if pulsesLeft > n+3 {
		tmp := float32(pulsesLeft)
		yy = yy + tmp*tmp
		yy = yy + tmp*y[0]
		iy[0] += pulsesLeft
		pulsesLeft = 0
	}
	for i := 0; i < pulsesLeft; i++ {
		bestID := 0
		yy = yy + 1
		rxy := xy + x[0]
		ryy := yy + y[0]
		rxy = rxy * rxy
		bestDen := ryy
		bestNum := rxy
		for j := 1; j < n; j++ {
			rxy = xy + x[j]
			ryy = yy + y[j]
			rxy = rxy * rxy
			if bestDen*rxy > ryy*bestNum {
				bestDen = ryy
				bestNum = rxy
				bestID = j
			}
		}
		xy = xy + x[bestID]
		yy = yy + y[bestID]
		y[bestID] += 2
		iy[bestID]++
	}
	for j := 0; j < n; j++ {
		iy[j] = (iy[j] ^ -signx[j]) + signx[j]
	}
	return yy
}

// encCtx is the encoder's struct band_ctx.
type encCtx struct {
	bandCtx
	enc        *ec.Encoder
	resynth    bool
	thetaRound int
	bandE      []float32
	yv         [maxBandN]float32
	signx      [maxBandN]int
}

func (ctx *encCtx) algQuant(x []float32, n, k, spread, b int, gain float32) uint {
	iy := ctx.iy[:n]
	expRotation(x, n, 1, b, k, spread)
	yy := pvqSearch(x, iy, k, n, ctx.yv[:], ctx.signx[:])
	encodePulses(iy, n, k, ctx.enc)
	if ctx.resynth {
		g := celtRsqrt(yy) * gain
		for i := 0; i < n; i++ {
			x[i] = g * float32(iy[i])
		}
		expRotation(x, n, -1, b, k, spread)
	}
	return extractCollapseMask(iy, n, b)
}

// twoOverPi is 0.63662f as a variable so that 16384*0.63662f*x rounds
// like the C float expression (not folded as an exact constant).
var twoOverPi float32 = 0.63662

// stereoItheta is stereo_itheta (float).
func stereoItheta(x, y []float32, stereo bool, n int) int {
	emid, eside := epsilon, epsilon
	if stereo {
		for i := 0; i < n; i++ {
			m := x[i] + y[i]
			s := x[i] - y[i]
			emid = emid + m*m
			eside = eside + s*s
		}
	} else {
		emid += innerProd(x, x, n)
		eside += innerProd(y, y, n)
	}
	mid := celtSqrt(emid)
	side := celtSqrt(eside)
	return int(math.Floor(float64(.5 + 16384*twoOverPi*fastAtan2f(side, mid))))
}

func intensityStereo(x, y []float32, bandE []float32, i, n int) {
	left := bandE[i]
	right := bandE[i+nbEBands]
	norm := epsilon + celtSqrt(epsilon+left*left+right*right)
	a1 := left / norm
	a2 := right / norm
	for j := 0; j < n; j++ {
		l := x[j]
		r := y[j]
		x[j] = a1*l + a2*r
	}
}

func stereoSplit(x, y []float32, n int) {
	for j := 0; j < n; j++ {
		l := .70710678 * x[j]
		r := .70710678 * y[j]
		x[j] = l + r
		y[j] = r - l
	}
}

func computeChannelWeights(ex, ey float32, w *[2]float32) {
	minE := min(ex, ey)
	ex = ex + minE/3
	ey = ey + minE/3
	w[0] = ex
	w[1] = ey
}

func (ctx *encCtx) computeTheta(sc *splitCtx, x, y []float32, n int, b *int, bb, b0, lm int, stereo bool, fill *int) {
	enc := ctx.enc
	i := ctx.i
	pulseCap := int(logN400[i]) + lm*(1<<bitRes)
	off := qthetaOffset
	if stereo && n == 2 {
		off = qthetaOff2ph
	}
	offset := (pulseCap >> 1) - off
	qn := computeQn(n, *b, offset, pulseCap, stereo)
	if stereo && i >= ctx.intensity {
		qn = 1
	}
	itheta := stereoItheta(x, y, stereo, n)
	inv := false
	tell := int(enc.TellFrac())
	if qn != 1 {
		if !stereo || ctx.thetaRound == 0 {
			itheta = (itheta*qn + 8192) >> 14
			if !stereo && ctx.avoidSplit && itheta > 0 && itheta < qn {
				unquantized := int(uint32(itheta*16384) / uint32(qn))
				imid := bitexactCos(unquantized)
				iside := bitexactCos(16384 - unquantized)
				delta := fracMul16((n-1)<<7, bitexactLog2tan(iside, imid))
				if delta > *b {
					itheta = qn
				} else if delta < -*b {
					itheta = 0
				}
			}
		} else {
			bias := -32767 / qn
			if itheta > 8192 {
				bias = 32767 / qn
			}
			down := min(qn-1, max(0, (itheta*qn+bias)>>14))
			if ctx.thetaRound < 0 {
				itheta = down
			} else {
				itheta = down + 1
			}
		}
		if stereo && n > 2 {
			p0 := 3
			xv := itheta
			x0 := qn / 2
			ft := p0*(x0+1) + x0
			if xv <= x0 {
				enc.Encode(uint32(p0*xv), uint32(p0*(xv+1)), uint32(ft))
			} else {
				enc.Encode(uint32((xv-1-x0)+(x0+1)*p0), uint32((xv-x0)+(x0+1)*p0), uint32(ft))
			}
		} else if b0 > 1 || stereo {
			enc.Uint(uint32(itheta), uint32(qn+1))
		} else {
			ft := ((qn >> 1) + 1) * ((qn >> 1) + 1)
			var fs, fl int
			if itheta <= qn>>1 {
				fs = itheta + 1
				fl = itheta * (itheta + 1) >> 1
			} else {
				fs = qn + 1 - itheta
				fl = ft - ((qn + 1 - itheta) * (qn + 2 - itheta) >> 1)
			}
			enc.Encode(uint32(fl), uint32(fl+fs), uint32(ft))
		}
		itheta = int(uint32(itheta*16384) / uint32(qn))
		if stereo {
			if itheta == 0 {
				intensityStereo(x, y, ctx.bandE, i, n)
			} else {
				stereoSplit(x, y, n)
			}
		}
	} else if stereo {
		inv = itheta > 8192 && !ctx.disableInv
		if inv {
			for j := 0; j < n; j++ {
				y[j] = -y[j]
			}
		}
		intensityStereo(x, y, ctx.bandE, i, n)
		if *b > 2<<bitRes && ctx.remainingBits > 2<<bitRes {
			enc.BitLogp(inv, 2)
		} else {
			inv = false
		}
		if ctx.disableInv {
			inv = false
		}
		itheta = 0
	}
	qalloc := int(enc.TellFrac()) - tell
	*b -= qalloc
	var imid, iside, delta int
	switch itheta {
	case 0:
		imid = 32767
		iside = 0
		*fill &= (1 << uint(bb)) - 1
		delta = -16384
	case 16384:
		imid = 0
		iside = 32767
		*fill &= ((1 << uint(bb)) - 1) << uint(bb)
		delta = 16384
	default:
		imid = bitexactCos(itheta)
		iside = bitexactCos(16384 - itheta)
		delta = fracMul16((n-1)<<7, bitexactLog2tan(iside, imid))
	}
	*sc = splitCtx{inv: inv, imid: imid, iside: iside, delta: delta, itheta: itheta, qalloc: qalloc}
}

func (ctx *encCtx) quantBandN1(x, y []float32, lowbandOut []float32) uint {
	xs := x
	for c := 0; c < 2; c++ {
		if c == 1 {
			if y == nil {
				break
			}
			xs = y
		}
		sign := false
		if ctx.remainingBits >= 1<<bitRes {
			sign = xs[0] < 0
			var v uint32
			if sign {
				v = 1
			}
			ctx.enc.Bits(v, 1)
			ctx.remainingBits -= 1 << bitRes
		}
		if ctx.resynth {
			if sign {
				xs[0] = -1
			} else {
				xs[0] = 1
			}
		}
	}
	if lowbandOut != nil {
		lowbandOut[0] = x[0]
	}
	return 1
}

func (ctx *encCtx) quantPartition(x []float32, n, b, bb int, lowband []float32, lm int, gain float32, fill int) uint {
	b0 := bb
	var cm uint
	i := ctx.i
	cache := pulseCache(i, lm)
	if lm != -1 && b > int(cache[cache[0]])+12 && n > 2 {
		var sc splitCtx
		var nextLowband2 []float32
		n >>= 1
		y := x[n:]
		lm--
		if bb == 1 {
			fill = (fill & 1) | (fill << 1)
		}
		bb = (bb + 1) >> 1
		ctx.computeTheta(&sc, x, y, n, &b, bb, b0, lm, false, &fill)
		imid, iside, delta, itheta, qalloc := sc.imid, sc.iside, sc.delta, sc.itheta, sc.qalloc
		mid := (1. / 32768) * float32(imid)
		side := (1. / 32768) * float32(iside)
		if b0 > 1 && itheta&0x3fff != 0 {
			if itheta > 8192 {
				delta -= delta >> (4 - lm)
			} else {
				delta = min(0, delta+(n<<bitRes>>(5-lm)))
			}
		}
		mbits := max(0, min(b, (b-delta)/2))
		sbits := b - mbits
		ctx.remainingBits -= int32(qalloc)
		if lowband != nil {
			nextLowband2 = lowband[n:]
		}
		rebalance := ctx.remainingBits
		if mbits >= sbits {
			cm = ctx.quantPartition(x, n, mbits, bb, lowband, lm, gain*mid, fill)
			rebalance = int32(mbits) - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && itheta != 0 {
				sbits += int(rebalance) - (3 << bitRes)
			}
			cm |= ctx.quantPartition(y, n, sbits, bb, nextLowband2, lm, gain*side, fill>>uint(bb)) << uint(b0>>1)
		} else {
			cm = ctx.quantPartition(y, n, sbits, bb, nextLowband2, lm, gain*side, fill>>uint(bb)) << uint(b0>>1)
			rebalance = int32(sbits) - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && itheta != 16384 {
				mbits += int(rebalance) - (3 << bitRes)
			}
			cm |= ctx.quantPartition(x, n, mbits, bb, lowband, lm, gain*mid, fill)
		}
		return cm
	}
	q := bits2pulses(i, lm, b)
	currBits := pulses2bits(i, lm, q)
	ctx.remainingBits -= int32(currBits)
	for ctx.remainingBits < 0 && q > 0 {
		ctx.remainingBits += int32(currBits)
		q--
		currBits = pulses2bits(i, lm, q)
		ctx.remainingBits -= int32(currBits)
	}
	if q != 0 {
		k := getPulses(q)
		return ctx.algQuant(x, n, k, ctx.spread, bb, gain)
	}
	if ctx.resynth {
		cmMask := uint(1)<<uint(bb) - 1
		fill &= int(cmMask)
		if fill == 0 {
			clear(x[:n])
		} else {
			if lowband == nil {
				for j := 0; j < n; j++ {
					ctx.seed = lcgRand(ctx.seed)
					x[j] = float32(int32(ctx.seed) >> 20)
				}
				cm = cmMask
			} else {
				for j := 0; j < n; j++ {
					ctx.seed = lcgRand(ctx.seed)
					tmp := float32(1.0 / 256)
					if ctx.seed&0x8000 == 0 {
						tmp = -tmp
					}
					x[j] = lowband[j] + tmp
				}
				cm = uint(fill)
			}
			renormaliseVector(x, n, gain)
		}
	}
	return cm
}

func (ctx *encCtx) quantBand(x []float32, n, b, bb int, lowband []float32, lm int,
	lowbandOut []float32, gain float32, lowbandScratch []float32, fill int) uint {
	n0 := n
	nB := n
	b0 := bb
	timeDivide := 0
	recombine := 0
	longBlocks := b0 == 1
	tfChange := ctx.tfChange
	nB = int(uint32(nB) / uint32(bb))
	if n == 1 {
		return ctx.quantBandN1(x, nil, lowbandOut)
	}
	if tfChange > 0 {
		recombine = tfChange
	}
	if lowbandScratch != nil && lowband != nil && (recombine != 0 || (nB&1 == 0 && tfChange < 0) || b0 > 1) {
		copy(lowbandScratch[:n], lowband[:n])
		lowband = lowbandScratch
	}
	for k := 0; k < recombine; k++ {
		haar1(x, n>>uint(k), 1<<uint(k))
		if lowband != nil {
			haar1(lowband, n>>uint(k), 1<<uint(k))
		}
		fill = int(bitInterleaveTable[fill&0xF]) | int(bitInterleaveTable[(fill>>4)&0xF])<<2
	}
	bb >>= uint(recombine)
	nB <<= uint(recombine)
	for nB&1 == 0 && tfChange < 0 {
		haar1(x, nB, bb)
		if lowband != nil {
			haar1(lowband, nB, bb)
		}
		fill |= fill << uint(bb)
		bb <<= 1
		nB >>= 1
		timeDivide++
		tfChange++
	}
	b0 = bb
	nB0 := nB
	if b0 > 1 {
		ctx.deinterleaveHadamard(x, nB>>uint(recombine), b0<<uint(recombine), longBlocks)
		if lowband != nil {
			ctx.deinterleaveHadamard(lowband, nB>>uint(recombine), b0<<uint(recombine), longBlocks)
		}
	}
	cm := ctx.quantPartition(x, n, b, bb, lowband, lm, gain, fill)
	if ctx.resynth {
		if b0 > 1 {
			ctx.interleaveHadamard(x, nB>>uint(recombine), b0<<uint(recombine), longBlocks)
		}
		nB = nB0
		bb = b0
		for k := 0; k < timeDivide; k++ {
			bb >>= 1
			nB <<= 1
			cm |= cm >> uint(bb)
			haar1(x, nB, bb)
		}
		for k := 0; k < recombine; k++ {
			cm = uint(bitDeinterleaveTable[cm&0xF])
			haar1(x, n0>>uint(k), 1<<uint(k))
		}
		bb <<= uint(recombine)
		if lowbandOut != nil {
			nn := celtSqrt(float32(n0))
			for j := 0; j < n0; j++ {
				lowbandOut[j] = nn * x[j]
			}
		}
		cm &= (1 << uint(bb)) - 1
	}
	return cm
}

func (ctx *encCtx) quantBandStereo(x, y []float32, n, b, bb int, lowband []float32, lm int,
	lowbandOut, lowbandScratch []float32, fill int) uint {
	if n == 1 {
		return ctx.quantBandN1(x, y, lowbandOut)
	}
	origFill := fill
	var sc splitCtx
	ctx.computeTheta(&sc, x, y, n, &b, bb, bb, lm, true, &fill)
	inv, imid, iside, delta, itheta, qalloc := sc.inv, sc.imid, sc.iside, sc.delta, sc.itheta, sc.qalloc
	mid := (1. / 32768) * float32(imid)
	side := (1. / 32768) * float32(iside)
	var cm uint
	if n == 2 {
		mbits := b
		sbits := 0
		if itheta != 0 && itheta != 16384 {
			sbits = 1 << bitRes
		}
		mbits -= sbits
		c := itheta > 8192
		ctx.remainingBits -= int32(qalloc + sbits)
		x2, y2 := x, y
		if c {
			x2, y2 = y, x
		}
		sign := 0
		if sbits != 0 {
			if x2[0]*y2[1]-x2[1]*y2[0] < 0 {
				sign = 1
			}
			ctx.enc.Bits(uint32(sign), 1)
		}
		sign = 1 - 2*sign
		cm = ctx.quantBand(x2, n, mbits, bb, lowband, lm, lowbandOut, 1, lowbandScratch, origFill)
		y2[0] = float32(-sign) * x2[1]
		y2[1] = float32(sign) * x2[0]
		if ctx.resynth {
			x[0] = mid * x[0]
			x[1] = mid * x[1]
			y[0] = side * y[0]
			y[1] = side * y[1]
			tmp := x[0]
			x[0] = tmp - y[0]
			y[0] = tmp + y[0]
			tmp = x[1]
			x[1] = tmp - y[1]
			y[1] = tmp + y[1]
		}
	} else {
		mbits := max(0, min(b, (b-delta)/2))
		sbits := b - mbits
		ctx.remainingBits -= int32(qalloc)
		rebalance := ctx.remainingBits
		if mbits >= sbits {
			cm = ctx.quantBand(x, n, mbits, bb, lowband, lm, lowbandOut, 1, lowbandScratch, fill)
			rebalance = int32(mbits) - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && itheta != 0 {
				sbits += int(rebalance) - (3 << bitRes)
			}
			cm |= ctx.quantBand(y, n, sbits, bb, nil, lm, nil, side, nil, fill>>uint(bb))
		} else {
			cm = ctx.quantBand(y, n, sbits, bb, nil, lm, nil, side, nil, fill>>uint(bb))
			rebalance = int32(sbits) - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && itheta != 16384 {
				mbits += int(rebalance) - (3 << bitRes)
			}
			cm |= ctx.quantBand(x, n, mbits, bb, lowband, lm, lowbandOut, 1, lowbandScratch, fill)
		}
	}
	if ctx.resynth {
		if n != 2 {
			stereoMerge(x, y, mid, n)
		}
		if inv {
			for j := 0; j < n; j++ {
				y[j] = -y[j]
			}
		}
	}
	return cm
}

// encBandsScratch is quant_all_bands' encoder working memory.
type encBandsScratch struct {
	norm           [2 * 8 * 78]float32
	lowbandScratch [8 * 22]float32
	xSave, ySave   [8 * 22]float32
	xSave2, ySave2 [8 * 22]float32
	normSave2      [8 * 22]float32
	bytesSave      [1275]byte
	ctx            encCtx
	ctxSave        encCtx
	ctxSave2       encCtx
}

// encQuantAllBands is quant_all_bands with encode=1.
func encQuantAllBands(start, end int, x, y []float32, collapseMasks []uint8, bandE []float32, pulses *[nbEBands]int,
	shortBlocks bool, spread int, dualStereo bool, intensity int, tfRes *[nbEBands]int,
	totalBits int32, balance int32, enc *ec.Encoder, lm, codedBands int, seed *uint32,
	complexity int, disableInv bool, s *encBandsScratch) {
	m := 1 << uint(lm)
	bb := 1
	if shortBlocks {
		bb = m
	}
	c := 1
	if y != nil {
		c = 2
	}
	thetaRDO := y != nil && !dualStereo && complexity >= 8
	resynth := thetaRDO
	normOffset := m * int(eBands[start])
	normLen := m*int(eBands[nbEBands-1]) - normOffset
	norm := s.norm[:normLen]
	norm2 := s.norm[normLen : 2*normLen]
	var lowbandScratch []float32
	if resynth {
		lowbandScratch = s.lowbandScratch[:m*int(eBands[nbEBands]-eBands[nbEBands-1])]
	} else {
		lowbandScratch = x[m*int(eBands[effEBands-1]):]
	}
	lowbandOffset := 0
	updateLowband := true
	ctx := &s.ctx
	ctx.bandE = bandE
	ctx.enc = enc
	ctx.intensity = intensity
	ctx.seed = *seed
	ctx.spread = spread
	ctx.disableInv = disableInv
	ctx.resynth = resynth
	ctx.thetaRound = 0
	ctx.avoidSplit = bb > 1
	for i := start; i < end; i++ {
		effectiveLowband := -1
		ctx.i = i
		last := i == end-1
		xb := x[m*int(eBands[i]):]
		var yb []float32
		if y != nil {
			yb = y[m*int(eBands[i]):]
		}
		n := m*int(eBands[i+1]) - m*int(eBands[i])
		tell := int32(enc.TellFrac())
		if i != start {
			balance -= tell
		}
		remainingBits := totalBits - tell - 1
		ctx.remainingBits = remainingBits
		b := 0
		if i <= codedBands-1 {
			currBalance := int32(sudiv(int(balance), min(3, codedBands-i)))
			b = int(max(0, min(16383, min(remainingBits+1, int32(pulses[i])+currBalance))))
		}
		if resynth && (m*int(eBands[i])-n >= m*int(eBands[start]) || i == start+1) && (updateLowband || lowbandOffset == 0) {
			lowbandOffset = i
		}
		if i == start+1 {
			specialHybridFolding(norm, norm2, start, m, dualStereo)
		}
		tfChange := tfRes[i]
		ctx.tfChange = tfChange
		if i >= effEBands {
			xb = norm
			if y != nil {
				yb = norm
			}
			lowbandScratch = nil
		}
		if last && !thetaRDO {
			lowbandScratch = nil
		}
		var xcm, ycm uint
		if lowbandOffset != 0 && (spread != spreadAggressive || bb > 1 || tfChange < 0) {
			effectiveLowband = max(0, m*int(eBands[lowbandOffset])-normOffset-n)
			foldStart := lowbandOffset
			for {
				foldStart--
				if m*int(eBands[foldStart]) <= effectiveLowband+normOffset {
					break
				}
			}
			foldEnd := lowbandOffset - 1
			for {
				foldEnd++
				if !(foldEnd < i && m*int(eBands[foldEnd]) < effectiveLowband+normOffset+n) {
					break
				}
			}
			foldI := foldStart
			for {
				xcm |= uint(collapseMasks[foldI*c+0])
				ycm |= uint(collapseMasks[foldI*c+c-1])
				foldI++
				if foldI >= foldEnd {
					break
				}
			}
		} else {
			xcm = (1 << uint(bb)) - 1
			ycm = xcm
		}
		if dualStereo && i == intensity {
			dualStereo = false
			if resynth {
				for j := 0; j < m*int(eBands[i])-normOffset; j++ {
					norm[j] = .5 * (norm[j] + norm2[j])
				}
			}
		}
		var lowband, lowband2, lbOut, lbOut2 []float32
		if effectiveLowband != -1 {
			lowband = norm[effectiveLowband:]
			lowband2 = norm2[effectiveLowband:]
		}
		if !last {
			lbOut = norm[m*int(eBands[i])-normOffset:]
			lbOut2 = norm2[m*int(eBands[i])-normOffset:]
		}
		if dualStereo {
			xcm = ctx.quantBand(xb, n, b/2, bb, lowband, lm, lbOut, 1, lowbandScratch, int(xcm))
			ycm = ctx.quantBand(yb, n, b/2, bb, lowband2, lm, lbOut2, 1, lowbandScratch, int(ycm))
		} else {
			if yb != nil {
				if thetaRDO && i < intensity {
					var w [2]float32
					computeChannelWeights(bandE[i], bandE[i+nbEBands], &w)
					cm := xcm | ycm
					encSave := *enc
					s.ctxSave = *ctx
					copy(s.xSave[:n], xb[:n])
					copy(s.ySave[:n], yb[:n])
					ctx.thetaRound = -1
					xcm = ctx.quantBandStereo(xb, yb, n, b, bb, lowband, lm, lbOut, lowbandScratch, int(cm))
					dist0 := w[0]*innerProd(s.xSave[:], xb, n) + w[1]*innerProd(s.ySave[:], yb, n)
					cm2 := xcm
					encSave2 := *enc
					s.ctxSave2 = *ctx
					copy(s.xSave2[:n], xb[:n])
					copy(s.ySave2[:n], yb[:n])
					if !last {
						copy(s.normSave2[:n], lbOut[:n])
					}
					nstart := encSave.Offs()
					nend := encSave.Storage()
					buf := encSave.Buffer()
					saveBytes := int(nend - nstart)
					copy(s.bytesSave[:saveBytes], buf[nstart:nend])
					*enc = encSave
					*ctx = s.ctxSave
					copy(xb[:n], s.xSave[:n])
					copy(yb[:n], s.ySave[:n])
					if i == start+1 {
						specialHybridFolding(norm, norm2, start, m, dualStereo)
					}
					ctx.thetaRound = 1
					xcm = ctx.quantBandStereo(xb, yb, n, b, bb, lowband, lm, lbOut, lowbandScratch, int(cm))
					dist1 := w[0]*innerProd(s.xSave[:], xb, n) + w[1]*innerProd(s.ySave[:], yb, n)
					if dist0 >= dist1 {
						xcm = cm2
						*enc = encSave2
						*ctx = s.ctxSave2
						copy(xb[:n], s.xSave2[:n])
						copy(yb[:n], s.ySave2[:n])
						if !last {
							copy(lbOut[:n], s.normSave2[:n])
						}
						copy(buf[nstart:nend], s.bytesSave[:saveBytes])
					}
				} else {
					ctx.thetaRound = 0
					xcm = ctx.quantBandStereo(xb, yb, n, b, bb, lowband, lm, lbOut, lowbandScratch, int(xcm|ycm))
				}
			} else {
				xcm = ctx.quantBand(xb, n, b, bb, lowband, lm, lbOut, 1, lowbandScratch, int(xcm|ycm))
			}
			ycm = xcm
		}
		collapseMasks[i*c+0] = uint8(xcm)
		collapseMasks[i*c+c-1] = uint8(ycm)
		balance += int32(pulses[i]) + tell
		updateLowband = b > n<<bitRes
		ctx.avoidSplit = false
	}
	*seed = ctx.seed
}
