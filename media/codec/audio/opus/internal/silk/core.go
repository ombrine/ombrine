// Frame synthesis: ports of libopus silk/decode_core.c and decode_frame.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "browser/media/codec/audio/opus/internal/ec"

// scratch holds per-call buffers shared by the channel decoders (they run
// sequentially), so decoding allocates nothing.
type scratch struct {
	pulses  [maxFrameLength]int16
	sLTP    [maxLtpMemLength]int16
	sLTPQ15 [maxLtpMemLength + maxFrameLength + 8]int32
	resQ14  [maxSubFrameLength]int32
	sLPCQ14 [maxSubFrameLength + maxLPCOrder]int32
	cngSig  [maxFrameLength + maxLPCOrder]int32
	excBuf  [2 * maxSubFrameLength]int16
}

// lpcSynth runs the short-term prediction of one block: sLPC[maxLPCOrder+i]
// = res[i] + prediction, and writes the gain-scaled output.
func lpcPred(sLPC []int32, i int, a *[maxLPCOrder]int16, order int) int32 {
	p := int32(order >> 1)
	b := maxLPCOrder + i
	for j := 0; j < order; j++ {
		p = smlawb(p, sLPC[b-j-1], int32(a[j]))
	}
	return p
}

// decodeCore is silk_decode_core.
func (s *chanState) decodeCore(c *decCtrl, xq []int16, pulses []int16, sc *scratch) {
	sLTP := sc.sLTP[:]
	sLTPQ15 := sc.sLTPQ15[:]
	resQ14 := sc.resQ14[:]
	sLPCQ14 := sc.sLPCQ14[:]
	var aTmp [maxLPCOrder]int16

	offsetQ10 := int32(tQuantization_Offsets_Q10[int(s.indices.signalType>>1)*2+int(s.indices.quantOffsetType)])
	nlsfInterpFlag := s.indices.nlsfInterpCoefQ2 < 1<<2

	// Excitation.
	randSeed := int32(s.indices.seed)
	for i := 0; i < s.frameLength; i++ {
		randSeed = silkRand(randSeed)
		e := int32(pulses[i]) << 14
		if e > 0 {
			e -= quantLevelAdjustQ10 << 4
		} else if e < 0 {
			e += quantLevelAdjustQ10 << 4
		}
		e += offsetQ10 << 4
		if randSeed < 0 {
			e = -e
		}
		s.excQ14[i] = e
		randSeed += int32(pulses[i])
	}

	copy(sLPCQ14[:maxLPCOrder], s.sLPCQ14Buf[:])
	pexc := 0
	pxq := 0
	sLTPBufIdx := s.ltpMemLength
	order := s.lpcOrder
	lag := 0
	for k := 0; k < s.nbSubfr; k++ {
		copy(aTmp[:order], c.predCoefQ12[k>>1][:order])
		B := c.ltpCoefQ14[k*ltpOrder : k*ltpOrder+ltpOrder]
		signalType := int(s.indices.signalType)
		gainQ10 := c.gainsQ16[k] >> 6
		invGainQ31 := inverse32varQ(c.gainsQ16[k], 47)

		var gainAdjQ16 int32
		if c.gainsQ16[k] != s.prevGainQ16 {
			gainAdjQ16 = div32varQ(s.prevGainQ16, c.gainsQ16[k], 16)
			for i := 0; i < maxLPCOrder; i++ {
				sLPCQ14[i] = smulww(gainAdjQ16, sLPCQ14[i])
			}
		} else {
			gainAdjQ16 = 1 << 16
		}
		s.prevGainQ16 = c.gainsQ16[k]

		if s.lossCnt != 0 && s.prevSignalType == typeVoiced && int(s.indices.signalType) != typeVoiced && k < maxNbSubfr/2 {
			clear(B)
			B[ltpOrder/2] = 4096 // SILK_FIX_CONST(0.25, 14)
			signalType = typeVoiced
			c.pitchL[k] = s.lagPrev
		}

		if signalType == typeVoiced {
			lag = c.pitchL[k]
			if lag < 0 || lag > peMaxLagMs*s.fsKHz {
				lag = limitInt(lag, 0, peMaxLagMs*s.fsKHz) // unreachable for valid state
			}
			if k == 0 || (k == 2 && nlsfInterpFlag) {
				startIdx := s.ltpMemLength - lag - order - ltpOrder/2
				if k == 2 {
					copy(s.outBuf[s.ltpMemLength:], xq[:2*s.subfrLength])
				}
				lpcAnalysisFilter(sLTP[startIdx:], s.outBuf[startIdx+k*s.subfrLength:], c.predCoefQ12[k>>1][:], s.ltpMemLength-startIdx, order)
				if k == 0 {
					invGainQ31 = smulwb(invGainQ31, c.ltpScaleQ14) << 2
				}
				for i := 0; i < lag+ltpOrder/2; i++ {
					sLTPQ15[sLTPBufIdx-i-1] = smulwb(invGainQ31, int32(sLTP[s.ltpMemLength-i-1]))
				}
			} else if gainAdjQ16 != 1<<16 {
				for i := 0; i < lag+ltpOrder/2; i++ {
					sLTPQ15[sLTPBufIdx-i-1] = smulww(gainAdjQ16, sLTPQ15[sLTPBufIdx-i-1])
				}
			}
		}

		var pres []int32
		if signalType == typeVoiced {
			p := sLTPBufIdx - lag + ltpOrder/2
			b0, b1, b2, b3, b4 := int32(B[0]), int32(B[1]), int32(B[2]), int32(B[3]), int32(B[4])
			for i := 0; i < s.subfrLength; i++ {
				pr := int32(2)
				pr = smlawb(pr, sLTPQ15[p], b0)
				pr = smlawb(pr, sLTPQ15[p-1], b1)
				pr = smlawb(pr, sLTPQ15[p-2], b2)
				pr = smlawb(pr, sLTPQ15[p-3], b3)
				pr = smlawb(pr, sLTPQ15[p-4], b4)
				p++
				resQ14[i] = s.excQ14[pexc+i] + pr<<1
				sLTPQ15[sLTPBufIdx] = resQ14[i] << 1
				sLTPBufIdx++
			}
			pres = resQ14
		} else {
			pres = s.excQ14[pexc:]
		}

		for i := 0; i < s.subfrLength; i++ {
			pred := lpcPred(sLPCQ14, i, &aTmp, order)
			v := addSat32(pres[i], lshiftSat32(pred, 4))
			sLPCQ14[maxLPCOrder+i] = v
			xq[pxq+i] = int16(sat16(rshiftRound(smulww(v, gainQ10), 8)))
		}
		copy(sLPCQ14[:maxLPCOrder], sLPCQ14[s.subfrLength:s.subfrLength+maxLPCOrder])
		pexc += s.subfrLength
		pxq += s.subfrLength
	}
	copy(s.sLPCQ14Buf[:], sLPCQ14[:maxLPCOrder])
}

// decodeFrame is silk_decode_frame; out receives frameLength samples.
func (s *chanState) decodeFrame(rd *ec.Decoder, out []int16, lostFlag, condCoding int, sc *scratch) int {
	var c decCtrl
	L := s.frameLength
	c.ltpScaleQ14 = 0
	if lostFlag == DecodeNormal || (lostFlag == DecodeLBRR && s.lbrrFlags[s.nFramesDecoded] == 1) {
		pulses := sc.pulses[:]
		s.decodeIndices(rd, s.nFramesDecoded, lostFlag != DecodeNormal, condCoding)
		decodePulses(rd, pulses, int(s.indices.signalType), int(s.indices.quantOffsetType), s.frameLength)
		s.decodeParameters(&c, condCoding)
		s.decodeCore(&c, out, pulses, sc)
		mv := s.ltpMemLength - s.frameLength
		copy(s.outBuf[:mv], s.outBuf[s.frameLength:s.frameLength+mv])
		copy(s.outBuf[mv:mv+s.frameLength], out[:s.frameLength])
		s.runPLC(&c, out, false, sc)
		s.lossCnt = 0
		s.prevSignalType = int(s.indices.signalType)
		s.firstFrameAfterReset = false
	} else {
		s.runPLC(&c, out, true, sc)
		mv := s.ltpMemLength - s.frameLength
		copy(s.outBuf[:mv], s.outBuf[s.frameLength:s.frameLength+mv])
		copy(s.outBuf[mv:mv+s.frameLength], out[:s.frameLength])
	}
	s.runCNG(&c, out[:L], sc)
	s.plcGlueFrames(out[:L])
	s.lagPrev = c.pitchL[s.nbSubfr-1]
	return L
}
