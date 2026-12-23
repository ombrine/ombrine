// Parameter decoding: ports of libopus silk/decode_parameters.c,
// gain_quant.c (silk_gains_dequant), NLSF_decode.c, NLSF_stabilize.c,
// NLSF2A.c, LPC_fit.c, LPC_inv_pred_gain.c, bwexpander.c, bwexpander_32.c,
// decode_pitch.c, LPC_analysis_filter.c and sort.c (decoder parts).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

const (
	gainOffset      = (2*128)/6 + 16*128 // OFFSET in gain_quant.c
	gainInvScaleQ16 = (65536 * (((88 - 2) * 128) / 6)) / (nLevelsQGain - 1)
)

// gainsDequant is silk_gains_dequant.
func gainsDequant(gainQ16 *[maxNbSubfr]int32, ind *[maxNbSubfr]int8, prevInd *int8, conditional bool, nbSubfr int) {
	for k := 0; k < nbSubfr; k++ {
		p := int(*prevInd)
		if k == 0 && !conditional {
			p = max(int(ind[k]), p-16)
		} else {
			indTmp := int(ind[k]) + minDeltaGainQuant
			thr := 2*maxDeltaGainQuant - nLevelsQGain + p
			if indTmp > thr {
				p += indTmp<<1 - thr
			} else {
				p += indTmp
			}
		}
		p = limitInt(p, 0, nLevelsQGain-1)
		*prevInd = int8(p)
		gainQ16[k] = log2lin(min(smulwb(gainInvScaleQ16, int32(p))+gainOffset, 3967))
	}
}

// nlsfDecode is silk_NLSF_decode.
func nlsfDecode(nlsfQ15 []int16, indices *[maxLPCOrder + 1]int8, cb *nlsfCB) {
	var predQ8 [maxLPCOrder]uint8
	var ecIx [maxLPCOrder]int16
	var resQ10 [maxLPCOrder]int16
	nlsfUnpack(&ecIx, &predQ8, cb, int(indices[0]))

	// silk_NLSF_residual_dequant
	outQ10 := int32(0)
	for i := cb.order - 1; i >= 0; i-- {
		predQ10 := smulbb(outQ10, int32(int16(predQ8[i]))) >> 8
		outQ10 = int32(indices[i+1]) << 10
		if outQ10 > 0 {
			outQ10 -= 102 // SILK_FIX_CONST(NLSF_QUANT_LEVEL_ADJ, 10)
		} else if outQ10 < 0 {
			outQ10 += 102
		}
		outQ10 = smlawb(predQ10, outQ10, cb.quantStepSizeQ16)
		resQ10[i] = int16(outQ10)
	}

	base := int(indices[0]) * cb.order
	cbElem := cb.cb1NLSFQ8[base : base+cb.order]
	cbWght := cb.cb1WghtQ9[base : base+cb.order]
	for i := 0; i < cb.order; i++ {
		tmp := (int32(resQ10[i])<<14)/int32(cbWght[i]) + int32(int16(cbElem[i]))<<7
		nlsfQ15[i] = int16(limit32(tmp, 0, 32767))
	}
	nlsfStabilize(nlsfQ15[:cb.order], cb.deltaMinQ15)
}

// nlsfStabilize is silk_NLSF_stabilize.
func nlsfStabilize(nlsf []int16, deltaMin []int16) {
	L := len(nlsf)
	const maxLoops = 20
	loops := 0
	for ; loops < maxLoops; loops++ {
		minDiff := int32(nlsf[0]) - int32(deltaMin[0])
		I := 0
		for i := 1; i <= L-1; i++ {
			diff := int32(nlsf[i]) - (int32(nlsf[i-1]) + int32(deltaMin[i]))
			if diff < minDiff {
				minDiff = diff
				I = i
			}
		}
		diff := int32(1<<15) - (int32(nlsf[L-1]) + int32(deltaMin[L]))
		if diff < minDiff {
			minDiff = diff
			I = L
		}
		if minDiff >= 0 {
			return
		}
		if I == 0 {
			nlsf[0] = deltaMin[0]
		} else if I == L {
			nlsf[L-1] = int16(int32(1<<15) - int32(deltaMin[L]))
		} else {
			minCenter := int32(0)
			for k := 0; k < I; k++ {
				minCenter += int32(deltaMin[k])
			}
			minCenter += int32(deltaMin[I]) >> 1
			maxCenter := int32(1 << 15)
			for k := L; k > I; k-- {
				maxCenter -= int32(deltaMin[k])
			}
			maxCenter -= int32(deltaMin[I]) >> 1
			center := int16(limit32(rshiftRound(int32(nlsf[I-1])+int32(nlsf[I]), 1), minCenter, maxCenter))
			nlsf[I-1] = center - int16(deltaMin[I]>>1)
			nlsf[I] = nlsf[I-1] + deltaMin[I]
		}
	}
	// Fall back: insertion sort and clamp.
	for i := 1; i < L; i++ {
		v := nlsf[i]
		j := i - 1
		for ; j >= 0 && v < nlsf[j]; j-- {
			nlsf[j+1] = nlsf[j]
		}
		nlsf[j+1] = v
	}
	nlsf[0] = int16(max(int32(nlsf[0]), int32(deltaMin[0])))
	for i := 1; i < L; i++ {
		nlsf[i] = int16(max(int32(nlsf[i]), sat16(int32(nlsf[i-1])+int32(deltaMin[i]))))
	}
	nlsf[L-1] = int16(min(int32(nlsf[L-1]), int32(1<<15)-int32(deltaMin[L])))
	for i := L - 2; i >= 0; i-- {
		nlsf[i] = int16(min(int32(nlsf[i]), int32(nlsf[i+1])-int32(deltaMin[i+1])))
	}
}

const qa16 = 16

func nlsf2aFindPoly(out []int32, cLSF []int32, dd int) {
	out[0] = 1 << qa16
	out[1] = -cLSF[0]
	for k := 1; k < dd; k++ {
		ftmp := cLSF[2*k]
		out[k+1] = out[k-1]<<1 - int32(rshiftRound64(int64(ftmp)*int64(out[k]), qa16))
		for n := k; n > 1; n-- {
			out[n] += out[n-2] - int32(rshiftRound64(int64(ftmp)*int64(out[n-1]), qa16))
		}
		out[1] -= ftmp
	}
}

var (
	nlsfOrdering16 = [16]uint8{0, 15, 8, 7, 4, 11, 12, 3, 2, 13, 10, 5, 6, 9, 14, 1}
	nlsfOrdering10 = [10]uint8{0, 9, 6, 3, 4, 5, 8, 1, 2, 7}
)

// nlsf2a is silk_NLSF2A; d is 10 or 16.
func nlsf2a(aQ12 []int16, nlsf []int16, d int) {
	var cosLSF [maxLPCOrder]int32
	var P, Q [maxLPCOrder/2 + 1]int32
	var a32 [maxLPCOrder]int32
	ordering := nlsfOrdering10[:]
	if d == 16 {
		ordering = nlsfOrdering16[:]
	}
	for k := 0; k < d; k++ {
		n := int32(nlsf[k])
		if n < 0 {
			n = 0 // NLSFs are always stabilised into [0, 32767]
		}
		fInt := n >> (15 - 7)
		fFrac := n - fInt<<(15-7)
		cosVal := int32(tLSFCosTab_FIX_Q12[fInt])
		delta := int32(tLSFCosTab_FIX_Q12[fInt+1]) - cosVal
		cosLSF[ordering[k]] = rshiftRound(cosVal<<8+delta*fFrac, 20-qa16)
	}
	dd := d >> 1
	nlsf2aFindPoly(P[:], cosLSF[0:], dd)
	nlsf2aFindPoly(Q[:], cosLSF[1:], dd)
	for k := 0; k < dd; k++ {
		pt := P[k+1] + P[k]
		qt := Q[k+1] - Q[k]
		a32[k] = -qt - pt
		a32[d-k-1] = qt - pt
	}
	lpcFit(aQ12, a32[:d], 12, qa16+1)
	for i := 0; lpcInversePredGain(aQ12[:d]) == 0 && i < maxLPCStabilizeIters; i++ {
		bwexpander32(a32[:d], 65536-int32(2)<<uint(i))
		for k := 0; k < d; k++ {
			aQ12[k] = int16(rshiftRound(a32[k], qa16+1-12))
		}
	}
}

// lpcFit is silk_LPC_fit.
func lpcFit(aOut []int16, aIn []int32, qOut, qIn uint) {
	d := len(aIn)
	idx := 0
	i := 0
	for ; i < 10; i++ {
		maxabs := int32(0)
		for k := 0; k < d; k++ {
			a := abs32(aIn[k])
			if a > maxabs {
				maxabs = a
				idx = k
			}
		}
		maxabs = rshiftRound(maxabs, qIn-qOut)
		if maxabs > int16Max {
			maxabs = min(maxabs, 163838)
			chirpQ16 := int32(65470) - ((maxabs-int16Max)<<14)/((maxabs*int32(idx+1))>>2)
			bwexpander32(aIn, chirpQ16)
		} else {
			break
		}
	}
	if i == 10 {
		for k := 0; k < d; k++ {
			aOut[k] = int16(sat16(rshiftRound(aIn[k], qIn-qOut)))
			aIn[k] = int32(aOut[k]) << (qIn - qOut)
		}
	} else {
		for k := 0; k < d; k++ {
			aOut[k] = int16(rshiftRound(aIn[k], qIn-qOut))
		}
	}
}

const (
	qa24          = 24
	aLimit        = 16773022 // SILK_FIX_CONST(0.99975, 24)
	invGainMinQ30 = 107374   // SILK_FIX_CONST(1.0f/MAX_PREDICTION_POWER_GAIN, 30)
)

func mul32FracQ(a, b int32, q uint) int32 { return int32(rshiftRound64(int64(a)*int64(b), q)) }

func lpcInversePredGainQA(A []int32) int32 {
	order := len(A)
	invGainQ30 := int32(1 << 30)
	k := order - 1
	for ; k > 0; k-- {
		if A[k] > aLimit || A[k] < -aLimit {
			return 0
		}
		rcQ31 := -(A[k] << (31 - qa24))
		rcMult1Q30 := int32(1<<30) - smmul(rcQ31, rcQ31)
		invGainQ30 = smmul(invGainQ30, rcMult1Q30) << 2
		if invGainQ30 < invGainMinQ30 {
			return 0
		}
		mult2Q := 32 - clz32(abs32(rcMult1Q30))
		rcMult2 := inverse32varQ(rcMult1Q30, int(mult2Q+30))
		for n := 0; n < (k+1)>>1; n++ {
			tmp1 := A[n]
			tmp2 := A[k-n-1]
			t64 := rshiftRound64(int64(subSat32(tmp1, mul32FracQ(tmp2, rcQ31, 31)))*int64(rcMult2), uint(mult2Q))
			if t64 > int32Max || t64 < int32Min {
				return 0
			}
			A[n] = int32(t64)
			t64 = rshiftRound64(int64(subSat32(tmp2, mul32FracQ(tmp1, rcQ31, 31)))*int64(rcMult2), uint(mult2Q))
			if t64 > int32Max || t64 < int32Min {
				return 0
			}
			A[k-n-1] = int32(t64)
		}
	}
	if A[k] > aLimit || A[k] < -aLimit {
		return 0
	}
	rcQ31 := -(A[0] << (31 - qa24))
	rcMult1Q30 := int32(1<<30) - smmul(rcQ31, rcQ31)
	invGainQ30 = smmul(invGainQ30, rcMult1Q30) << 2
	if invGainQ30 < invGainMinQ30 {
		return 0
	}
	return invGainQ30
}

// lpcInversePredGain is silk_LPC_inverse_pred_gain_c.
func lpcInversePredGain(aQ12 []int16) int32 {
	var a [maxLPCOrder]int32
	dc := int32(0)
	for k, v := range aQ12 {
		dc += int32(v)
		a[k] = int32(v) << (qa24 - 12)
	}
	if dc >= 4096 {
		return 0
	}
	return lpcInversePredGainQA(a[:len(aQ12)])
}

// bwexpander is silk_bwexpander.
func bwexpander(ar []int16, chirpQ16 int32) {
	d := len(ar)
	chirpMinusOne := chirpQ16 - 65536
	for i := 0; i < d-1; i++ {
		ar[i] = int16(rshiftRound(chirpQ16*int32(ar[i]), 16))
		chirpQ16 += rshiftRound(chirpQ16*chirpMinusOne, 16)
	}
	ar[d-1] = int16(rshiftRound(chirpQ16*int32(ar[d-1]), 16))
}

// bwexpander32 is silk_bwexpander_32.
func bwexpander32(ar []int32, chirpQ16 int32) {
	d := len(ar)
	chirpMinusOne := chirpQ16 - 65536
	for i := 0; i < d-1; i++ {
		ar[i] = smulww(chirpQ16, ar[i])
		chirpQ16 += rshiftRound(chirpQ16*chirpMinusOne, 16)
	}
	ar[d-1] = smulww(chirpQ16, ar[d-1])
}

// decodePitch is silk_decode_pitch.
func decodePitch(lagIndex int16, contourIndex int8, pitchLags *[maxNbSubfr]int, fsKHz, nbSubfr int) {
	var cb []int8
	var cbkSize int
	if fsKHz == 8 {
		if nbSubfr == maxNbSubfr {
			cb, cbkSize = tCB_lags_stage2[:], 11
		} else {
			cb, cbkSize = tCB_lags_stage2_10_ms[:], 3
		}
	} else {
		if nbSubfr == maxNbSubfr {
			cb, cbkSize = tCB_lags_stage3[:], 34
		} else {
			cb, cbkSize = tCB_lags_stage3_10_ms[:], 12
		}
	}
	ci := int(contourIndex)
	if ci < 0 || ci >= cbkSize {
		ci = 0 // unreachable: the contour ICDF matches the codebook size
	}
	minLag := peMinLagMs * fsKHz
	maxLag := peMaxLagMs * fsKHz
	lag := minLag + int(lagIndex)
	for k := 0; k < nbSubfr; k++ {
		pitchLags[k] = limitInt(lag+int(cb[k*cbkSize+ci]), minLag, maxLag)
	}
}

// lpcAnalysisFilter is silk_LPC_analysis_filter: out[d:len] from in, out[:d] = 0.
func lpcAnalysisFilter(out []int16, in []int16, B []int16, length, d int) {
	for ix := d; ix < length; ix++ {
		ip := ix - 1
		acc := smulbb(int32(in[ip]), int32(B[0]))
		for j := 1; j < d; j++ {
			acc += int32(in[ip-j]) * int32(B[j])
		}
		acc = int32(in[ip+1])<<12 - acc
		out[ix] = int16(sat16(rshiftRound(acc, 12)))
	}
	clear(out[:d])
}

// decodeParameters is silk_decode_parameters.
func (s *chanState) decodeParameters(c *decCtrl, condCoding int) {
	var nlsfQ15, nlsf0Q15 [maxLPCOrder]int16
	gainsDequant(&c.gainsQ16, &s.indices.gainsIndices, &s.lastGainIndex, condCoding == codeConditionally, s.nbSubfr)

	nlsfDecode(nlsfQ15[:], &s.indices.nlsfIndices, s.nlsfCB)
	order := s.lpcOrder
	nlsf2a(c.predCoefQ12[1][:], nlsfQ15[:order], order)
	if s.firstFrameAfterReset {
		s.indices.nlsfInterpCoefQ2 = 4
	}
	if s.indices.nlsfInterpCoefQ2 < 4 {
		ic := int32(s.indices.nlsfInterpCoefQ2)
		for i := 0; i < order; i++ {
			nlsf0Q15[i] = int16(int32(s.prevNLSFQ15[i]) + (ic*(int32(nlsfQ15[i])-int32(s.prevNLSFQ15[i])))>>2)
		}
		nlsf2a(c.predCoefQ12[0][:], nlsf0Q15[:order], order)
	} else {
		copy(c.predCoefQ12[0][:order], c.predCoefQ12[1][:order])
	}
	copy(s.prevNLSFQ15[:order], nlsfQ15[:order])
	if s.lossCnt != 0 {
		bwexpander(c.predCoefQ12[0][:order], bweAfterLossQ16)
		bwexpander(c.predCoefQ12[1][:order], bweAfterLossQ16)
	}

	if s.indices.signalType == typeVoiced {
		decodePitch(s.indices.lagIndex, s.indices.contourIndex, &c.pitchL, s.fsKHz, s.nbSubfr)
		cbk := ltpVQPtrsQ7[s.indices.perIndex]
		for k := 0; k < s.nbSubfr; k++ {
			ix := int(s.indices.ltpIndex[k])
			for i := 0; i < ltpOrder; i++ {
				c.ltpCoefQ14[k*ltpOrder+i] = int16(int32(cbk[ix*ltpOrder+i]) << 7)
			}
		}
		c.ltpScaleQ14 = int32(tLTPScales_table_Q14[s.indices.ltpScaleIndex])
	} else {
		for i := 0; i < s.nbSubfr; i++ {
			c.pitchL[i] = 0
		}
		clear(c.ltpCoefQ14[:ltpOrder*s.nbSubfr])
		s.indices.perIndex = 0
		c.ltpScaleQ14 = 0
	}
}
