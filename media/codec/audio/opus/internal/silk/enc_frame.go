// Frame encoding: a port of libopus silk/fixed/encode_frame_FIX.c
// (silk_encode_do_VAD_FIX, silk_encode_frame_FIX, silk_LBRR_encode_FIX).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "browser/media/codec/audio/opus/internal/ec"

const maxEncPacketBytes = 1275

// encScratch holds per-channel buffers that libopus allocates on the stack;
// keeping them in the state makes steady-state encoding allocation free.
type encScratch struct {
	pitch     pitchScratch
	nsq       nsqScratch
	nlsf      nlsfScratch
	ctrl      encCtrl
	xWindowed [shapeLPCWinMax]int16
	acXX      [shapeLPCWinMax]int16
	lpcRes    [2 * (maxSubFrameLength + maxLPCOrder)]int16
	lpcInPre  [maxNbSubfr*maxLPCOrder + maxFrameLength]int16
	xXLTPQ17  [maxNbSubfr * ltpOrder]int32
	XXLTPQ17  [maxNbSubfr * ltpOrder * ltpOrder]int32
	resPitch  [laPitchMax + maxFrameLength + maxLtpMemLength]int16
	ecBufCopy [maxEncPacketBytes]byte
	nsqCopy   nsqState
	nsqCopy2  nsqState
	nsqLBRR   nsqState
}

// doVAD is silk_encode_do_VAD_FIX.
func (e *encChan) doVAD(activity int) {
	activityThreshold := int(fixcf(0.05, 8))
	e.vadGetSAQ8(e.inputBuf[1 : 1+e.frameLength])
	if activity == vadNoActivity && e.speechActivityQ8 >= activityThreshold {
		e.speechActivityQ8 = activityThreshold - 1
	}
	if e.speechActivityQ8 < activityThreshold {
		e.indices.signalType = typeNoVoiceActivity
		e.noSpeechCounter++
		if e.noSpeechCounter <= nbSpeechFramesBeforeDTX {
			e.inDTX = false
		} else if e.noSpeechCounter > maxConsecutiveDTX+nbSpeechFramesBeforeDTX {
			e.noSpeechCounter = nbSpeechFramesBeforeDTX
			e.inDTX = false
		}
		e.vadFlags[e.nFramesEncoded] = 0
	} else {
		e.noSpeechCounter = 0
		e.inDTX = false
		e.indices.signalType = typeUnvoiced
		e.vadFlags[e.nFramesEncoded] = 1
	}
}

func (e *encChan) runNSQ(NSQ *nsqState, idx *sideInfoIndices, x16 []int16, pulses []int8, ctrl *encCtrl) {
	p := paramsFromCtrl(ctrl)
	if e.nStatesDelayedDecision > 1 || e.warpingQ16 > 0 {
		e.nsqDelDec(&e.scr.nsq, NSQ, idx, x16, pulses, &p)
	} else {
		e.nsq(&e.scr.nsq, NSQ, idx, x16, pulses, &p)
	}
}

// encodeFrame is silk_encode_frame_FIX. enc may be nil when prefilling.
func (e *encChan) encodeFrame(nBytesOut *int, enc *ec.Encoder, condCoding, maxBits int, useCBR bool) {
	sc := &e.scr
	ctrl := &sc.ctrl
	*ctrl = encCtrl{}
	var gainLock [maxNbSubfr]bool
	var bestGainMult [maxNbSubfr]int32
	var bestSum [maxNbSubfr]int
	bitsMargin := maxBits / 4
	if useCBR {
		bitsMargin = 5
	}
	var lastGainIndexCopy2 int8
	var nBitsLower, nBitsUpper, gainMultLower, gainMultUpper int32

	e.indices.seed = int8(e.frameCounter & 3)
	e.frameCounter++
	xo := e.ltpMemLength
	frame := e.inputBuf[1 : 1+e.frameLength]
	e.sLP.variableCutoff(frame, e.frameLength)
	copy(e.xBuf[xo+laShapeMs*e.fsKHz:], frame)

	if !e.prefillFlag {
		resPitch := sc.resPitch[:e.laPitch+e.frameLength+e.ltpMemLength]
		ro := e.ltpMemLength
		e.findPitchLags(ctrl, resPitch, e.xBuf[:])
		e.noiseShapeAnalysis(ctrl, resPitch[ro:], e.xBuf[:], xo)
		e.findPredCoefs(ctrl, resPitch, ro, e.xBuf[:], xo, condCoding)
		e.processGains(ctrl, condCoding)
		xFrame := e.xBuf[xo:]
		e.lbrrEncode(ctrl, xFrame, condCoding)

		const maxIter = 6
		gainMultQ8 := int32(1 << 8)
		foundLower, foundUpper := false, false
		gainsIDv := gainsID(&e.indices.gainsIndices, e.nbSubfr)
		gainsIDLower, gainsIDUpper := int32(-1), int32(-1)
		rangeEncCopy := *enc
		var rangeEncCopy2 ec.Encoder
		sc.nsqCopy = e.sNSQ
		seedCopy := e.indices.seed
		ecPrevLagIndexCopy := e.ecPrevLagIndex
		ecPrevSignalTypeCopy := e.ecPrevSignalType
		var nBits int32
		for iter := 0; ; iter++ {
			if gainsIDv == gainsIDLower {
				nBits = nBitsLower
			} else if gainsIDv == gainsIDUpper {
				nBits = nBitsUpper
			} else {
				if iter > 0 {
					*enc = rangeEncCopy
					e.sNSQ = sc.nsqCopy
					e.indices.seed = seedCopy
					e.ecPrevLagIndex = ecPrevLagIndexCopy
					e.ecPrevSignalType = ecPrevSignalTypeCopy
				}
				e.runNSQ(&e.sNSQ, &e.indices, xFrame, e.pulses[:], ctrl)
				if iter == maxIter && !foundLower {
					rangeEncCopy2 = *enc
				}
				e.encodeIndices(enc, e.nFramesEncoded, false, condCoding)
				encodePulses(enc, int(e.indices.signalType), int(e.indices.quantOffsetType), e.pulses[:], e.frameLength)
				nBits = int32(enc.Tell())
				if iter == maxIter && !foundLower && nBits > int32(maxBits) {
					*enc = rangeEncCopy2
					e.sShape.lastGainIndex = ctrl.lastGainIndexPrev
					for i := 0; i < e.nbSubfr; i++ {
						e.indices.gainsIndices[i] = 4
					}
					if condCoding != codeConditionally {
						e.indices.gainsIndices[0] = ctrl.lastGainIndexPrev
					}
					e.ecPrevLagIndex = ecPrevLagIndexCopy
					e.ecPrevSignalType = ecPrevSignalTypeCopy
					clear(e.pulses[:e.frameLength])
					e.encodeIndices(enc, e.nFramesEncoded, false, condCoding)
					encodePulses(enc, int(e.indices.signalType), int(e.indices.quantOffsetType), e.pulses[:], e.frameLength)
					nBits = int32(enc.Tell())
				}
				if !useCBR && iter == 0 && nBits <= int32(maxBits) {
					break
				}
			}
			if iter == maxIter {
				if foundLower && (gainsIDv == gainsIDLower || nBits > int32(maxBits)) {
					*enc = rangeEncCopy2
					n := int(rangeEncCopy2.Offs())
					copy(enc.Buffer()[:n], sc.ecBufCopy[:n])
					e.sNSQ = sc.nsqCopy2
					e.sShape.lastGainIndex = lastGainIndexCopy2
				}
				break
			}
			if nBits > int32(maxBits) {
				if !foundLower && iter >= 2 {
					ctrl.lambdaQ10 += ctrl.lambdaQ10 >> 1
					foundUpper = false
					gainsIDUpper = -1
				} else {
					foundUpper = true
					nBitsUpper = nBits
					gainMultUpper = gainMultQ8
					gainsIDUpper = gainsIDv
				}
			} else if nBits < int32(maxBits-bitsMargin) {
				foundLower = true
				nBitsLower = nBits
				gainMultLower = gainMultQ8
				if gainsIDv != gainsIDLower {
					gainsIDLower = gainsIDv
					rangeEncCopy2 = *enc
					n := min(int(enc.Offs()), maxEncPacketBytes)
					copy(sc.ecBufCopy[:n], enc.Buffer()[:n])
					sc.nsqCopy2 = e.sNSQ
					lastGainIndexCopy2 = e.sShape.lastGainIndex
				}
			} else {
				break
			}
			if !foundLower && nBits > int32(maxBits) {
				for i := 0; i < e.nbSubfr; i++ {
					sum := 0
					for j := i * e.subfrLength; j < (i+1)*e.subfrLength; j++ {
						v := int(e.pulses[j])
						if v < 0 {
							v = -v
						}
						sum += v
					}
					if iter == 0 || (sum < bestSum[i] && !gainLock[i]) {
						bestSum[i] = sum
						bestGainMult[i] = gainMultQ8
					} else {
						gainLock[i] = true
					}
				}
			}
			if !(foundLower && foundUpper) {
				if nBits > int32(maxBits) {
					gainMultQ8 = min(1024, int32(int16(gainMultQ8))*3/2)
				} else {
					gainMultQ8 = max(64, int32(int16(gainMultQ8))*4/5)
				}
			} else {
				gainMultQ8 = int32(int16(gainMultLower + ((gainMultUpper-gainMultLower)*(int32(maxBits)-nBitsLower))/(nBitsUpper-nBitsLower)))
				if gainMultQ8 > gainMultLower+(gainMultUpper-gainMultLower)>>2 {
					gainMultQ8 = gainMultLower + (gainMultUpper-gainMultLower)>>2
				} else if gainMultQ8 < gainMultUpper-(gainMultUpper-gainMultLower)>>2 {
					gainMultQ8 = gainMultUpper - (gainMultUpper-gainMultLower)>>2
				}
			}
			gainMultQ8 = int32(int16(gainMultQ8))
			for i := 0; i < e.nbSubfr; i++ {
				tmp := gainMultQ8
				if gainLock[i] {
					tmp = bestGainMult[i]
				}
				ctrl.gainsQ16[i] = lshiftSat32(smulwb(ctrl.gainsUnqQ16[i], tmp), 8)
			}
			e.sShape.lastGainIndex = ctrl.lastGainIndexPrev
			gainsQuant(&e.indices.gainsIndices, &ctrl.gainsQ16, &e.sShape.lastGainIndex,
				condCoding == codeConditionally, e.nbSubfr)
			gainsIDv = gainsID(&e.indices.gainsIndices, e.nbSubfr)
		}
	}
	copy(e.xBuf[:e.ltpMemLength+laShapeMs*e.fsKHz], e.xBuf[e.frameLength:e.frameLength+e.ltpMemLength+laShapeMs*e.fsKHz])
	if e.prefillFlag {
		*nBytesOut = 0
		return
	}
	e.prevLag = ctrl.pitchL[e.nbSubfr-1]
	e.prevSignalType = e.indices.signalType
	e.firstFrameAfterReset = false
	*nBytesOut = (enc.Tell() + 7) >> 3
}

// lbrrEncode is silk_LBRR_encode_FIX.
func (e *encChan) lbrrEncode(ctrl *encCtrl, x16 []int16, condCoding int) {
	idx := &e.indicesLBRR[e.nFramesEncoded]
	if e.lbrrEnabled && e.speechActivityQ8 > int(fixcf(0.3, 8)) {
		e.lbrrFlags[e.nFramesEncoded] = 1
		e.scr.nsqLBRR = e.sNSQ
		*idx = e.indices
		tempGains := ctrl.gainsQ16
		if e.nFramesEncoded == 0 || e.lbrrFlags[e.nFramesEncoded-1] == 0 {
			e.lbrrPrevLastGainIndex = e.sShape.lastGainIndex
			v := int(idx.gainsIndices[0]) + e.lbrrGainIncreases
			idx.gainsIndices[0] = int8(min(int(int8(v)), nLevelsQGain-1))
		}
		gainsDequant(&ctrl.gainsQ16, &idx.gainsIndices, &e.lbrrPrevLastGainIndex, condCoding == codeConditionally, e.nbSubfr)
		e.runNSQ(&e.scr.nsqLBRR, idx, x16, e.pulsesLBRR[e.nFramesEncoded][:], ctrl)
		ctrl.gainsQ16 = tempGains
	}
}
