// Noise shaping quantizer with delayed decision: a port of libopus
// silk/NSQ_del_dec.c (C version).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

// nsqDelDecState is NSQ_del_dec_struct.
type nsqDelDecState struct {
	sLPCQ14   [maxSubFrameLength + nsqLPCBufLength]int32
	randState [decisionDelay]int32
	qQ10      [decisionDelay]int32
	xqQ14     [decisionDelay]int32
	predQ15   [decisionDelay]int32
	shapeQ14  [decisionDelay]int32
	sAR2Q14   [maxShapeLPCOrder]int32
	lfARQ14   int32
	diffQ14   int32
	seed      int32
	seedInit  int32
	rdQ10     int32
}

// copyFrom is the memcpy of NSQ_del_dec_struct starting at int32 offset i
// (i < len(sLPCQ14)).
func (d *nsqDelDecState) copyFrom(s *nsqDelDecState, i int) {
	copy(d.sLPCQ14[i:], s.sLPCQ14[i:])
	d.randState = s.randState
	d.qQ10 = s.qQ10
	d.xqQ14 = s.xqQ14
	d.predQ15 = s.predQ15
	d.shapeQ14 = s.shapeQ14
	d.sAR2Q14 = s.sAR2Q14
	d.lfARQ14 = s.lfARQ14
	d.diffQ14 = s.diffQ14
	d.seed = s.seed
	d.seedInit = s.seedInit
	d.rdQ10 = s.rdQ10
}

// nsqSampleState is NSQ_sample_struct.
type nsqSampleState struct {
	qQ10       int32
	rdQ10      int32
	xqQ14      int32
	lfARQ14    int32
	diffQ14    int32
	sLTPShpQ14 int32
	lpcExcQ14  int32
}

// nsqDelDec is silk_NSQ_del_dec_c.
func (e *encChan) nsqDelDec(sc *nsqScratch, NSQ *nsqState, idx *sideInfoIndices, x16 []int16, pulses []int8, p *nsqParams) {
	lag := NSQ.lagPrev
	nStates := e.nStatesDelayedDecision
	delDec := sc.delDec[:nStates]
	for k := range delDec {
		dd := &delDec[k]
		*dd = nsqDelDecState{}
		dd.seed = int32((k + int(idx.seed)) & 3)
		dd.seedInit = dd.seed
		dd.rdQ10 = 0
		dd.lfARQ14 = NSQ.sLFARShpQ14
		dd.diffQ14 = NSQ.sDiffShpQ14
		dd.shapeQ14[0] = NSQ.sLTPShpQ14[e.ltpMemLength-1]
		copy(dd.sLPCQ14[:nsqLPCBufLength], NSQ.sLPCQ14[:nsqLPCBufLength])
		dd.sAR2Q14 = NSQ.sAR2Q14
	}
	offsetQ10 := int(tQuantization_Offsets_Q10[int(idx.signalType>>1)*2+int(idx.quantOffsetType)])
	smplBufIdx := 0
	decDelay := min(decisionDelay, e.subfrLength)
	if idx.signalType == typeVoiced {
		for k := 0; k < e.nbSubfr; k++ {
			decDelay = min(decDelay, p.pitchL[k]-ltpOrder/2-1)
		}
	} else if lag > 0 {
		decDelay = min(decDelay, lag-ltpOrder/2-1)
	}
	if decDelay < 0 {
		decDelay = 0 // lags are >= 2 ms, so unreachable for valid input
	}
	lsfInterp := 1
	if idx.nlsfInterpCoefQ2 == 4 {
		lsfInterp = 0
	}
	sLTPQ15 := sc.sLTPQ15[:e.ltpMemLength+e.frameLength]
	sLTP := sc.sLTP[:e.ltpMemLength+e.frameLength]
	xScQ10 := sc.xScQ10[:e.subfrLength]
	var delayedGainQ10 [decisionDelay]int32
	pxq := e.ltpMemLength
	NSQ.sLTPShpBufIdx = e.ltpMemLength
	NSQ.sLTPBufIdx = e.ltpMemLength
	subfr := 0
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
				if k == 2 {
					rdMin := delDec[0].rdQ10
					winner := 0
					for i := 1; i < nStates; i++ {
						if delDec[i].rdQ10 < rdMin {
							rdMin = delDec[i].rdQ10
							winner = i
						}
					}
					for i := 0; i < nStates; i++ {
						if i != winner {
							delDec[i].rdQ10 += int32Max >> 4
						}
					}
					dd := &delDec[winner]
					last := smplBufIdx + decDelay
					for i := 0; i < decDelay; i++ {
						last = (last - 1) % decisionDelay
						if last < 0 {
							last += decisionDelay
						}
						pulses[xo+i-decDelay] = int8(rshiftRound(dd.qQ10[last], 10))
						NSQ.xq[pxq+i-decDelay] = int16(sat16(rshiftRound(smulww(dd.xqQ14[last], p.gainsQ16[1]), 14)))
						NSQ.sLTPShpQ14[NSQ.sLTPShpBufIdx-decDelay+i] = dd.shapeQ14[last]
					}
					subfr = 0
				}
				startIdx := e.ltpMemLength - lag - e.predictLPCOrder - ltpOrder/2
				if startIdx <= 0 {
					startIdx = 1
				}
				lpcAnalysisFilterEnc(sLTP[startIdx:], NSQ.xq[startIdx+k*e.subfrLength:], aQ12,
					e.ltpMemLength-startIdx, e.predictLPCOrder)
				NSQ.sLTPBufIdx = e.ltpMemLength
				NSQ.rewhiteFlag = 1
			}
		}
		e.nsqDelDecScaleStates(NSQ, delDec, x16[xo:], xScQ10, sLTP, sLTPQ15, k, p.ltpScaleQ14, p.gainsQ16,
			p.pitchL, int(idx.signalType), decDelay)
		e.noiseShapeQuantizerDelDec(sc, NSQ, delDec, int(idx.signalType), xScQ10, pulses, xo, pxq, sLTPQ15,
			&delayedGainQ10, aQ12, bQ14, arShpQ13, lag, harmShapeFIRPackedQ14, p.tiltQ14[k], p.lfShpQ14[k],
			p.gainsQ16[k], p.lambdaQ10, offsetQ10, e.subfrLength, subfr, e.shapingLPCOrder, e.predictLPCOrder,
			e.warpingQ16, &smplBufIdx, decDelay)
		subfr++
		xo += e.subfrLength
		pxq += e.subfrLength
	}
	rdMin := delDec[0].rdQ10
	winner := 0
	for k := 1; k < nStates; k++ {
		if delDec[k].rdQ10 < rdMin {
			rdMin = delDec[k].rdQ10
			winner = k
		}
	}
	dd := &delDec[winner]
	idx.seed = int8(dd.seedInit)
	last := smplBufIdx + decDelay
	gainQ10 := p.gainsQ16[e.nbSubfr-1] >> 6
	for i := 0; i < decDelay; i++ {
		last = (last - 1) % decisionDelay
		if last < 0 {
			last += decisionDelay
		}
		pulses[xo+i-decDelay] = int8(rshiftRound(dd.qQ10[last], 10))
		NSQ.xq[pxq+i-decDelay] = int16(sat16(rshiftRound(smulww(dd.xqQ14[last], gainQ10), 8)))
		NSQ.sLTPShpQ14[NSQ.sLTPShpBufIdx-decDelay+i] = dd.shapeQ14[last]
	}
	copy(NSQ.sLPCQ14[:nsqLPCBufLength], dd.sLPCQ14[e.subfrLength:e.subfrLength+nsqLPCBufLength])
	NSQ.sAR2Q14 = dd.sAR2Q14
	NSQ.sLFARShpQ14 = dd.lfARQ14
	NSQ.sDiffShpQ14 = dd.diffQ14
	NSQ.lagPrev = p.pitchL[e.nbSubfr-1]
	copy(NSQ.xq[:e.ltpMemLength], NSQ.xq[e.frameLength:e.frameLength+e.ltpMemLength])
	copy(NSQ.sLTPShpQ14[:e.ltpMemLength], NSQ.sLTPShpQ14[e.frameLength:e.frameLength+e.ltpMemLength])
}

// noiseShapeQuantizerDelDec is silk_noise_shape_quantizer_del_dec. pulses
// and NSQ.xq are addressed with the subframe offsets po and xqo (outputs
// may land up to decDelay samples before them).
func (e *encChan) noiseShapeQuantizerDelDec(sc *nsqScratch, NSQ *nsqState, delDec []nsqDelDecState, signalType int,
	xQ10 []int32, pulses []int8, po, xqo int, sLTPQ15 []int32, delayedGainQ10 *[decisionDelay]int32,
	aQ12, bQ14, arShpQ13 []int16, lag int, harmShapeFIRPackedQ14 int32, tiltQ14 int, lfShpQ14 int32,
	gainQ16 int32, lambdaQ10, offsetQ10, length, subfr, shapingLPCOrder, predictLPCOrder, warpingQ16 int,
	smplBufIdx *int, decDelay int) {
	nStates := len(delDec)
	ss := sc.sampSt[:nStates]
	shpLag := NSQ.sLTPShpBufIdx - lag + harmShapeFIRTaps/2
	predLag := NSQ.sLTPBufIdx - lag + ltpOrder/2
	gainQ10 := gainQ16 >> 6
	off := int32(offsetQ10)
	lam := int32(lambdaQ10)
	warp := int32(warpingQ16)
	for i := 0; i < length; i++ {
		var ltpPredQ14 int32
		if signalType == typeVoiced {
			ltpPredQ14 = 2
			ltpPredQ14 = smlawb(ltpPredQ14, sLTPQ15[predLag], int32(bQ14[0]))
			ltpPredQ14 = smlawb(ltpPredQ14, sLTPQ15[predLag-1], int32(bQ14[1]))
			ltpPredQ14 = smlawb(ltpPredQ14, sLTPQ15[predLag-2], int32(bQ14[2]))
			ltpPredQ14 = smlawb(ltpPredQ14, sLTPQ15[predLag-3], int32(bQ14[3]))
			ltpPredQ14 = smlawb(ltpPredQ14, sLTPQ15[predLag-4], int32(bQ14[4]))
			ltpPredQ14 <<= 1
			predLag++
		}
		var nLTPQ14 int32
		if lag > 0 {
			nLTPQ14 = smulwb(addSat32(NSQ.sLTPShpQ14[shpLag], NSQ.sLTPShpQ14[shpLag-2]), harmShapeFIRPackedQ14)
			nLTPQ14 = smlawt(nLTPQ14, NSQ.sLTPShpQ14[shpLag-1], harmShapeFIRPackedQ14)
			nLTPQ14 = ltpPredQ14 - nLTPQ14<<2
			shpLag++
		}
		for k := 0; k < nStates; k++ {
			dd := &delDec[k]
			psSS := &ss[k]
			dd.seed = silkRand(dd.seed)
			lpcPredQ14 := shortPrediction(dd.sLPCQ14[:], nsqLPCBufLength-1+i, aQ12, predictLPCOrder)
			lpcPredQ14 <<= 4
			sar := dd.sAR2Q14[:shapingLPCOrder:shapingLPCOrder]
			arc := arShpQ13[:len(sar):len(sar)]
			tmp2 := smlawb(dd.diffQ14, sar[0], warp)
			tmp1 := smlawb(sar[0], sar[1]-tmp2, warp)
			sar[0] = tmp2
			nARQ14 := int32(shapingLPCOrder >> 1)
			nARQ14 = smlawb(nARQ14, tmp2, int32(arc[0]))
			for j := 2; j+1 < len(sar); j += 2 {
				tmp2 = smlawb(sar[j-1], sar[j]-tmp1, warp)
				sar[j-1] = tmp1
				nARQ14 = smlawb(nARQ14, tmp1, int32(arc[j-1]))
				tmp1 = smlawb(sar[j], sar[j+1]-tmp2, warp)
				sar[j] = tmp2
				nARQ14 = smlawb(nARQ14, tmp2, int32(arc[j]))
			}
			sar[len(sar)-1] = tmp1
			nARQ14 = smlawb(nARQ14, tmp1, int32(arc[len(arc)-1]))
			nARQ14 <<= 1
			nARQ14 = smlawb(nARQ14, dd.lfARQ14, int32(tiltQ14))
			nARQ14 <<= 2
			nLFQ14 := smulwb(dd.shapeQ14[*smplBufIdx], lfShpQ14)
			nLFQ14 = smlawt(nLFQ14, dd.lfARQ14, lfShpQ14)
			nLFQ14 <<= 2
			tmp1 = addSat32(nARQ14, nLFQ14)
			tmp2 = nLTPQ14 + lpcPredQ14
			tmp1 = subSat32(tmp2, tmp1)
			tmp1 = rshiftRound(tmp1, 4)
			rQ10 := xQ10[i] - tmp1
			if dd.seed < 0 {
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
			var q2Q10, rd1Q10, rd2Q10 int32
			if q1Q0 > 0 {
				q1Q10 = q1Q0<<10 - quantLevelAdjustQ10
				q1Q10 = q1Q10 + off
				q2Q10 = q1Q10 + 1024
				rd1Q10 = smulbb(q1Q10, lam)
				rd2Q10 = smulbb(q2Q10, lam)
			} else if q1Q0 == 0 {
				q1Q10 = off
				q2Q10 = q1Q10 + 1024 - quantLevelAdjustQ10
				rd1Q10 = smulbb(q1Q10, lam)
				rd2Q10 = smulbb(q2Q10, lam)
			} else if q1Q0 == -1 {
				q2Q10 = off
				q1Q10 = q2Q10 - (1024 - quantLevelAdjustQ10)
				rd1Q10 = smulbb(-q1Q10, lam)
				rd2Q10 = smulbb(q2Q10, lam)
			} else {
				q1Q10 = q1Q0<<10 + quantLevelAdjustQ10
				q1Q10 = q1Q10 + off
				q2Q10 = q1Q10 + 1024
				rd1Q10 = smulbb(-q1Q10, lam)
				rd2Q10 = smulbb(-q2Q10, lam)
			}
			rrQ10 := rQ10 - q1Q10
			rd1Q10 = smlabb(rd1Q10, rrQ10, rrQ10) >> 10
			rrQ10 = rQ10 - q2Q10
			rd2Q10 = smlabb(rd2Q10, rrQ10, rrQ10) >> 10
			if rd1Q10 < rd2Q10 {
				psSS[0].rdQ10 = dd.rdQ10 + rd1Q10
				psSS[1].rdQ10 = dd.rdQ10 + rd2Q10
				psSS[0].qQ10 = q1Q10
				psSS[1].qQ10 = q2Q10
			} else {
				psSS[0].rdQ10 = dd.rdQ10 + rd2Q10
				psSS[1].rdQ10 = dd.rdQ10 + rd1Q10
				psSS[0].qQ10 = q2Q10
				psSS[1].qQ10 = q1Q10
			}
			for s := 0; s < 2; s++ {
				excQ14 := psSS[s].qQ10 << 4
				if dd.seed < 0 {
					excQ14 = -excQ14
				}
				lpcExcQ14 := excQ14 + ltpPredQ14
				xqQ14 := lpcExcQ14 + lpcPredQ14
				psSS[s].diffQ14 = xqQ14 - xQ10[i]<<4
				sLFARShpQ14 := psSS[s].diffQ14 - nARQ14
				psSS[s].sLTPShpQ14 = subSat32(sLFARShpQ14, nLFQ14)
				psSS[s].lfARQ14 = sLFARShpQ14
				psSS[s].lpcExcQ14 = lpcExcQ14
				psSS[s].xqQ14 = xqQ14
			}
		}
		*smplBufIdx--
		if *smplBufIdx < 0 {
			*smplBufIdx += decisionDelay
		}
		last := *smplBufIdx + decDelay
		if last >= decisionDelay {
			last -= decisionDelay
		}
		rdMin := ss[0][0].rdQ10
		winner := 0
		for k := 1; k < nStates; k++ {
			if ss[k][0].rdQ10 < rdMin {
				rdMin = ss[k][0].rdQ10
				winner = k
			}
		}
		winnerRand := delDec[winner].randState[last]
		for k := 0; k < nStates; k++ {
			if delDec[k].randState[last] != winnerRand {
				ss[k][0].rdQ10 = ss[k][0].rdQ10 + int32Max>>4
				ss[k][1].rdQ10 = ss[k][1].rdQ10 + int32Max>>4
			}
		}
		rdMax := ss[0][0].rdQ10
		rdMin = ss[0][1].rdQ10
		rdMaxInd, rdMinInd := 0, 0
		for k := 1; k < nStates; k++ {
			if ss[k][0].rdQ10 > rdMax {
				rdMax = ss[k][0].rdQ10
				rdMaxInd = k
			}
			if ss[k][1].rdQ10 < rdMin {
				rdMin = ss[k][1].rdQ10
				rdMinInd = k
			}
		}
		if rdMin < rdMax {
			delDec[rdMaxInd].copyFrom(&delDec[rdMinInd], i)
			ss[rdMaxInd][0] = ss[rdMinInd][1]
		}
		dd := &delDec[winner]
		if subfr > 0 || i >= decDelay {
			pulses[po+i-decDelay] = int8(rshiftRound(dd.qQ10[last], 10))
			NSQ.xq[xqo+i-decDelay] = int16(sat16(rshiftRound(smulww(dd.xqQ14[last], delayedGainQ10[last]), 8)))
			NSQ.sLTPShpQ14[NSQ.sLTPShpBufIdx-decDelay] = dd.shapeQ14[last]
			sLTPQ15[NSQ.sLTPBufIdx-decDelay] = dd.predQ15[last]
		}
		NSQ.sLTPShpBufIdx++
		NSQ.sLTPBufIdx++
		for k := 0; k < nStates; k++ {
			dd := &delDec[k]
			psSS := &ss[k][0]
			dd.lfARQ14 = psSS.lfARQ14
			dd.diffQ14 = psSS.diffQ14
			dd.sLPCQ14[nsqLPCBufLength+i] = psSS.xqQ14
			dd.xqQ14[*smplBufIdx] = psSS.xqQ14
			dd.qQ10[*smplBufIdx] = psSS.qQ10
			dd.predQ15[*smplBufIdx] = psSS.lpcExcQ14 << 1
			dd.shapeQ14[*smplBufIdx] = psSS.sLTPShpQ14
			dd.seed = dd.seed + rshiftRound(psSS.qQ10, 10)
			dd.randState[*smplBufIdx] = dd.seed
			dd.rdQ10 = psSS.rdQ10
		}
		delayedGainQ10[*smplBufIdx] = gainQ10
	}
	for k := 0; k < nStates; k++ {
		dd := &delDec[k]
		copy(dd.sLPCQ14[:nsqLPCBufLength], dd.sLPCQ14[length:length+nsqLPCBufLength])
	}
}

// nsqDelDecScaleStates is silk_nsq_del_dec_scale_states.
func (e *encChan) nsqDelDecScaleStates(NSQ *nsqState, delDec []nsqDelDecState, x16 []int16, xScQ10 []int32,
	sLTP []int16, sLTPQ15 []int32, subfr, ltpScaleQ14 int, gainsQ16 *[maxNbSubfr]int32, pitchL *[maxNbSubfr]int,
	signalType, decDelay int) {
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
			for i := NSQ.sLTPBufIdx - lag - ltpOrder/2; i < NSQ.sLTPBufIdx-decDelay; i++ {
				sLTPQ15[i] = smulww(gainAdjQ16, sLTPQ15[i])
			}
		}
		for k := range delDec {
			dd := &delDec[k]
			dd.lfARQ14 = smulww(gainAdjQ16, dd.lfARQ14)
			dd.diffQ14 = smulww(gainAdjQ16, dd.diffQ14)
			for i := 0; i < nsqLPCBufLength; i++ {
				dd.sLPCQ14[i] = smulww(gainAdjQ16, dd.sLPCQ14[i])
			}
			for i := 0; i < maxShapeLPCOrder; i++ {
				dd.sAR2Q14[i] = smulww(gainAdjQ16, dd.sAR2Q14[i])
			}
			for i := 0; i < decisionDelay; i++ {
				dd.predQ15[i] = smulww(gainAdjQ16, dd.predQ15[i])
				dd.shapeQ14[i] = smulww(gainAdjQ16, dd.shapeQ14[i])
			}
		}
		NSQ.prevGainQ16 = gainsQ16[subfr]
	}
}
