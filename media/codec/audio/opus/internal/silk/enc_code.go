// Entropy coding of SILK parameters: ports of libopus silk/encode_indices.c,
// encode_pulses.c, shell_coder.c (encoder), code_signs.c (encoder),
// stereo_encode_pred.c and gain_quant.c (silk_gains_quant, silk_gains_ID).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "browser/media/codec/audio/opus/internal/ec"

// encodeIndices is silk_encode_indices.
func (e *encChan) encodeIndices(enc *ec.Encoder, frameIndex int, encodeLBRR bool, condCoding int) {
	var idx *sideInfoIndices
	if encodeLBRR {
		idx = &e.indicesLBRR[frameIndex]
	} else {
		idx = &e.indices
	}
	typeOffset := 2*int(idx.signalType) + int(idx.quantOffsetType)
	if encodeLBRR || typeOffset >= 2 {
		enc.ICDF(typeOffset-2, tType_offset_VAD_iCDF[:], 8)
	} else {
		enc.ICDF(typeOffset, tType_offset_no_VAD_iCDF[:], 8)
	}
	if condCoding == codeConditionally {
		enc.ICDF(int(idx.gainsIndices[0]), tDelta_gain_iCDF[:], 8)
	} else {
		st := int(idx.signalType)
		enc.ICDF(int(idx.gainsIndices[0])>>3, tGain_iCDF[st*8:st*8+8], 8)
		enc.ICDF(int(idx.gainsIndices[0])&7, tUniform8_iCDF[:], 8)
	}
	for i := 1; i < e.nbSubfr; i++ {
		enc.ICDF(int(idx.gainsIndices[i]), tDelta_gain_iCDF[:], 8)
	}
	cb := e.nlsfCB
	enc.ICDF(int(idx.nlsfIndices[0]), cb.cb1ICDF[int(idx.signalType>>1)*cb.nVectors:], 8)
	var ecIx [maxLPCOrder]int16
	var predQ8 [maxLPCOrder]uint8
	nlsfUnpack(&ecIx, &predQ8, cb, int(idx.nlsfIndices[0]))
	for i := 0; i < cb.order; i++ {
		v := int(idx.nlsfIndices[i+1])
		if v >= nlsfQuantMaxAmp {
			enc.ICDF(2*nlsfQuantMaxAmp, cb.ecICDF[ecIx[i]:], 8)
			enc.ICDF(v-nlsfQuantMaxAmp, tNLSF_EXT_iCDF[:], 8)
		} else if v <= -nlsfQuantMaxAmp {
			enc.ICDF(0, cb.ecICDF[ecIx[i]:], 8)
			enc.ICDF(-v-nlsfQuantMaxAmp, tNLSF_EXT_iCDF[:], 8)
		} else {
			enc.ICDF(v+nlsfQuantMaxAmp, cb.ecICDF[ecIx[i]:], 8)
		}
	}
	if e.nbSubfr == maxNbSubfr {
		enc.ICDF(int(idx.nlsfInterpCoefQ2), tNLSF_interpolation_factor_iCDF[:], 8)
	}
	if idx.signalType == typeVoiced {
		encodeAbsolute := true
		if condCoding == codeConditionally && e.ecPrevSignalType == typeVoiced {
			delta := int(idx.lagIndex) - int(e.ecPrevLagIndex)
			if delta < -8 || delta > 11 {
				delta = 0
			} else {
				delta += 9
				encodeAbsolute = false
			}
			enc.ICDF(delta, tPitch_delta_iCDF[:], 8)
		}
		if encodeAbsolute {
			half := e.fsKHz >> 1
			high := int(idx.lagIndex) / half
			low := int(idx.lagIndex) - high*half
			enc.ICDF(high, tPitch_lag_iCDF[:], 8)
			enc.ICDF(low, e.pitchLagLowBitsICDF, 8)
		}
		e.ecPrevLagIndex = idx.lagIndex
		enc.ICDF(int(idx.contourIndex), e.pitchContourICDF, 8)
		enc.ICDF(int(idx.perIndex), tLTP_per_index_iCDF[:], 8)
		for k := 0; k < e.nbSubfr; k++ {
			enc.ICDF(int(idx.ltpIndex[k]), ltpGainICDFPtrs[idx.perIndex], 8)
		}
		if condCoding == codeIndependently {
			enc.ICDF(int(idx.ltpScaleIndex), tLTPscale_iCDF[:], 8)
		}
	}
	e.ecPrevSignalType = int(idx.signalType)
	enc.ICDF(int(idx.seed), tUniform4_iCDF[:], 8)
}

func combineAndCheck(out, in []int, maxPulses, n int) bool {
	for k := 0; k < n; k++ {
		sum := in[2*k] + in[2*k+1]
		if sum > maxPulses {
			return true
		}
		out[k] = sum
	}
	return false
}

// encodePulses is silk_encode_pulses. pulses must hold frameLength+16
// values (the padding is cleared for 10 ms at 12 kHz).
func encodePulses(enc *ec.Encoder, signalType, quantOffsetType int, pulses []int8, frameLength int) {
	var pulsesComb [8]int
	var absPulses [maxNbShellBlocks*shellFrameLength + shellFrameLength]int
	var sumPulses, nRshifts [maxNbShellBlocks + 1]int
	iter := frameLength >> log2ShellFrameLength
	if iter*shellFrameLength < frameLength {
		iter++
		clear(pulses[frameLength : frameLength+shellFrameLength])
	}
	for i := 0; i < iter*shellFrameLength; i++ {
		v := int(pulses[i])
		if v < 0 {
			v = -v
		}
		absPulses[i] = v
	}
	for i := 0; i < iter; i++ {
		ap := absPulses[i*shellFrameLength : (i+1)*shellFrameLength]
		nRshifts[i] = 0
		for {
			scaleDown := combineAndCheck(pulsesComb[:], ap, int(tmax_pulses_table[0]), 8)
			scaleDown = combineAndCheck(pulsesComb[:], pulsesComb[:], int(tmax_pulses_table[1]), 4) || scaleDown
			scaleDown = combineAndCheck(pulsesComb[:], pulsesComb[:], int(tmax_pulses_table[2]), 2) || scaleDown
			scaleDown = combineAndCheck(sumPulses[i:], pulsesComb[:], int(tmax_pulses_table[3]), 1) || scaleDown
			if !scaleDown {
				break
			}
			nRshifts[i]++
			for k := range ap {
				ap[k] >>= 1
			}
		}
	}
	minSumBitsQ5 := int32(int32Max)
	rateLevelIndex := 0
	st := signalType >> 1
	for k := 0; k < nRateLevels-1; k++ {
		nBits := tpulses_per_block_BITS_Q5[k*18 : k*18+18]
		sumBitsQ5 := int32(trate_levels_BITS_Q5[st*9+k])
		for i := 0; i < iter; i++ {
			if nRshifts[i] > 0 {
				sumBitsQ5 += int32(nBits[silkMaxPulses+1])
			} else {
				sumBitsQ5 += int32(nBits[sumPulses[i]])
			}
		}
		if sumBitsQ5 < minSumBitsQ5 {
			minSumBitsQ5 = sumBitsQ5
			rateLevelIndex = k
		}
	}
	enc.ICDF(rateLevelIndex, tRate_levels_iCDF[st*9:st*9+9], 8)
	cdf := tPulses_per_block_iCDF[rateLevelIndex*18 : rateLevelIndex*18+18]
	cdfLast := tPulses_per_block_iCDF[(nRateLevels-1)*18 : nRateLevels*18]
	for i := 0; i < iter; i++ {
		if nRshifts[i] == 0 {
			enc.ICDF(sumPulses[i], cdf, 8)
		} else {
			enc.ICDF(silkMaxPulses+1, cdf, 8)
			for k := 0; k < nRshifts[i]-1; k++ {
				enc.ICDF(silkMaxPulses+1, cdfLast, 8)
			}
			enc.ICDF(sumPulses[i], cdfLast, 8)
		}
	}
	for i := 0; i < iter; i++ {
		if sumPulses[i] > 0 {
			shellEncoder(enc, absPulses[i*shellFrameLength:])
		}
	}
	for i := 0; i < iter; i++ {
		if nRshifts[i] > 0 {
			pp := pulses[i*shellFrameLength:]
			nLS := nRshifts[i] - 1
			for k := 0; k < shellFrameLength; k++ {
				absQ := int(pp[k])
				if absQ < 0 {
					absQ = -absQ
				}
				absQ = int(int8(absQ))
				for j := nLS; j > 0; j-- {
					enc.ICDF((absQ>>uint(j))&1, tLsb_iCDF[:], 8)
				}
				enc.ICDF(absQ&1, tLsb_iCDF[:], 8)
			}
		}
	}
	encodeSigns(enc, pulses, frameLength, signalType, quantOffsetType, sumPulses[:])
}

func encodeSplit(enc *ec.Encoder, child1, p int, table []uint8) {
	if p > 0 {
		enc.ICDF(child1, table[tShell_code_table_offsets[p]:], 8)
	}
}

// shellEncoder is silk_shell_encoder.
func shellEncoder(enc *ec.Encoder, p0 []int) {
	var p1 [8]int
	var p2 [4]int
	var p3 [2]int
	for k := 0; k < 8; k++ {
		p1[k] = p0[2*k] + p0[2*k+1]
	}
	for k := 0; k < 4; k++ {
		p2[k] = p1[2*k] + p1[2*k+1]
	}
	for k := 0; k < 2; k++ {
		p3[k] = p2[2*k] + p2[2*k+1]
	}
	p4 := p3[0] + p3[1]
	t0, t1, t2, t3 := tShell_code_table0[:], tShell_code_table1[:], tShell_code_table2[:], tShell_code_table3[:]
	encodeSplit(enc, p3[0], p4, t3)
	encodeSplit(enc, p2[0], p3[0], t2)
	encodeSplit(enc, p1[0], p2[0], t1)
	encodeSplit(enc, p0[0], p1[0], t0)
	encodeSplit(enc, p0[2], p1[1], t0)
	encodeSplit(enc, p1[2], p2[1], t1)
	encodeSplit(enc, p0[4], p1[2], t0)
	encodeSplit(enc, p0[6], p1[3], t0)
	encodeSplit(enc, p2[2], p3[1], t2)
	encodeSplit(enc, p1[4], p2[2], t1)
	encodeSplit(enc, p0[8], p1[4], t0)
	encodeSplit(enc, p0[10], p1[5], t0)
	encodeSplit(enc, p1[6], p2[3], t1)
	encodeSplit(enc, p0[12], p1[6], t0)
	encodeSplit(enc, p0[14], p1[7], t0)
}

// encodeSigns is silk_encode_signs.
func encodeSigns(enc *ec.Encoder, pulses []int8, length, signalType, quantOffsetType int, sumPulses []int) {
	var icdf [2]uint8
	i := 7 * (quantOffsetType + signalType<<1)
	icdfPtr := tSign_iCDF[i:]
	length = (length + shellFrameLength/2) >> log2ShellFrameLength
	q := 0
	for i := 0; i < length; i++ {
		p := sumPulses[i]
		if p > 0 {
			icdf[0] = icdfPtr[min(p&0x1F, 6)]
			for j := 0; j < shellFrameLength; j++ {
				if v := pulses[q+j]; v != 0 {
					enc.ICDF(int(v>>7)+1, icdf[:], 8)
				}
			}
		}
		q += shellFrameLength
	}
}

// stereoEncodePred is silk_stereo_encode_pred.
func stereoEncodePred(enc *ec.Encoder, ix *[2][3]int8) {
	n := 5*int(ix[0][2]) + int(ix[1][2])
	enc.ICDF(n, tStereo_pred_joint_iCDF[:], 8)
	for n := 0; n < 2; n++ {
		enc.ICDF(int(ix[n][0]), tUniform3_iCDF[:], 8)
		enc.ICDF(int(ix[n][1]), tUniform5_iCDF[:], 8)
	}
}

// stereoEncodeMidOnly is silk_stereo_encode_mid_only.
func stereoEncodeMidOnly(enc *ec.Encoder, flag int8) {
	enc.ICDF(int(flag), tStereo_only_code_mid_iCDF[:], 8)
}

const (
	gainScaleQ16 = (65536 * (nLevelsQGain - 1)) / (((maxQGainDB - minQGainDB) * 128) / 6)
)

// gainsQuant is silk_gains_quant.
func gainsQuant(ind *[maxNbSubfr]int8, gainQ16 *[maxNbSubfr]int32, prevInd *int8, conditional bool, nbSubfr int) {
	for k := 0; k < nbSubfr; k++ {
		ind[k] = int8(smulwb(gainScaleQ16, lin2log(gainQ16[k])-gainOffset))
		if ind[k] < *prevInd {
			ind[k]++
		}
		ind[k] = int8(limitInt(int(ind[k]), 0, nLevelsQGain-1))
		if k == 0 && !conditional {
			ind[k] = int8(limitInt(int(ind[k]), int(*prevInd)+minDeltaGainQuant, nLevelsQGain-1))
			*prevInd = ind[k]
		} else {
			ind[k] = ind[k] - *prevInd
			thr := 2*maxDeltaGainQuant - nLevelsQGain + int(*prevInd)
			v := int(ind[k])
			if v > thr {
				v = thr + (v-thr+1)>>1
			}
			v = limitInt(v, minDeltaGainQuant, maxDeltaGainQuant)
			ind[k] = int8(v)
			if v > thr {
				*prevInd = int8(int(*prevInd) + v<<1 - thr)
				*prevInd = int8(min(int(*prevInd), nLevelsQGain-1))
			} else {
				*prevInd = int8(int(*prevInd) + v)
			}
			ind[k] -= minDeltaGainQuant
		}
		gainQ16[k] = log2lin(min(smulwb(gainInvScaleQ16, int32(*prevInd))+gainOffset, 3967))
	}
}

// gainsID is silk_gains_ID.
func gainsID(ind *[maxNbSubfr]int8, nbSubfr int) int32 {
	var id int32
	for k := 0; k < nbSubfr; k++ {
		id = int32(ind[k]) + id<<8
	}
	return id
}
