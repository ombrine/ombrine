// Band (PVQ) decoding: a port of libopus celt/bands.c, vq.c and cwrs.c
// (decoder paths, float build).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2007-2009 Timothy B. Terriberry
// Copyright (c) 2008-2009 Gregory Maxwell
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import "browser/media/codec/audio/opus/internal/ec"

// maxBandN is the widest band (22 bins at LM=3).
const maxBandN = 176

type bandCtx struct {
	rd            *ec.Decoder
	i             int
	intensity     int
	spread        int
	tfChange      int
	remainingBits int32
	seed          uint32
	disableInv    bool
	avoidSplit    bool
	// scratch
	tmp [maxBandN]float32
	iy  [maxBandN]int
}

type splitCtx struct {
	inv    bool
	imid   int
	iside  int
	delta  int
	itheta int
	qalloc int
}

// cwrsi decodes the PVQ codeword index i into y (N > 1, K > 0) and returns
// the squared norm.
func cwrsi(n, k int, i uint32, y []int) float32 {
	var yy float32
	yi := 0
	for n > 2 {
		var p, q uint32
		if k >= n {
			row := pvqURow[n]
			p = row[k+1]
			s := 0
			if i >= p {
				s = -1
				i -= p
			}
			k0 := k
			q = row[n]
			if q > i {
				k = n
				for {
					k--
					p = pvqURow[k][n]
					if p <= i {
						break
					}
				}
			} else {
				for p = row[k]; p > i; p = row[k] {
					k--
				}
			}
			i -= p
			val := (k0 - k + s) ^ s
			y[yi] = val
			yi++
			yy += float32(val) * float32(val)
		} else {
			p = pvqURow[k][n]
			q = pvqURow[k+1][n]
			if p <= i && i < q {
				i -= p
				y[yi] = 0
				yi++
			} else {
				s := 0
				if i >= q {
					s = -1
					i -= q
				}
				k0 := k
				for {
					k--
					p = pvqURow[k][n]
					if p <= i {
						break
					}
				}
				i -= p
				val := (k0 - k + s) ^ s
				y[yi] = val
				yi++
				yy += float32(val) * float32(val)
			}
		}
		n--
	}
	// n == 2
	p := uint32(2*k + 1)
	s := 0
	if i >= p {
		s = -1
		i -= p
	}
	k0 := k
	k = int((i + 1) >> 1)
	if k != 0 {
		i -= uint32(2*k - 1)
	}
	val := (k0 - k + s) ^ s
	y[yi] = val
	yi++
	yy += float32(val) * float32(val)
	// n == 1
	s = -int(i)
	val = (k + s) ^ s
	y[yi] = val
	yy += float32(val) * float32(val)
	return yy
}

func decodePulses(y []int, n, k int, rd *ec.Decoder) float32 {
	return cwrsi(n, k, rd.Uint(pvqV(n, k)), y)
}

func expRotation1(x []float32, length, stride int, c, s float32) {
	ms := -s
	for i := 0; i < length-stride; i++ {
		x1 := x[i]
		x2 := x[i+stride]
		x[i+stride] = c*x2 + s*x1
		x[i] = c*x1 + ms*x2
	}
	for i := length - 2*stride - 1; i >= 0; i-- {
		x1 := x[i]
		x2 := x[i+stride]
		x[i+stride] = c*x2 + s*x1
		x[i] = c*x1 + ms*x2
	}
}

var spreadFactor = [3]int{15, 10, 5}

func expRotation(x []float32, length, dir, stride, k, spread int) {
	if 2*k >= length || spread == spreadNone {
		return
	}
	factor := spreadFactor[spread-1]
	gain := float32(length) / float32(length+factor*k)
	theta := .5 * (gain * gain)
	c := celtCosNorm(theta)
	s := celtCosNorm(1 - theta)
	stride2 := 0
	if length >= 8*stride {
		stride2 = 1
		for (stride2*stride2+stride2)*stride+(stride>>2) < length {
			stride2++
		}
	}
	length = int(uint32(length) / uint32(stride))
	for i := 0; i < stride; i++ {
		xs := x[i*length:]
		if dir < 0 {
			if stride2 != 0 {
				expRotation1(xs, length, stride2, s, c)
			}
			expRotation1(xs, length, 1, c, s)
		} else {
			expRotation1(xs, length, 1, c, -s)
			if stride2 != 0 {
				expRotation1(xs, length, stride2, s, -c)
			}
		}
	}
}

func extractCollapseMask(iy []int, n, b int) uint {
	if b <= 1 {
		return 1
	}
	n0 := n / b
	var mask uint
	for i := 0; i < b; i++ {
		tmp := 0
		for j := 0; j < n0; j++ {
			tmp |= iy[i*n0+j]
		}
		if tmp != 0 {
			mask |= 1 << uint(i)
		}
	}
	return mask
}

func (ctx *bandCtx) algUnquant(x []float32, n, k, spread, b int, gain float32) uint {
	iy := ctx.iy[:n]
	ryy := decodePulses(iy, n, k, ctx.rd)
	g := celtRsqrt(ryy) * gain
	for i := 0; i < n; i++ {
		x[i] = g * float32(iy[i])
	}
	expRotation(x, n, -1, b, k, spread)
	return extractCollapseMask(iy, n, b)
}

func computeQn(n, b, offset, pulseCap int, stereo bool) int {
	exp2Table8 := [8]int{16384, 17866, 19483, 21247, 23170, 25267, 27554, 30048}
	n2 := 2*n - 1
	if stereo && n == 2 {
		n2--
	}
	qb := sudiv(b+n2*offset, n2)
	qb = min(b-pulseCap-(4<<bitRes), qb)
	qb = min(8<<bitRes, qb)
	var qn int
	if qb < (1 << bitRes >> 1) {
		qn = 1
	} else {
		qn = exp2Table8[qb&0x7] >> (14 - (qb >> bitRes))
		qn = (qn + 1) >> 1 << 1
	}
	return qn
}

// sudiv is celt_sudiv: C division truncating towards zero.
func sudiv(n, d int) int { return n / d }

func (ctx *bandCtx) computeTheta(sc *splitCtx, n int, b *int, bb, b0, lm int, stereo bool, fill *int) {
	rd := ctx.rd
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
	itheta := 0
	inv := false
	tell := int(rd.TellFrac())
	if qn != 1 {
		if stereo && n > 2 {
			p0 := 3
			x0 := qn / 2
			ft := p0*(x0+1) + x0
			fs := int(rd.Decode(uint32(ft)))
			var x int
			if fs < (x0+1)*p0 {
				x = fs / p0
			} else {
				x = x0 + 1 + (fs - (x0+1)*p0)
			}
			var fl, fh int
			if x <= x0 {
				fl, fh = p0*x, p0*(x+1)
			} else {
				fl, fh = (x-1-x0)+(x0+1)*p0, (x-x0)+(x0+1)*p0
			}
			rd.Update(uint32(fl), uint32(fh), uint32(ft))
			itheta = x
		} else if b0 > 1 || stereo {
			itheta = int(rd.Uint(uint32(qn + 1)))
		} else {
			fs := 1
			ft := ((qn >> 1) + 1) * ((qn >> 1) + 1)
			fl := 0
			fm := int(rd.Decode(uint32(ft)))
			if fm < ((qn>>1)*((qn>>1)+1))>>1 {
				itheta = int((isqrt32(8*uint32(fm)+1) - 1) >> 1)
				fs = itheta + 1
				fl = itheta * (itheta + 1) >> 1
			} else {
				itheta = int((2*uint32(qn+1) - isqrt32(8*uint32(ft-fm-1)+1)) >> 1)
				fs = qn + 1 - itheta
				fl = ft - ((qn + 1 - itheta) * (qn + 2 - itheta) >> 1)
			}
			rd.Update(uint32(fl), uint32(fl+fs), uint32(ft))
		}
		itheta = int(uint32(itheta*16384) / uint32(qn))
	} else if stereo {
		if *b > 2<<bitRes && ctx.remainingBits > 2<<bitRes {
			inv = rd.BitLogp(2)
		}
		if ctx.disableInv {
			inv = false
		}
		itheta = 0
	}
	qalloc := int(rd.TellFrac()) - tell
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

func (ctx *bandCtx) quantBandN1(x, y []float32, lowbandOut []float32) uint {
	xs := x
	for c := 0; c < 2; c++ {
		if c == 1 {
			if y == nil {
				break
			}
			xs = y
		}
		sign := uint32(0)
		if ctx.remainingBits >= 1<<bitRes {
			sign = ctx.rd.Bits(1)
			ctx.remainingBits -= 1 << bitRes
		}
		if sign != 0 {
			xs[0] = -1
		} else {
			xs[0] = 1
		}
	}
	if lowbandOut != nil {
		lowbandOut[0] = x[0]
	}
	return 1
}

func (ctx *bandCtx) quantPartition(x []float32, n, b, bb int, lowband []float32, lm int, gain float32, fill int) uint {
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
		ctx.computeTheta(&sc, n, &b, bb, b0, lm, false, &fill)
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
		return ctx.algUnquant(x, n, k, ctx.spread, bb, gain)
	}
	cmMask := uint(1)<<uint(bb) - 1
	fill &= int(cmMask)
	if fill == 0 {
		clear(x[:n])
		return 0
	}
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
	return cm
}

var orderyTable = [...]int{
	1, 0,
	3, 0, 2, 1,
	7, 0, 4, 3, 6, 1, 5, 2,
	15, 0, 8, 7, 12, 3, 11, 4, 14, 1, 9, 6, 13, 2, 10, 5,
}

func (ctx *bandCtx) deinterleaveHadamard(x []float32, n0, stride int, hadamard bool) {
	n := n0 * stride
	tmp := ctx.tmp[:n]
	if hadamard {
		ordery := orderyTable[stride-2:]
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[ordery[i]*n0+j] = x[j*stride+i]
			}
		}
	} else {
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[i*n0+j] = x[j*stride+i]
			}
		}
	}
	copy(x[:n], tmp)
}

func (ctx *bandCtx) interleaveHadamard(x []float32, n0, stride int, hadamard bool) {
	n := n0 * stride
	tmp := ctx.tmp[:n]
	if hadamard {
		ordery := orderyTable[stride-2:]
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[j*stride+i] = x[ordery[i]*n0+j]
			}
		}
	} else {
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[j*stride+i] = x[i*n0+j]
			}
		}
	}
	copy(x[:n], tmp)
}

func haar1(x []float32, n0, stride int) {
	n0 >>= 1
	const s = float32(.70710678)
	for i := 0; i < stride; i++ {
		for j := 0; j < n0; j++ {
			tmp1 := s * x[stride*2*j+i]
			tmp2 := s * x[stride*(2*j+1)+i]
			x[stride*2*j+i] = tmp1 + tmp2
			x[stride*(2*j+1)+i] = tmp1 - tmp2
		}
	}
}

var bitInterleaveTable = [16]uint8{0, 1, 1, 1, 2, 3, 3, 3, 2, 3, 3, 3, 2, 3, 3, 3}

var bitDeinterleaveTable = [16]uint8{
	0x00, 0x03, 0x0C, 0x0F, 0x30, 0x33, 0x3C, 0x3F,
	0xC0, 0xC3, 0xCC, 0xCF, 0xF0, 0xF3, 0xFC, 0xFF,
}

func (ctx *bandCtx) quantBand(x []float32, n, b, bb int, lowband []float32, lm int,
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
		if lowband != nil {
			haar1(lowband, n>>uint(k), 1<<uint(k))
		}
		fill = int(bitInterleaveTable[fill&0xF]) | int(bitInterleaveTable[(fill>>4)&0xF])<<2
	}
	bb >>= uint(recombine)
	nB <<= uint(recombine)
	for nB&1 == 0 && tfChange < 0 {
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
	if b0 > 1 && lowband != nil {
		ctx.deinterleaveHadamard(lowband, nB>>uint(recombine), b0<<uint(recombine), longBlocks)
	}
	cm := ctx.quantPartition(x, n, b, bb, lowband, lm, gain, fill)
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
	return cm
}

func stereoMerge(x, y []float32, mid float32, n int) {
	var xp, side float32
	for i := 0; i < n; i++ {
		xp += y[i] * x[i]
		side += y[i] * y[i]
	}
	xp = mid * xp
	mid2 := mid
	el := mid2*mid2 + side - 2*xp
	er := mid2*mid2 + side + 2*xp
	if er < 6e-4 || el < 6e-4 {
		copy(y[:n], x[:n])
		return
	}
	lgain := celtRsqrt(el)
	rgain := celtRsqrt(er)
	for j := 0; j < n; j++ {
		l := mid * x[j]
		r := y[j]
		x[j] = lgain * (l - r)
		y[j] = rgain * (l + r)
	}
}

func (ctx *bandCtx) quantBandStereo(x, y []float32, n, b, bb int, lowband []float32, lm int,
	lowbandOut, lowbandScratch []float32, fill int) uint {
	if n == 1 {
		return ctx.quantBandN1(x, y, lowbandOut)
	}
	origFill := fill
	var sc splitCtx
	ctx.computeTheta(&sc, n, &b, bb, bb, lm, true, &fill)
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
			sign = int(ctx.rd.Bits(1))
		}
		sign = 1 - 2*sign
		cm = ctx.quantBand(x2, n, mbits, bb, lowband, lm, lowbandOut, 1, lowbandScratch, origFill)
		y2[0] = float32(-sign) * x2[1]
		y2[1] = float32(sign) * x2[0]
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
	if n != 2 {
		stereoMerge(x, y, mid, n)
	}
	if inv {
		for j := 0; j < n; j++ {
			y[j] = -y[j]
		}
	}
	return cm
}

func specialHybridFolding(norm, norm2 []float32, start, m int, dualStereo bool) {
	n1 := m * int(eBands[start+1]-eBands[start])
	n2 := m * int(eBands[start+2]-eBands[start+1])
	if n2 > n1 {
		copy(norm[n1:n2], norm[2*n1-n2:n1])
		if dualStereo {
			copy(norm2[n1:n2], norm2[2*n1-n2:n1])
		}
	}
}

// bandsScratch holds quant_all_bands' working memory.
type bandsScratch struct {
	norm          [2 * 8 * 78]float32
	collapseMasks [2 * nbEBands]uint8
	ctx           bandCtx
}

// quantAllBands is quant_all_bands (decoder). x holds C*N coefficients
// (Y at x[N:] when stereo).
func quantAllBands(start, end int, x, y []float32, collapseMasks []uint8, pulses *[nbEBands]int,
	shortBlocks bool, spread int, dualStereo bool, intensity int, tfRes *[nbEBands]int,
	totalBits int32, balance int32, rd *ec.Decoder, lm, codedBands int, seed *uint32,
	disableInv bool, s *bandsScratch) {
	m := 1 << uint(lm)
	bb := 1
	if shortBlocks {
		bb = m
	}
	c := 1
	if y != nil {
		c = 2
	}
	normOffset := m * int(eBands[start])
	normLen := m*int(eBands[nbEBands-1]) - normOffset
	norm := s.norm[:normLen]
	norm2 := s.norm[normLen : 2*normLen]
	lowbandScratch := x[m*int(eBands[effEBands-1]):]
	lowbandOffset := 0
	updateLowband := true
	ctx := &s.ctx
	ctx.rd = rd
	ctx.intensity = intensity
	ctx.seed = *seed
	ctx.spread = spread
	ctx.disableInv = disableInv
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
		tell := int32(rd.TellFrac())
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
		if (m*int(eBands[i])-n >= m*int(eBands[start]) || i == start+1) && (updateLowband || lowbandOffset == 0) {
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
		if last {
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
			for j := 0; j < m*int(eBands[i])-normOffset; j++ {
				norm[j] = .5 * (norm[j] + norm2[j])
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
				xcm = ctx.quantBandStereo(xb, yb, n, b, bb, lowband, lm, lbOut, lowbandScratch, int(xcm|ycm))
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

func antiCollapse(x []float32, collapseMasks []uint8, lm, c, size, start, end int,
	logE, prev1logE, prev2logE []float32, pulses *[nbEBands]int, seed uint32) {
	for i := start; i < end; i++ {
		n0 := int(eBands[i+1] - eBands[i])
		depth := int(uint32(1+pulses[i])/uint32(n0)) >> uint(lm)
		thresh := .5 * celtExp2(-.125*float32(depth))
		sqrt1 := celtRsqrt(float32(n0 << uint(lm)))
		for ch := 0; ch < c; ch++ {
			renormalize := false
			prev1 := prev1logE[ch*nbEBands+i]
			prev2 := prev2logE[ch*nbEBands+i]
			if c == 1 {
				prev1 = max(prev1, prev1logE[nbEBands+i])
				prev2 = max(prev2, prev2logE[nbEBands+i])
			}
			ediff := logE[ch*nbEBands+i] - min(prev1, prev2)
			ediff = max(0, ediff)
			r := 2 * celtExp2(-ediff)
			if lm == 3 {
				r *= 1.41421356
			}
			r = min(thresh, r)
			r = r * sqrt1
			xb := x[ch*size+int(eBands[i])<<uint(lm):]
			for k := 0; k < 1<<uint(lm); k++ {
				if collapseMasks[i*c+ch]&(1<<uint(k)) == 0 {
					for j := 0; j < n0; j++ {
						seed = lcgRand(seed)
						if seed&0x8000 != 0 {
							xb[(j<<uint(lm))+k] = r
						} else {
							xb[(j<<uint(lm))+k] = -r
						}
					}
					renormalize = true
				}
			}
			if renormalize {
				renormaliseVector(xb, n0<<uint(lm), 1)
			}
		}
	}
}

func denormaliseBands(x []float32, freq []float32, bandLogE []float32, start, end, m, downsample int, silence bool) {
	n := m * shortMdct
	bound := m * int(eBands[end])
	if downsample != 1 {
		bound = min(bound, n/downsample)
	}
	if silence {
		bound = 0
		start = 0
		end = 0
	}
	f := 0
	xi := m * int(eBands[start])
	for i := 0; i < m*int(eBands[start]); i++ {
		freq[f] = 0
		f++
	}
	for i := start; i < end; i++ {
		j := m * int(eBands[i])
		bandEnd := m * int(eBands[i+1])
		lg := bandLogE[i] + eMeans[i]
		g := celtExp2(min(32, lg))
		for ; j < bandEnd; j++ {
			freq[f] = x[xi] * g
			f++
			xi++
		}
	}
	clear(freq[bound:n])
}
