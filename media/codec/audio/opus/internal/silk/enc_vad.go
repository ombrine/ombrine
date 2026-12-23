// Voice activity detector and variable filters: ports of libopus
// silk/VAD.c, ana_filt_bank_1.c, sigm_Q15.c, biquad_alt.c,
// LP_variable_cutoff.c and HP_variable_cutoff.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

// vadInit is silk_VAD_Init.
func (v *vadState) init() {
	*v = vadState{}
	for b := 0; b < vadNBands; b++ {
		v.noiseLevelBias[b] = max(vadNoiseLevelsBias/int32(b+1), 1)
	}
	for b := 0; b < vadNBands; b++ {
		v.nl[b] = 100 * v.noiseLevelBias[b]
		v.invNL[b] = int32Max / v.nl[b]
	}
	v.counter = 15
	for b := 0; b < vadNBands; b++ {
		v.nrgRatioSmthQ8[b] = 100 * 256
	}
}

var tiltWeights = [vadNBands]int32{30000, 6000, -12000, -12000}

// addPosSat32 is silk_ADD_POS_SAT32.
func addPosSat32(a, b int32) int32 {
	if uint32(a+b)&0x80000000 != 0 {
		return int32Max
	}
	return a + b
}

// vadGetSAQ8 is silk_VAD_GetSA_Q8_c; in is the frame (frameLength samples).
func (e *encChan) vadGetSAQ8(in []int16) {
	v := &e.sVAD
	var X [maxFrameLength * 5 / 4]int16
	var xnrg, nrgToNoiseRatioQ8 [vadNBands]int32
	var xOffset [vadNBands]int
	fl := e.frameLength
	dfl1 := fl >> 1
	dfl2 := fl >> 2
	dfl := fl >> 3
	xOffset[0] = 0
	xOffset[1] = dfl + dfl2
	xOffset[2] = xOffset[1] + dfl
	xOffset[3] = xOffset[2] + dfl2
	anaFiltBank1(in, &v.anaState, X[:], X[xOffset[3]:], fl)
	anaFiltBank1(X[:], &v.anaState1, X[:], X[xOffset[2]:], dfl1)
	anaFiltBank1(X[:], &v.anaState2, X[:], X[xOffset[1]:], dfl2)
	X[dfl-1] = X[dfl-1] >> 1
	hpStateTmp := X[dfl-1]
	for i := dfl - 1; i > 0; i-- {
		X[i-1] = X[i-1] >> 1
		X[i] -= X[i-1]
	}
	X[0] -= v.hpState
	v.hpState = hpStateTmp
	var sumSquared int32
	for b := 0; b < vadNBands; b++ {
		dfl := fl >> uint(min(vadNBands-b, vadNBands-1))
		decSubframeLength := dfl >> vadInternalSubframesLg2
		decSubframeOffset := 0
		xnrg[b] = v.xnrgSubfr[b]
		for s := 0; s < vadInternalSubframes; s++ {
			sumSquared = 0
			for i := 0; i < decSubframeLength; i++ {
				xTmp := int32(X[xOffset[b]+i+decSubframeOffset]) >> 3
				sumSquared = smlabb(sumSquared, xTmp, xTmp)
			}
			if s < vadInternalSubframes-1 {
				xnrg[b] = addPosSat32(xnrg[b], sumSquared)
			} else {
				xnrg[b] = addPosSat32(xnrg[b], sumSquared>>1)
			}
			decSubframeOffset += decSubframeLength
		}
		v.xnrgSubfr[b] = sumSquared
	}
	v.getNoiseLevels(&xnrg)
	sumSquared = 0
	var inputTilt int32
	for b := 0; b < vadNBands; b++ {
		speechNrg := xnrg[b] - v.nl[b]
		if speechNrg > 0 {
			if uint32(xnrg[b])&0xFF800000 == 0 {
				nrgToNoiseRatioQ8[b] = (xnrg[b] << 8) / (v.nl[b] + 1)
			} else {
				nrgToNoiseRatioQ8[b] = xnrg[b] / (v.nl[b]>>8 + 1)
			}
			snrQ7 := lin2log(nrgToNoiseRatioQ8[b]) - 8*128
			sumSquared = smlabb(sumSquared, snrQ7, snrQ7)
			if speechNrg < 1<<20 {
				snrQ7 = smulwb(sqrtApprox(speechNrg)<<6, snrQ7)
			}
			inputTilt = smlawb(inputTilt, tiltWeights[b], snrQ7)
		} else {
			nrgToNoiseRatioQ8[b] = 256
		}
	}
	sumSquared = sumSquared / vadNBands
	pSNRdBQ7 := int32(int16(3 * sqrtApprox(sumSquared)))
	saQ15 := sigmQ15(smulwb(vadSNRFactorQ16, pSNRdBQ7) - vadNegativeOffsetQ5)
	e.inputTiltQ15 = int((sigmQ15(inputTilt) - 16384) << 1)
	var speechNrg int32
	for b := 0; b < vadNBands; b++ {
		speechNrg += int32(b+1) * ((xnrg[b] - v.nl[b]) >> 4)
	}
	if fl == 20*e.fsKHz {
		speechNrg >>= 1
	}
	if speechNrg <= 0 {
		saQ15 >>= 1
	} else if speechNrg < 16384 {
		speechNrg <<= 16
		speechNrg = sqrtApprox(speechNrg)
		saQ15 = smulwb(32768+speechNrg, saQ15)
	}
	e.speechActivityQ8 = int(min(saQ15>>7, 255))
	smoothCoefQ16 := smulwb(vadSNRSmoothCoefQ18, smulwb(saQ15, saQ15))
	if fl == 10*e.fsKHz {
		smoothCoefQ16 >>= 1
	}
	for b := 0; b < vadNBands; b++ {
		v.nrgRatioSmthQ8[b] = smlawb(v.nrgRatioSmthQ8[b], nrgToNoiseRatioQ8[b]-v.nrgRatioSmthQ8[b], smoothCoefQ16)
		snrQ7 := 3 * (lin2log(v.nrgRatioSmthQ8[b]) - 8*128)
		e.inputQualityBandsQ15[b] = int(sigmQ15((snrQ7 - 16*128) >> 4))
	}
}

// getNoiseLevels is silk_VAD_GetNoiseLevels.
func (v *vadState) getNoiseLevels(pX *[vadNBands]int32) {
	var minCoef int32
	if v.counter < 1000 {
		minCoef = int16Max / (v.counter>>4 + 1)
		v.counter++
	}
	for k := 0; k < vadNBands; k++ {
		nl := v.nl[k]
		nrg := addPosSat32(pX[k], v.noiseLevelBias[k])
		invNrg := int32Max / nrg
		var coef int32
		if nrg > nl<<3 {
			coef = vadNoiseLevelSmoothQ16 >> 3
		} else if nrg < nl {
			coef = vadNoiseLevelSmoothQ16
		} else {
			coef = smulwb(smulww(invNrg, nl), vadNoiseLevelSmoothQ16<<1)
		}
		coef = max(coef, minCoef)
		v.invNL[k] = smlawb(v.invNL[k], invNrg-v.invNL[k], coef)
		nl = int32Max / v.invNL[k]
		nl = min(nl, 0x00FFFFFF)
		v.nl[k] = nl
	}
}

const (
	aFB1_20 = 5394 << 1
	aFB1_21 = -24290
)

// anaFiltBank1 is silk_ana_filt_bank_1. outL may alias in (it trails the
// reads).
func anaFiltBank1(in []int16, S *[2]int32, outL, outH []int16, n int) {
	n2 := n >> 1
	for k := 0; k < n2; k++ {
		in32 := int32(in[2*k]) << 10
		Y := in32 - S[0]
		X := smlawb(Y, Y, aFB1_21)
		out1 := S[0] + X
		S[0] = in32 + X
		in32 = int32(in[2*k+1]) << 10
		Y = in32 - S[1]
		X = smulwb(Y, aFB1_20)
		out2 := S[1] + X
		S[1] = in32 + X
		outL[k] = int16(sat16(rshiftRound(out2+out1, 11)))
		outH[k] = int16(sat16(rshiftRound(out2-out1, 11)))
	}
}

var (
	sigmLUTSlopeQ10 = [6]int32{237, 153, 73, 30, 12, 7}
	sigmLUTPosQ15   = [6]int32{16384, 23955, 28861, 31213, 32178, 32548}
	sigmLUTNegQ15   = [6]int32{16384, 8812, 3906, 1554, 589, 219}
)

// sigmQ15 is silk_sigm_Q15.
func sigmQ15(inQ5 int32) int32 {
	if inQ5 < 0 {
		inQ5 = -inQ5
		if inQ5 >= 6*32 {
			return 0
		}
		ind := inQ5 >> 5
		return sigmLUTNegQ15[ind] - smulbb(sigmLUTSlopeQ10[ind], inQ5&0x1F)
	}
	if inQ5 >= 6*32 {
		return 32767
	}
	ind := inQ5 >> 5
	return sigmLUTPosQ15[ind] + smulbb(sigmLUTSlopeQ10[ind], inQ5&0x1F)
}

// biquadAltStride1 is silk_biquad_alt_stride1 (in and out may alias).
func biquadAltStride1(in []int16, B, A []int32, S *[2]int32, out []int16, n int) {
	a0L := (-A[0]) & 0x00003FFF
	a0U := (-A[0]) >> 14
	a1L := (-A[1]) & 0x00003FFF
	a1U := (-A[1]) >> 14
	for k := 0; k < n; k++ {
		inval := int32(in[k])
		out32Q14 := smlawb(S[0], B[0], inval) << 2
		S[0] = S[1] + rshiftRound(smulwb(out32Q14, a0L), 14)
		S[0] = smlawb(S[0], out32Q14, a0U)
		S[0] = smlawb(S[0], B[1], inval)
		S[1] = rshiftRound(smulwb(out32Q14, a1L), 14)
		S[1] = smlawb(S[1], out32Q14, a1U)
		S[1] = smlawb(S[1], B[2], inval)
		out[k] = int16(sat16((out32Q14 + (1 << 14) - 1) >> 14))
	}
}

// lpInterpolateFilterTaps is silk_LP_interpolate_filter_taps.
func lpInterpolateFilterTaps(B *[transitionNB]int32, A *[transitionNA]int32, ind int, facQ16 int32) {
	bt := func(i, j int) int32 { return tTransition_LP_B_Q28[i*transitionNB+j] }
	at := func(i, j int) int32 { return tTransition_LP_A_Q28[i*transitionNA+j] }
	if ind < transitionIntNum-1 {
		if facQ16 > 0 {
			if facQ16 < 32768 {
				for nb := 0; nb < transitionNB; nb++ {
					B[nb] = smlawb(bt(ind, nb), bt(ind+1, nb)-bt(ind, nb), facQ16)
				}
				for na := 0; na < transitionNA; na++ {
					A[na] = smlawb(at(ind, na), at(ind+1, na)-at(ind, na), facQ16)
				}
			} else {
				for nb := 0; nb < transitionNB; nb++ {
					B[nb] = smlawb(bt(ind+1, nb), bt(ind+1, nb)-bt(ind, nb), facQ16-(1<<16))
				}
				for na := 0; na < transitionNA; na++ {
					A[na] = smlawb(at(ind+1, na), at(ind+1, na)-at(ind, na), facQ16-(1<<16))
				}
			}
		} else {
			for nb := 0; nb < transitionNB; nb++ {
				B[nb] = bt(ind, nb)
			}
			for na := 0; na < transitionNA; na++ {
				A[na] = at(ind, na)
			}
		}
	} else {
		for nb := 0; nb < transitionNB; nb++ {
			B[nb] = bt(transitionIntNum-1, nb)
		}
		for na := 0; na < transitionNA; na++ {
			A[na] = at(transitionIntNum-1, na)
		}
	}
}

// lpVariableCutoff is silk_LP_variable_cutoff.
func (lp *lpState) variableCutoff(frame []int16, frameLength int) {
	if lp.mode == 0 {
		return
	}
	var B [transitionNB]int32
	var A [transitionNA]int32
	facQ16 := (transitionFrames - lp.transitionFrameNo) << (16 - 6)
	ind := int(facQ16 >> 16)
	facQ16 -= int32(ind) << 16
	lpInterpolateFilterTaps(&B, &A, ind, facQ16)
	lp.transitionFrameNo = limit32(lp.transitionFrameNo+int32(lp.mode), 0, transitionFrames)
	biquadAltStride1(frame, B[:], A[:], &lp.inLPState, frame, frameLength)
}

// hpVariableCutoff is silk_HP_variable_cutoff (applied to channel 0).
func (e *encChan) hpVariableCutoff() {
	if e.prevSignalType == typeVoiced {
		pitchFreqHzQ16 := (int32(e.fsKHz*1000) << 16) / int32(e.prevLag)
		pitchFreqLogQ7 := lin2log(pitchFreqHzQ16) - 16<<7
		qualityQ15 := int32(e.inputQualityBandsQ15[0])
		pitchFreqLogQ7 = smlawb(pitchFreqLogQ7, smulwb((-qualityQ15)<<2, qualityQ15),
			pitchFreqLogQ7-(lin2log(fixc(60, 16))-16<<7))
		deltaFreqQ7 := pitchFreqLogQ7 - e.variableHPSmth1Q15>>8
		if deltaFreqQ7 < 0 {
			deltaFreqQ7 *= 3
		}
		lim := fixcf(0.4, 7)
		deltaFreqQ7 = limit32(deltaFreqQ7, -lim, lim)
		e.variableHPSmth1Q15 = smlawb(e.variableHPSmth1Q15, smulbb(int32(e.speechActivityQ8), deltaFreqQ7), fixcf(0.1, 16))
		e.variableHPSmth1Q15 = limit32(e.variableHPSmth1Q15, lin2log(60)<<8, lin2log(100)<<8)
	}
}
