// Pitch analysis: ports of libopus silk/fixed/find_pitch_lags_FIX.c,
// pitch_analysis_core_FIX.c, apply_sine_window_FIX.c, autocorr_FIX.c
// (with celt _celt_autocorr and celt_pitch_xcorr, fixed point),
// schur_FIX.c, schur64_FIX.c, k2a_FIX.c, k2a_Q16_FIX.c and
// silk/sort.c (insertion sorts).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "math/bits"

const (
	sfLength4kHz  = peSubfrLengthMs * 4
	sfLength8kHz  = peSubfrLengthMs * 8
	minLag4kHz    = peMinLagMs * 4
	minLag8kHz    = peMinLagMs * 8
	maxLag4kHz    = peMaxLagMs * 4
	maxLag8kHz    = peMaxLagMs*8 - 1
	cstride4kHz   = maxLag4kHz + 1 - minLag4kHz
	cstride8kHz   = maxLag8kHz + 3 - (minLag8kHz - 2)
	dCompMin      = minLag8kHz - 3
	dCompMax      = maxLag8kHz + 4
	dCompStride   = dCompMax - dCompMin
	peScratchSize = 22
)

// pitchScratch holds the VARDECL buffers of the pitch analysis.
type pitchScratch struct {
	wsig         [findPitchLPCWinMax]int16
	frameScaled  [peMaxFrameLength]int16
	frame8k      [peMaxFrameLengthSt2]int16
	frame4k      [peMaxFrameLengthSt1]int16
	C            [peMaxNbSubfr * cstride8kHz]int16
	xcorr32      [maxLag4kHz - minLag4kHz + 1]int32
	dComp        [dCompStride]int16
	energiesSt3  [peMaxNbSubfr * peNbCbksStage3Max][peNbStage3Lags]int32
	crossCorrSt3 [peMaxNbSubfr * peNbCbksStage3Max][peNbStage3Lags]int32
	xx           [findPitchLPCWinMax]int16
}

// innerProd is silk_inner_prod_aligned / celt_inner_prod (fixed point).
func innerProd(x, y []int16, n int) int32 {
	x = x[:n]
	y = y[:n]
	var s int32
	for i := range x {
		s += int32(x[i]) * int32(y[i])
	}
	return s
}

// pitchXcorr is celt_pitch_xcorr (fixed point; the maximum it returns is
// unused by SILK). Integer sums wrap identically in any order.
func pitchXcorr(x, y []int16, xcorr []int32, n, maxPitch int) {
	x = x[:n]
	for i := 0; i < maxPitch; i++ {
		yy := y[i : i+n]
		var s int32
		for j := range x {
			s += int32(x[j]) * int32(yy[j])
		}
		xcorr[i] = s
	}
}

func ecILog(x uint32) int { return 32 - bits.LeadingZeros32(x) }

// celtAutocorr is _celt_autocorr without window (overlap 0), fixed point.
func celtAutocorr(x []int16, ac []int32, xx []int16, lag, n int) int {
	fastN := n - lag
	xptr := x
	ac0 := int32(1 + n<<7)
	if n&1 != 0 {
		ac0 += (int32(xptr[0]) * int32(xptr[0])) >> 9
	}
	for i := n & 1; i < n; i += 2 {
		ac0 += (int32(xptr[i]) * int32(xptr[i])) >> 9
		ac0 += (int32(xptr[i+1]) * int32(xptr[i+1])) >> 9
	}
	shift := ecILog(uint32(ac0)) - 1 - 30 + 10
	shift = shift / 2
	if shift > 0 {
		for i := 0; i < n; i++ {
			xx[i] = int16((int32(xptr[i]) + int32(1)<<uint(shift-1)) >> uint(shift))
		}
		xptr = xx
	} else {
		shift = 0
	}
	pitchXcorr(xptr, xptr, ac, fastN, lag+1)
	for k := 0; k <= lag; k++ {
		var d int32
		for i := k + fastN; i < n; i++ {
			d += int32(xptr[i]) * int32(xptr[i-k])
		}
		ac[k] += d
	}
	shift = 2 * shift
	if shift <= 0 {
		ac[0] += int32(1) << uint(-shift)
	}
	if ac[0] < 268435456 {
		shift2 := 29 - ecILog(uint32(ac[0]))
		for i := 0; i <= lag; i++ {
			ac[i] <<= uint(shift2)
		}
		shift -= shift2
	} else if ac[0] >= 536870912 {
		shift2 := 1
		if ac[0] >= 1073741824 {
			shift2++
		}
		for i := 0; i <= lag; i++ {
			ac[i] >>= uint(shift2)
		}
		shift += shift2
	}
	return shift
}

// autocorr is silk_autocorr.
func autocorr(results []int32, in []int16, xx []int16, inputDataSize, correlationCount int) int {
	corrCount := min(inputDataSize, correlationCount)
	return celtAutocorr(in, results, xx, corrCount-1, inputDataSize)
}

var freqTableQ16 = [27]int16{
	12111, 9804, 8235, 7100, 6239, 5565, 5022, 4575, 4202,
	3885, 3612, 3375, 3167, 2984, 2820, 2674, 2542, 2422,
	2313, 2214, 2123, 2038, 1961, 1889, 1822, 1760, 1702,
}

// applySineWindow is silk_apply_sine_window.
func applySineWindow(pxWin, px []int16, winType, length int) {
	k := (length >> 2) - 4
	fQ16 := int32(freqTableQ16[k])
	cQ16 := smulwb(fQ16, -fQ16)
	var s0Q16, s1Q16 int32
	if winType == 1 {
		s0Q16 = 0
		s1Q16 = fQ16 + int32(length>>3)
	} else {
		s0Q16 = 1 << 16
		s1Q16 = 1<<16 + cQ16>>1 + int32(length>>4)
	}
	for k := 0; k < length; k += 4 {
		pxWin[k] = int16(smulwb((s0Q16+s1Q16)>>1, int32(px[k])))
		pxWin[k+1] = int16(smulwb(s1Q16, int32(px[k+1])))
		s0Q16 = smulwb(s1Q16, cQ16) + s1Q16<<1 - s0Q16 + 1
		s0Q16 = min(s0Q16, 1<<16)
		pxWin[k+2] = int16(smulwb((s0Q16+s1Q16)>>1, int32(px[k+2])))
		pxWin[k+3] = int16(smulwb(s0Q16, int32(px[k+3])))
		s1Q16 = smulwb(s0Q16, cQ16) + s0Q16<<1 - s1Q16
		s1Q16 = min(s1Q16, 1<<16)
	}
}

func absInt32(a int32) int32 {
	if a < 0 {
		return -a
	}
	return a
}

// schur is silk_schur.
func schur(rcQ15 []int16, c []int32, order int) int32 {
	var C [maxLPCOrder*3/2 + 1][2]int32 // SILK_MAX_ORDER_LPC = 24
	lz := int(clz32(c[0]))
	k := 0
	if lz < 2 {
		for ; k <= order; k++ {
			C[k][0] = c[k] >> 1
			C[k][1] = C[k][0]
		}
	} else if lz > 2 {
		lz -= 2
		for ; k <= order; k++ {
			C[k][0] = c[k] << uint(lz)
			C[k][1] = C[k][0]
		}
	} else {
		for ; k <= order; k++ {
			C[k][0] = c[k]
			C[k][1] = c[k]
		}
	}
	for k = 0; k < order; k++ {
		if absInt32(C[k+1][0]) >= C[0][1] {
			if C[k+1][0] > 0 {
				rcQ15[k] = -int16(fixcf(.99, 15))
			} else {
				rcQ15[k] = int16(fixcf(.99, 15))
			}
			k++
			break
		}
		rcTmpQ15 := -(C[k+1][0] / max(C[0][1]>>15, 1))
		rcTmpQ15 = sat16(rcTmpQ15)
		rcQ15[k] = int16(rcTmpQ15)
		for n := 0; n < order-k; n++ {
			ctmp1 := C[n+k+1][0]
			ctmp2 := C[n][1]
			C[n+k+1][0] = smlawb(ctmp1, ctmp2<<1, rcTmpQ15)
			C[n][1] = smlawb(ctmp2, ctmp1<<1, rcTmpQ15)
		}
	}
	for ; k < order; k++ {
		rcQ15[k] = 0
	}
	return max(1, C[0][1])
}

// schur64 is silk_schur64.
func schur64(rcQ16 []int32, c []int32, order int) int32 {
	var C [maxLPCOrder*3/2 + 1][2]int32
	if c[0] <= 0 {
		clear(rcQ16[:order])
		return 0
	}
	for k := 0; k <= order; k++ {
		C[k][0] = c[k]
		C[k][1] = c[k]
	}
	k := 0
	for ; k < order; k++ {
		if absInt32(C[k+1][0]) >= C[0][1] {
			if C[k+1][0] > 0 {
				rcQ16[k] = -fixcf(.99, 16)
			} else {
				rcQ16[k] = fixcf(.99, 16)
			}
			k++
			break
		}
		rcTmpQ31 := div32varQ(-C[k+1][0], C[0][1], 31)
		rcQ16[k] = rshiftRound(rcTmpQ31, 15)
		for n := 0; n < order-k; n++ {
			ctmp1 := C[n+k+1][0]
			ctmp2 := C[n][1]
			C[n+k+1][0] = ctmp1 + smmul(ctmp2<<1, rcTmpQ31)
			C[n][1] = ctmp2 + smmul(ctmp1<<1, rcTmpQ31)
		}
	}
	for ; k < order; k++ {
		rcQ16[k] = 0
	}
	return max(1, C[0][1])
}

// k2a is silk_k2a.
func k2a(aQ24 []int32, rcQ15 []int16, order int) {
	for k := 0; k < order; k++ {
		rc := int32(rcQ15[k])
		for n := 0; n < (k+1)>>1; n++ {
			tmp1 := aQ24[n]
			tmp2 := aQ24[k-n-1]
			aQ24[n] = smlawb(tmp1, tmp2<<1, rc)
			aQ24[k-n-1] = smlawb(tmp2, tmp1<<1, rc)
		}
		aQ24[k] = -(int32(rcQ15[k]) << 9)
	}
}

// k2aQ16 is silk_k2a_Q16.
func k2aQ16(aQ24 []int32, rcQ16 []int32, order int) {
	for k := 0; k < order; k++ {
		rc := rcQ16[k]
		for n := 0; n < (k+1)>>1; n++ {
			tmp1 := aQ24[n]
			tmp2 := aQ24[k-n-1]
			aQ24[n] = smlaww(tmp1, tmp2, rc)
			aQ24[k-n-1] = smlaww(tmp2, tmp1, rc)
		}
		aQ24[k] = -(rc << 8)
	}
}

// insertionSortDecreasingInt16 is silk_insertion_sort_decreasing_int16.
func insertionSortDecreasingInt16(a []int16, idx []int, L, K int) {
	for i := 0; i < K; i++ {
		idx[i] = i
	}
	for i := 1; i < K; i++ {
		value := a[i]
		j := i - 1
		for ; j >= 0 && value > a[j]; j-- {
			a[j+1] = a[j]
			idx[j+1] = idx[j]
		}
		a[j+1] = value
		idx[j+1] = i
	}
	for i := K; i < L; i++ {
		value := a[i]
		if value > a[K-1] {
			j := K - 2
			for ; j >= 0 && value > a[j]; j-- {
				a[j+1] = a[j]
				idx[j+1] = idx[j]
			}
			a[j+1] = value
			idx[j+1] = i
		}
	}
}

// insertionSortIncreasing is silk_insertion_sort_increasing.
func insertionSortIncreasing(a []int32, idx []int, L, K int) {
	for i := 0; i < K; i++ {
		idx[i] = i
	}
	for i := 1; i < K; i++ {
		value := a[i]
		j := i - 1
		for ; j >= 0 && value < a[j]; j-- {
			a[j+1] = a[j]
			idx[j+1] = idx[j]
		}
		a[j+1] = value
		idx[j+1] = i
	}
	for i := K; i < L; i++ {
		value := a[i]
		if value < a[K-1] {
			j := K - 2
			for ; j >= 0 && value < a[j]; j-- {
				a[j+1] = a[j]
				idx[j+1] = idx[j]
			}
			a[j+1] = value
			idx[j+1] = i
		}
	}
}

// findPitchLags is silk_find_pitch_lags_FIX.
func (e *encChan) findPitchLags(ctrl *encCtrl, res []int16, x []int16) {
	sc := &e.scr.pitch
	var autoCorr [maxFindPitchLPCOrder + 1]int32
	var rcQ15 [maxFindPitchLPCOrder]int16
	var aQ24 [maxFindPitchLPCOrder]int32
	var aQ12 [maxFindPitchLPCOrder]int16
	bufLen := e.laPitch + e.frameLength + e.ltpMemLength
	winLen := e.pitchLPCWinLength
	wsig := sc.wsig[:winLen]
	xp := bufLen - winLen
	applySineWindow(wsig, x[xp:], 1, e.laPitch)
	w := e.laPitch
	xp += e.laPitch
	mid := winLen - e.laPitch<<1
	copy(wsig[w:w+mid], x[xp:xp+mid])
	w += mid
	xp += mid
	applySineWindow(wsig[w:], x[xp:], 2, e.laPitch)
	order := e.pitchEstimationLPCOrder
	_ = autocorr(autoCorr[:], wsig, sc.xx[:], winLen, order+1)
	autoCorr[0] = smlawb(autoCorr[0], autoCorr[0], fixcf(1e-3, 16)) + 1
	resNrg := schur(rcQ15[:], autoCorr[:], order)
	ctrl.predGainQ16 = div32varQ(autoCorr[0], max(resNrg, 1), 16)
	k2a(aQ24[:], rcQ15[:], order)
	for i := 0; i < order; i++ {
		aQ12[i] = int16(sat16(aQ24[i] >> 12))
	}
	bwexpander(aQ12[:order], fixcf(0.99, 16))
	lpcAnalysisFilterEnc(res, x, aQ12[:order], bufLen, order)
	if e.indices.signalType != typeNoVoiceActivity && !e.firstFrameAfterReset {
		thrhldQ13 := fixc(0.6, 13)
		thrhldQ13 = smlabb(thrhldQ13, fixc(-0.004, 13), int32(order))
		thrhldQ13 = smlawb(thrhldQ13, fixc(-0.1, 21), int32(e.speechActivityQ8))
		thrhldQ13 = smlabb(thrhldQ13, fixc(-0.15, 13), int32(e.prevSignalType>>1))
		thrhldQ13 = smlawb(thrhldQ13, fixc(-0.1, 14), int32(e.inputTiltQ15))
		thrhldQ13 = sat16(thrhldQ13)
		if e.pitchAnalysisCore(res, &ctrl.pitchL, &e.indices.lagIndex, &e.indices.contourIndex, &e.ltpCorrQ15,
			e.prevLag, e.pitchEstThresholdQ16, int(thrhldQ13), e.fsKHz, e.pitchEstimationComplex, e.nbSubfr) == 0 {
			e.indices.signalType = typeVoiced
		} else {
			e.indices.signalType = typeUnvoiced
		}
	} else {
		ctrl.pitchL = [maxNbSubfr]int{}
		e.indices.lagIndex = 0
		e.indices.contourIndex = 0
		e.ltpCorrQ15 = 0
	}
}

// pitchAnalysisCore is silk_pitch_analysis_core (fixed point). It returns
// 0 for voiced, 1 for unvoiced.
func (e *encChan) pitchAnalysisCore(frameUnscaled []int16, pitchOut *[maxNbSubfr]int, lagIndex *int16,
	contourIndex *int8, ltpCorrQ15 *int, prevLag int, searchThres1Q16 int32, searchThres2Q13 int,
	fsKHz, complexity, nbSubfr int) int {
	sc := &e.scr.pitch
	var dSrch [peDSrchLength]int
	var CC [peNbCbksStage2Ext]int32
	frameLength := (peLTPMemLengthMs + nbSubfr*peSubfrLengthMs) * fsKHz
	frameLength4kHz := (peLTPMemLengthMs + nbSubfr*peSubfrLengthMs) * 4
	frameLength8kHz := (peLTPMemLengthMs + nbSubfr*peSubfrLengthMs) * 8
	sfLength := peSubfrLengthMs * fsKHz
	minLag := peMinLagMs * fsKHz
	maxLag := peMaxLagMs*fsKHz - 1

	energy, shift := sumSqrShift(frameUnscaled[:frameLength])
	shift += 3 - int(clz32(energy))
	frame := frameUnscaled
	if shift > 0 {
		shift = (shift + 1) >> 1
		for i := 0; i < frameLength; i++ {
			sc.frameScaled[i] = frameUnscaled[i] >> uint(shift)
		}
		frame = sc.frameScaled[:]
	}
	var filtState [6]int32
	var frame8kHz []int16
	if fsKHz == 16 {
		var s [2]int32
		resamplerDown2(&s, sc.frame8k[:frameLength8kHz], frame[:frameLength])
		frame8kHz = sc.frame8k[:]
	} else if fsKHz == 12 {
		var buf [resamplerMaxBatchMs*48 + orderFIR2_3]int32
		resamplerDown2_3(&filtState, sc.frame8k[:], frame[:frameLength], buf[:])
		frame8kHz = sc.frame8k[:]
	} else {
		frame8kHz = frame
	}
	{
		var s [2]int32
		resamplerDown2(&s, sc.frame4k[:frameLength4kHz], frame8kHz[:frameLength8kHz])
	}
	frame4kHz := sc.frame4k[:frameLength4kHz]
	for i := frameLength4kHz - 1; i > 0; i-- {
		frame4kHz[i] = int16(sat16(int32(frame4kHz[i]) + int32(frame4kHz[i-1])))
	}

	// First stage, 4 kHz.
	C := sc.C[:]
	xcorr32 := sc.xcorr32[:]
	clear(C[:(nbSubfr>>1)*cstride4kHz])
	tp := sfLength4kHz << 2
	for k := 0; k < nbSubfr>>1; k++ {
		target := frame4kHz[tp:]
		bp := tp - minLag4kHz
		pitchXcorr(target, frame4kHz[tp-maxLag4kHz:], xcorr32, sfLength8kHz, maxLag4kHz-minLag4kHz+1)
		crossCorr := xcorr32[maxLag4kHz-minLag4kHz]
		normalizer := innerProd(target, target, sfLength8kHz)
		normalizer += innerProd(frame4kHz[bp:], frame4kHz[bp:], sfLength8kHz)
		normalizer += smulbb(sfLength8kHz, 4000)
		C[k*cstride4kHz] = int16(div32varQ(crossCorr, normalizer, 13+1))
		for d := minLag4kHz + 1; d <= maxLag4kHz; d++ {
			bp--
			crossCorr = xcorr32[maxLag4kHz-d]
			normalizer += smulbb(int32(frame4kHz[bp]), int32(frame4kHz[bp])) -
				smulbb(int32(frame4kHz[bp+sfLength8kHz]), int32(frame4kHz[bp+sfLength8kHz]))
			C[k*cstride4kHz+d-minLag4kHz] = int16(div32varQ(crossCorr, normalizer, 13+1))
		}
		tp += sfLength8kHz
	}
	if nbSubfr == peMaxNbSubfr {
		for i := maxLag4kHz; i >= minLag4kHz; i-- {
			sum := int32(C[i-minLag4kHz]) + int32(C[cstride4kHz+i-minLag4kHz])
			sum = smlawb(sum, sum, int32(-i)<<4)
			C[i-minLag4kHz] = int16(sum)
		}
	} else {
		for i := maxLag4kHz; i >= minLag4kHz; i-- {
			sum := int32(C[i-minLag4kHz]) << 1
			sum = smlawb(sum, sum, int32(-i)<<4)
			C[i-minLag4kHz] = int16(sum)
		}
	}
	lengthDSrch := 4 + complexity<<1
	insertionSortDecreasingInt16(C, dSrch[:], cstride4kHz, lengthDSrch)
	Cmax := int32(C[0])
	if Cmax < fixc(0.2, 14) {
		*pitchOut = [maxNbSubfr]int{}
		*ltpCorrQ15 = 0
		*lagIndex = 0
		*contourIndex = 0
		return 1
	}
	threshold := smulwb(searchThres1Q16, Cmax)
	for i := 0; i < lengthDSrch; i++ {
		if int32(C[i]) > threshold {
			dSrch[i] = (dSrch[i] + minLag4kHz) << 1
		} else {
			lengthDSrch = i
			break
		}
	}
	dComp := sc.dComp[:]
	clear(dComp)
	for i := 0; i < lengthDSrch; i++ {
		dComp[dSrch[i]-dCompMin] = 1
	}
	for i := dCompMax - 1; i >= minLag8kHz; i-- {
		dComp[i-dCompMin] += dComp[i-1-dCompMin] + dComp[i-2-dCompMin]
	}
	lengthDSrch = 0
	for i := minLag8kHz; i < maxLag8kHz+1; i++ {
		if dComp[i+1-dCompMin] > 0 {
			dSrch[lengthDSrch] = i
			lengthDSrch++
		}
	}
	for i := dCompMax - 1; i >= minLag8kHz; i-- {
		dComp[i-dCompMin] += dComp[i-1-dCompMin] + dComp[i-2-dCompMin] + dComp[i-3-dCompMin]
	}
	lengthDComp := 0
	for i := minLag8kHz; i < dCompMax; i++ {
		if dComp[i-dCompMin] > 0 {
			dComp[lengthDComp] = int16(i - 2)
			lengthDComp++
		}
	}

	// Second stage, 8 kHz.
	clear(C[:nbSubfr*cstride8kHz])
	tp = peLTPMemLengthMs * 8
	for k := 0; k < nbSubfr; k++ {
		target := frame8kHz[tp:]
		energyTarget := innerProd(target, target, sfLength8kHz) + 1
		for j := 0; j < lengthDComp; j++ {
			d := int(dComp[j])
			basis := frame8kHz[tp-d:]
			crossCorr := innerProd(target, basis, sfLength8kHz)
			if crossCorr > 0 {
				energyBasis := innerProd(basis, basis, sfLength8kHz)
				C[k*cstride8kHz+d-(minLag8kHz-2)] = int16(div32varQ(crossCorr, energyTarget+energyBasis, 13+1))
			} else {
				C[k*cstride8kHz+d-(minLag8kHz-2)] = 0
			}
		}
		tp += sfLength8kHz
	}
	CCmax := int32(int32Min)
	CCmaxB := int32(int32Min)
	CBimax := 0
	lag := -1
	var prevLagLog2Q7 int32
	if prevLag > 0 {
		if fsKHz == 12 {
			prevLag = (prevLag << 1) / 3
		} else if fsKHz == 16 {
			prevLag >>= 1
		}
		prevLagLog2Q7 = lin2log(int32(prevLag))
	}
	var lagCB []int8
	var cbkSize, nbCbkSearch int
	if nbSubfr == peMaxNbSubfr {
		cbkSize = peNbCbksStage2Ext
		lagCB = tCB_lags_stage2[:]
		if fsKHz == 8 && complexity > silkPEMinComplex {
			nbCbkSearch = peNbCbksStage2Ext
		} else {
			nbCbkSearch = peNbCbksStage2
		}
	} else {
		cbkSize = peNbCbksStage210ms
		lagCB = tCB_lags_stage2_10_ms[:]
		nbCbkSearch = peNbCbksStage210ms
	}
	shortlagBias := int32(nbSubfr) * fixcf(0.2, 13)
	prevlagBias := int32(nbSubfr) * fixcf(0.2, 13)
	for k := 0; k < lengthDSrch; k++ {
		d := dSrch[k]
		for j := 0; j < nbCbkSearch; j++ {
			CC[j] = 0
			for i := 0; i < nbSubfr; i++ {
				dSubfr := d + int(lagCB[i*cbkSize+j])
				CC[j] += int32(C[i*cstride8kHz+dSubfr-(minLag8kHz-2)])
			}
		}
		CCmaxNew := int32(int32Min)
		CBimaxNew := 0
		for i := 0; i < nbCbkSearch; i++ {
			if CC[i] > CCmaxNew {
				CCmaxNew = CC[i]
				CBimaxNew = i
			}
		}
		lagLog2Q7 := lin2log(int32(d))
		CCmaxNewB := CCmaxNew - smulbb(shortlagBias, lagLog2Q7)>>7
		if prevLag > 0 {
			deltaLagLog2SqrQ7 := lagLog2Q7 - prevLagLog2Q7
			deltaLagLog2SqrQ7 = smulbb(deltaLagLog2SqrQ7, deltaLagLog2SqrQ7) >> 7
			prevLagBiasQ13 := smulbb(prevlagBias, int32(*ltpCorrQ15)) >> 15
			prevLagBiasQ13 = (prevLagBiasQ13 * deltaLagLog2SqrQ7) / (deltaLagLog2SqrQ7 + fixc(0.5, 7))
			CCmaxNewB -= prevLagBiasQ13
		}
		if CCmaxNewB > CCmaxB && CCmaxNew > smulbb(int32(nbSubfr), int32(searchThres2Q13)) &&
			int(tCB_lags_stage2[CBimaxNew]) <= minLag8kHz {
			CCmaxB = CCmaxNewB
			CCmax = CCmaxNew
			lag = d
			CBimax = CBimaxNew
		}
	}
	if lag == -1 {
		*pitchOut = [maxNbSubfr]int{}
		*ltpCorrQ15 = 0
		*lagIndex = 0
		*contourIndex = 0
		return 1
	}
	*ltpCorrQ15 = int((CCmax / int32(nbSubfr)) << 2)
	if fsKHz > 8 {
		CBimaxOld := CBimax
		if fsKHz == 12 {
			lag = (lag * 3) >> 1
		} else if fsKHz == 16 {
			lag <<= 1
		} else {
			lag *= 3
		}
		lag = limitInt(lag, minLag, maxLag)
		startLag := max(lag-2, minLag)
		endLag := min(lag+2, maxLag)
		lagNew := lag
		CBimax = 0
		CCmax = int32Min
		for k := 0; k < nbSubfr; k++ {
			pitchOut[k] = lag + 2*int(tCB_lags_stage2[k*peNbCbksStage2Ext+CBimaxOld])
		}
		if nbSubfr == peMaxNbSubfr {
			nbCbkSearch = int(tnb_cbk_searchs_stage3[complexity])
			cbkSize = peNbCbksStage3Max
			lagCB = tCB_lags_stage3[:]
		} else {
			nbCbkSearch = peNbCbksStage310ms
			cbkSize = peNbCbksStage310ms
			lagCB = tCB_lags_stage3_10_ms[:]
		}
		energiesSt3 := sc.energiesSt3[:nbSubfr*nbCbkSearch]
		crossCorrSt3 := sc.crossCorrSt3[:nbSubfr*nbCbkSearch]
		pAnaCalcCorrSt3(crossCorrSt3, frame, startLag, sfLength, nbSubfr, complexity)
		pAnaCalcEnergySt3(energiesSt3, frame, startLag, sfLength, nbSubfr, complexity)
		lagCounter := 0
		contourBiasQ15 := fixcf(0.05, 15) / int32(lag)
		target := frame[peLTPMemLengthMs*fsKHz:]
		energyTarget := innerProd(target, target, nbSubfr*sfLength) + 1
		for d := startLag; d <= endLag; d++ {
			for j := 0; j < nbCbkSearch; j++ {
				var crossCorr int32
				energy := energyTarget
				for k := 0; k < nbSubfr; k++ {
					crossCorr += crossCorrSt3[k*nbCbkSearch+j][lagCounter]
					energy += energiesSt3[k*nbCbkSearch+j][lagCounter]
				}
				var CCmaxNew int32
				if crossCorr > 0 {
					CCmaxNew = div32varQ(crossCorr, energy, 13+1)
					diff := int16Max - contourBiasQ15*int32(j)
					CCmaxNew = smulwb(CCmaxNew, diff)
				}
				if CCmaxNew > CCmax && d+int(tCB_lags_stage3[j]) <= maxLag {
					CCmax = CCmaxNew
					lagNew = d
					CBimax = j
				}
			}
			lagCounter++
		}
		for k := 0; k < nbSubfr; k++ {
			pitchOut[k] = lagNew + int(lagCB[k*cbkSize+CBimax])
			pitchOut[k] = limitInt(pitchOut[k], minLag, peMaxLagMs*fsKHz)
		}
		*lagIndex = int16(lagNew - minLag)
		*contourIndex = int8(CBimax)
	} else {
		for k := 0; k < nbSubfr; k++ {
			pitchOut[k] = lag + int(lagCB[k*cbkSize+CBimax])
			pitchOut[k] = limitInt(pitchOut[k], minLag8kHz, peMaxLagMs*8)
		}
		*lagIndex = int16(lag - minLag8kHz)
		*contourIndex = int8(CBimax)
	}
	return 0
}

func stage3Tables(nbSubfr, complexity int) (lagRange []int8, lagCB []int8, nbCbkSearch, cbkSize int) {
	if nbSubfr == peMaxNbSubfr {
		return tLag_range_stage3[complexity*8 : complexity*8+8], tCB_lags_stage3[:],
			int(tnb_cbk_searchs_stage3[complexity]), peNbCbksStage3Max
	}
	return tLag_range_stage3_10_ms[:], tCB_lags_stage3_10_ms[:], peNbCbksStage310ms, peNbCbksStage310ms
}

// pAnaCalcCorrSt3 is silk_P_Ana_calc_corr_st3.
func pAnaCalcCorrSt3(crossCorrSt3 [][peNbStage3Lags]int32, frame []int16, startLag, sfLength, nbSubfr, complexity int) {
	var scratchMem, xcorr32 [peScratchSize]int32
	lagRange, lagCB, nbCbkSearch, cbkSize := stage3Tables(nbSubfr, complexity)
	tp := sfLength << 2
	for k := 0; k < nbSubfr; k++ {
		lagCounter := 0
		lagLow := int(lagRange[k*2])
		lagHigh := int(lagRange[k*2+1])
		pitchXcorr(frame[tp:], frame[tp-startLag-lagHigh:], xcorr32[:], sfLength, lagHigh-lagLow+1)
		for j := lagLow; j <= lagHigh; j++ {
			scratchMem[lagCounter] = xcorr32[lagHigh-j]
			lagCounter++
		}
		delta := lagLow
		for i := 0; i < nbCbkSearch; i++ {
			idx := int(lagCB[k*cbkSize+i]) - delta
			for j := 0; j < peNbStage3Lags; j++ {
				crossCorrSt3[k*nbCbkSearch+i][j] = scratchMem[idx+j]
			}
		}
		tp += sfLength
	}
}

// pAnaCalcEnergySt3 is silk_P_Ana_calc_energy_st3.
func pAnaCalcEnergySt3(energiesSt3 [][peNbStage3Lags]int32, frame []int16, startLag, sfLength, nbSubfr, complexity int) {
	var scratchMem [peScratchSize]int32
	lagRange, lagCB, nbCbkSearch, cbkSize := stage3Tables(nbSubfr, complexity)
	tp := sfLength << 2
	for k := 0; k < nbSubfr; k++ {
		lagCounter := 0
		bp := tp - (startLag + int(lagRange[k*2]))
		energy := innerProd(frame[bp:], frame[bp:], sfLength)
		scratchMem[lagCounter] = energy
		lagCounter++
		lagDiff := int(lagRange[k*2+1]) - int(lagRange[k*2]) + 1
		for i := 1; i < lagDiff; i++ {
			v := int32(frame[bp+sfLength-i])
			energy -= smulbb(v, v)
			v = int32(frame[bp-i])
			energy = addSat32(energy, smulbb(v, v))
			scratchMem[lagCounter] = energy
			lagCounter++
		}
		delta := int(lagRange[k*2])
		for i := 0; i < nbCbkSearch; i++ {
			idx := int(lagCB[k*cbkSize+i]) - delta
			for j := 0; j < peNbStage3Lags; j++ {
				energiesSt3[k*nbCbkSearch+i][j] = scratchMem[idx+j]
			}
		}
		tp += sfLength
	}
}

// lpcAnalysisFilterEnc is silk_LPC_analysis_filter (as lpcAnalysisFilter),
// with the inner product reversed over a fixed-length window so the
// compiler can drop bounds checks. Integer sums wrap identically in any
// order.
func lpcAnalysisFilterEnc(out []int16, in []int16, B []int16, length, d int) {
	B = B[:d:d]
	for ix := d; ix < length; ix++ {
		w := in[ix-d : ix : ix] // w[d-1] is in[ix-1]
		var acc int32
		for j, b := range B {
			acc += int32(w[d-1-j]) * int32(b)
		}
		acc = int32(in[ix])<<12 - acc
		out[ix] = int16(sat16(rshiftRound(acc, 12)))
	}
	clear(out[:d])
}
