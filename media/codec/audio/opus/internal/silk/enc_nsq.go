// Noise shaping quantizer: a port of libopus silk/NSQ.c and NSQ.h (C
// versions).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

// nsqParams carries the per-frame quantizer inputs of silk_NSQ /
// silk_NSQ_del_dec.
type nsqParams struct {
	predCoefQ12      *[2][maxLPCOrder]int16
	ltpCoefQ14       *[ltpOrder * maxNbSubfr]int16
	arQ13            *[maxNbSubfr * maxShapeLPCOrder]int16
	harmShapeGainQ14 *[maxNbSubfr]int
	tiltQ14          *[maxNbSubfr]int
	lfShpQ14         *[maxNbSubfr]int32
	gainsQ16         *[maxNbSubfr]int32
	pitchL           *[maxNbSubfr]int
	lambdaQ10        int
	ltpScaleQ14      int
}

func paramsFromCtrl(c *encCtrl) nsqParams {
	return nsqParams{
		predCoefQ12: &c.predCoefQ12, ltpCoefQ14: &c.ltpCoefQ14, arQ13: &c.arQ13,
		harmShapeGainQ14: &c.harmShapeGainQ14, tiltQ14: &c.tiltQ14, lfShpQ14: &c.lfShpQ14,
		gainsQ16: &c.gainsQ16, pitchL: &c.pitchL, lambdaQ10: c.lambdaQ10, ltpScaleQ14: c.ltpScaleQ14,
	}
}

// nsqScratch holds the stack buffers of the quantizers.
type nsqScratch struct {
	sLTPQ15 [2 * maxFrameLength]int32
	sLTP    [2 * maxFrameLength]int16
	xScQ10  [maxSubFrameLength]int32
	delDec  [maxDelDecStates]nsqDelDecState
	sampSt  [maxDelDecStates][2]nsqSampleState
}

// shortPrediction is silk_noise_shape_quantizer_short_prediction_c; buf[p]
// is the newest sample.
func shortPrediction(buf []int32, p int, coef []int16, order int) int32 {
	out := int32(order >> 1)
	if order == 16 {
		b := buf[p-15 : p+1 : p+1]
		c := coef[:16:16]
		out = smlawb(out, b[15], int32(c[0]))
		out = smlawb(out, b[14], int32(c[1]))
		out = smlawb(out, b[13], int32(c[2]))
		out = smlawb(out, b[12], int32(c[3]))
		out = smlawb(out, b[11], int32(c[4]))
		out = smlawb(out, b[10], int32(c[5]))
		out = smlawb(out, b[9], int32(c[6]))
		out = smlawb(out, b[8], int32(c[7]))
		out = smlawb(out, b[7], int32(c[8]))
		out = smlawb(out, b[6], int32(c[9]))
		out = smlawb(out, b[5], int32(c[10]))
		out = smlawb(out, b[4], int32(c[11]))
		out = smlawb(out, b[3], int32(c[12]))
		out = smlawb(out, b[2], int32(c[13]))
		out = smlawb(out, b[1], int32(c[14]))
		out = smlawb(out, b[0], int32(c[15]))
		return out
	}
	b := buf[p-9 : p+1 : p+1]
	c := coef[:10:10]
	out = smlawb(out, b[9], int32(c[0]))
	out = smlawb(out, b[8], int32(c[1]))
	out = smlawb(out, b[7], int32(c[2]))
	out = smlawb(out, b[6], int32(c[3]))
	out = smlawb(out, b[5], int32(c[4]))
	out = smlawb(out, b[4], int32(c[5]))
	out = smlawb(out, b[3], int32(c[6]))
	out = smlawb(out, b[2], int32(c[7]))
	out = smlawb(out, b[1], int32(c[8]))
	out = smlawb(out, b[0], int32(c[9]))
	return out
}

// noiseShapeFeedbackLoop is silk_NSQ_noise_shape_feedback_loop_c.
func noiseShapeFeedbackLoop(data0 int32, data1 []int32, coef []int16, order int) int32 {
	tmp2 := data0
	tmp1 := data1[0]
	data1[0] = tmp2
	out := int32(order >> 1)
	out = smlawb(out, tmp2, int32(coef[0]))
	for j := 2; j < order; j += 2 {
		tmp2 = data1[j-1]
		data1[j-1] = tmp1
		out = smlawb(out, tmp1, int32(coef[j-1]))
		tmp1 = data1[j]
		data1[j] = tmp2
		out = smlawb(out, tmp2, int32(coef[j]))
	}
	data1[order-1] = tmp1
	out = smlawb(out, tmp1, int32(coef[order-1]))
	return out << 1
}

// smlawt is silk_SMLAWT.
func smlawt(a, b, c int32) int32 { return a + int32((int64(b)*int64(c>>16))>>16) }

// nsq is silk_NSQ_c.
func (e *encChan) nsq(sc *nsqScratch, NSQ *nsqState, idx *sideInfoIndices, x16 []int16, pulses []int8, p *nsqParams) {
	NSQ.randSeed = int32(idx.seed)
	lag := NSQ.lagPrev
	offsetQ10 := int(tQuantization_Offsets_Q10[int(idx.signalType>>1)*2+int(idx.quantOffsetType)])
	lsfInterp := 1
	if idx.nlsfInterpCoefQ2 == 4 {
		lsfInterp = 0
	}
	sLTPQ15 := sc.sLTPQ15[:e.ltpMemLength+e.frameLength]
	sLTP := sc.sLTP[:e.ltpMemLength+e.frameLength]
	xScQ10 := sc.xScQ10[:e.subfrLength]
	NSQ.sLTPShpBufIdx = e.ltpMemLength
	NSQ.sLTPBufIdx = e.ltpMemLength
	pxq := e.ltpMemLength
	xo := 0
	for k := 0; k < e.nbSubfr; k++ {
		aQ12 := p.predCoefQ12[(k>>1)|(1-lsfInterp)][:]
		bQ14 := p.ltpCoefQ14[k*ltpOrder : k*ltpOrder+ltpOrder]
		arShpQ13 := p.arQ13[k*maxShapeLPCOrder : (k+1)*maxShapeLPCOrder]
		harmShapeFIRPackedQ14 := int32(p.harmShapeGainQ14[k] >> 2)
		harmShapeFIRPackedQ14 |= int32(p.harmShapeGainQ14[k]>>1) << 16
		NSQ.rewhiteFlag = 0
		if idx.signalType == typeVoiced {
			lag = p.pitchL[k]
			if k&(3-lsfInterp<<1) == 0 {
				startIdx := e.ltpMemLength - lag - e.predictLPCOrder - ltpOrder/2
				if startIdx <= 0 {
					startIdx = 1 // unreachable for valid lags (celt_assert in C)
				}
				lpcAnalysisFilterEnc(sLTP[startIdx:], NSQ.xq[startIdx+k*e.subfrLength:], aQ12,
					e.ltpMemLength-startIdx, e.predictLPCOrder)
				NSQ.rewhiteFlag = 1
				NSQ.sLTPBufIdx = e.ltpMemLength
			}
		}
		e.nsqScaleStates(NSQ, x16[xo:], xScQ10, sLTP, sLTPQ15, k, p.ltpScaleQ14, p.gainsQ16, p.pitchL, int(idx.signalType))
		e.noiseShapeQuantizer(NSQ, int(idx.signalType), xScQ10, pulses[xo:], NSQ.xq[pxq:], sLTPQ15, aQ12, bQ14,
			arShpQ13, lag, harmShapeFIRPackedQ14, p.tiltQ14[k], p.lfShpQ14[k], p.gainsQ16[k], p.lambdaQ10,
			offsetQ10, e.subfrLength, e.shapingLPCOrder, e.predictLPCOrder)
		xo += e.subfrLength
		pxq += e.subfrLength
	}
	NSQ.lagPrev = p.pitchL[e.nbSubfr-1]
	copy(NSQ.xq[:e.ltpMemLength], NSQ.xq[e.frameLength:e.frameLength+e.ltpMemLength])
	copy(NSQ.sLTPShpQ14[:e.ltpMemLength], NSQ.sLTPShpQ14[e.frameLength:e.frameLength+e.ltpMemLength])
}

// noiseShapeQuantizer is silk_noise_shape_quantizer.
func (e *encChan) noiseShapeQuantizer(NSQ *nsqState, signalType int, xScQ10 []int32, pulses []int8, xq []int16,
	sLTPQ15 []int32, aQ12, bQ14, arShpQ13 []int16, lag int, harmShapeFIRPackedQ14 int32, tiltQ14 int,
	lfShpQ14 int32, gainQ16 int32, lambdaQ10, offsetQ10, length, shapingLPCOrder, predictLPCOrder int) {
	shpLag := NSQ.sLTPShpBufIdx - lag + harmShapeFIRTaps/2
	predLag := NSQ.sLTPBufIdx - lag + ltpOrder/2
	gainQ10 := gainQ16 >> 6
	psLPC := nsqLPCBufLength - 1
	off := int32(offsetQ10)
	lam := int32(lambdaQ10)
	for i := 0; i < length; i++ {
		NSQ.randSeed = silkRand(NSQ.randSeed)
		lpcPredQ10 := shortPrediction(NSQ.sLPCQ14[:], psLPC, aQ12, predictLPCOrder)
		var ltpPredQ13 int32
		if signalType == typeVoiced {
			ltpPredQ13 = 2
			ltpPredQ13 = smlawb(ltpPredQ13, sLTPQ15[predLag], int32(bQ14[0]))
			ltpPredQ13 = smlawb(ltpPredQ13, sLTPQ15[predLag-1], int32(bQ14[1]))
			ltpPredQ13 = smlawb(ltpPredQ13, sLTPQ15[predLag-2], int32(bQ14[2]))
			ltpPredQ13 = smlawb(ltpPredQ13, sLTPQ15[predLag-3], int32(bQ14[3]))
			ltpPredQ13 = smlawb(ltpPredQ13, sLTPQ15[predLag-4], int32(bQ14[4]))
			predLag++
		}
		nARQ12 := noiseShapeFeedbackLoop(NSQ.sDiffShpQ14, NSQ.sAR2Q14[:], arShpQ13, shapingLPCOrder)
		nARQ12 = smlawb(nARQ12, NSQ.sLFARShpQ14, int32(tiltQ14))
		nLFQ12 := smulwb(NSQ.sLTPShpQ14[NSQ.sLTPShpBufIdx-1], lfShpQ14)
		nLFQ12 = smlawt(nLFQ12, NSQ.sLFARShpQ14, lfShpQ14)
		tmp1 := lpcPredQ10<<2 - nARQ12
		tmp1 = tmp1 - nLFQ12
		if lag > 0 {
			nLTPQ13 := smulwb(addSat32(NSQ.sLTPShpQ14[shpLag], NSQ.sLTPShpQ14[shpLag-2]), harmShapeFIRPackedQ14)
			nLTPQ13 = smlawt(nLTPQ13, NSQ.sLTPShpQ14[shpLag-1], harmShapeFIRPackedQ14)
			nLTPQ13 <<= 1
			shpLag++
			tmp2 := ltpPredQ13 - nLTPQ13
			tmp1 = tmp2 + tmp1<<1
			tmp1 = rshiftRound(tmp1, 3)
		} else {
			tmp1 = rshiftRound(tmp1, 2)
		}
		rQ10 := xScQ10[i] - tmp1
		if NSQ.randSeed < 0 {
			rQ10 = -rQ10
		}
		rQ10 = limit32(rQ10, -(31 << 10), 30<<10)
		q1Q10 := rQ10 - off
		q1Q0 := q1Q10 >> 10
		if lambdaQ10 > 2048 {
			rdoOffset := int32(lambdaQ10/2 - 512)
			if q1Q10 > rdoOffset {
				q1Q0 = (q1Q10 - rdoOffset) >> 10
			} else if q1Q10 < -rdoOffset {
				q1Q0 = (q1Q10 + rdoOffset) >> 10
			} else if q1Q10 < 0 {
				q1Q0 = -1
			} else {
				q1Q0 = 0
			}
		}
		var q2Q10, rd1Q20, rd2Q20 int32
		if q1Q0 > 0 {
			q1Q10 = q1Q0<<10 - quantLevelAdjustQ10
			q1Q10 = q1Q10 + off
			q2Q10 = q1Q10 + 1024
			rd1Q20 = smulbb(q1Q10, lam)
			rd2Q20 = smulbb(q2Q10, lam)
		} else if q1Q0 == 0 {
			q1Q10 = off
			q2Q10 = q1Q10 + 1024 - quantLevelAdjustQ10
			rd1Q20 = smulbb(q1Q10, lam)
			rd2Q20 = smulbb(q2Q10, lam)
		} else if q1Q0 == -1 {
			q2Q10 = off
			q1Q10 = q2Q10 - (1024 - quantLevelAdjustQ10)
			rd1Q20 = smulbb(-q1Q10, lam)
			rd2Q20 = smulbb(q2Q10, lam)
		} else {
			q1Q10 = q1Q0<<10 + quantLevelAdjustQ10
			q1Q10 = q1Q10 + off
			q2Q10 = q1Q10 + 1024
			rd1Q20 = smulbb(-q1Q10, lam)
			rd2Q20 = smulbb(-q2Q10, lam)
		}
		rrQ10 := rQ10 - q1Q10
		rd1Q20 = smlabb(rd1Q20, rrQ10, rrQ10)
		rrQ10 = rQ10 - q2Q10
		rd2Q20 = smlabb(rd2Q20, rrQ10, rrQ10)
		if rd2Q20 < rd1Q20 {
			q1Q10 = q2Q10
		}
		pulses[i] = int8(rshiftRound(q1Q10, 10))
		excQ14 := q1Q10 << 4
		if NSQ.randSeed < 0 {
			excQ14 = -excQ14
		}
		lpcExcQ14 := excQ14 + ltpPredQ13<<1
		xqQ14 := lpcExcQ14 + lpcPredQ10<<4
		xq[i] = int16(sat16(rshiftRound(smulww(xqQ14, gainQ10), 8)))
		psLPC++
		NSQ.sLPCQ14[psLPC] = xqQ14
		NSQ.sDiffShpQ14 = xqQ14 - xScQ10[i]<<4
		sLFARShpQ14 := NSQ.sDiffShpQ14 - nARQ12<<2
		NSQ.sLFARShpQ14 = sLFARShpQ14
		NSQ.sLTPShpQ14[NSQ.sLTPShpBufIdx] = sLFARShpQ14 - nLFQ12<<2
		sLTPQ15[NSQ.sLTPBufIdx] = lpcExcQ14 << 1
		NSQ.sLTPShpBufIdx++
		NSQ.sLTPBufIdx++
		NSQ.randSeed += int32(pulses[i])
	}
	copy(NSQ.sLPCQ14[:nsqLPCBufLength], NSQ.sLPCQ14[length:length+nsqLPCBufLength])
}

// nsqScaleStates is silk_nsq_scale_states.
func (e *encChan) nsqScaleStates(NSQ *nsqState, x16 []int16, xScQ10 []int32, sLTP []int16, sLTPQ15 []int32,
	subfr, ltpScaleQ14 int, gainsQ16 *[maxNbSubfr]int32, pitchL *[maxNbSubfr]int, signalType int) {
	lag := pitchL[subfr]
	invGainQ31 := inverse32varQ(max(gainsQ16[subfr], 1), 47)
	invGainQ26 := rshiftRound(invGainQ31, 5)
	for i := 0; i < e.subfrLength; i++ {
		xScQ10[i] = smulww(int32(x16[i]), invGainQ26)
	}
	if NSQ.rewhiteFlag != 0 {
		if subfr == 0 {
			invGainQ31 = smulwb(invGainQ31, int32(ltpScaleQ14)) << 2
		}
		for i := NSQ.sLTPBufIdx - lag - ltpOrder/2; i < NSQ.sLTPBufIdx; i++ {
			sLTPQ15[i] = smulwb(invGainQ31, int32(sLTP[i]))
		}
	}
	if gainsQ16[subfr] != NSQ.prevGainQ16 {
		gainAdjQ16 := div32varQ(NSQ.prevGainQ16, gainsQ16[subfr], 16)
		for i := NSQ.sLTPShpBufIdx - e.ltpMemLength; i < NSQ.sLTPShpBufIdx; i++ {
			NSQ.sLTPShpQ14[i] = smulww(gainAdjQ16, NSQ.sLTPShpQ14[i])
		}
		if signalType == typeVoiced && NSQ.rewhiteFlag == 0 {
			for i := NSQ.sLTPBufIdx - lag - ltpOrder/2; i < NSQ.sLTPBufIdx; i++ {
				sLTPQ15[i] = smulww(gainAdjQ16, sLTPQ15[i])
			}
		}
		NSQ.sLFARShpQ14 = smulww(gainAdjQ16, NSQ.sLFARShpQ14)
		NSQ.sDiffShpQ14 = smulww(gainAdjQ16, NSQ.sDiffShpQ14)
		for i := 0; i < nsqLPCBufLength; i++ {
			NSQ.sLPCQ14[i] = smulww(gainAdjQ16, NSQ.sLPCQ14[i])
		}
		for i := 0; i < maxShapeLPCOrder; i++ {
			NSQ.sAR2Q14[i] = smulww(gainAdjQ16, NSQ.sAR2Q14[i])
		}
		NSQ.prevGainQ16 = gainsQ16[subfr]
	}
}
