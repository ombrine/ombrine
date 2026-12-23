// Side information and excitation decoding: ports of libopus
// silk/decode_indices.c, NLSF_unpack.c, decode_pulses.c, shell_coder.c and
// code_signs.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "browser/media/codec/audio/opus/internal/ec"

// decodeIndices is silk_decode_indices.
func (s *chanState) decodeIndices(rd *ec.Decoder, frameIndex int, decodeLBRR bool, condCoding int) {
	var ix int
	if decodeLBRR || s.vadFlags[frameIndex] != 0 {
		ix = rd.ICDF(tType_offset_VAD_iCDF[:], 8) + 2
	} else {
		ix = rd.ICDF(tType_offset_no_VAD_iCDF[:], 8)
	}
	idx := &s.indices
	idx.signalType = int8(ix >> 1)
	idx.quantOffsetType = int8(ix & 1)

	// Gains.
	if condCoding == codeConditionally {
		idx.gainsIndices[0] = int8(rd.ICDF(tDelta_gain_iCDF[:], 8))
	} else {
		st := int(idx.signalType)
		idx.gainsIndices[0] = int8(rd.ICDF(tGain_iCDF[st*8:st*8+8], 8) << 3)
		idx.gainsIndices[0] += int8(rd.ICDF(tUniform8_iCDF[:], 8))
	}
	for i := 1; i < s.nbSubfr; i++ {
		idx.gainsIndices[i] = int8(rd.ICDF(tDelta_gain_iCDF[:], 8))
	}

	// NLSF indices.
	cb := s.nlsfCB
	off := int(idx.signalType>>1) * cb.nVectors
	idx.nlsfIndices[0] = int8(rd.ICDF(cb.cb1ICDF[off:off+cb.nVectors], 8))
	var ecIx [maxLPCOrder]int16
	var predQ8 [maxLPCOrder]uint8
	nlsfUnpack(&ecIx, &predQ8, cb, int(idx.nlsfIndices[0]))
	for i := 0; i < cb.order; i++ {
		ix = rd.ICDF(cb.ecICDF[ecIx[i]:], 8)
		if ix == 0 {
			ix -= rd.ICDF(tNLSF_EXT_iCDF[:], 8)
		} else if ix == 2*nlsfQuantMaxAmp {
			ix += rd.ICDF(tNLSF_EXT_iCDF[:], 8)
		}
		idx.nlsfIndices[i+1] = int8(ix - nlsfQuantMaxAmp)
	}
	if s.nbSubfr == maxNbSubfr {
		idx.nlsfInterpCoefQ2 = int8(rd.ICDF(tNLSF_interpolation_factor_iCDF[:], 8))
	} else {
		idx.nlsfInterpCoefQ2 = 4
	}

	if idx.signalType == typeVoiced {
		// Pitch lags.
		absolute := true
		if condCoding == codeConditionally && s.ecPrevSignalType == typeVoiced {
			delta := rd.ICDF(tPitch_delta_iCDF[:], 8)
			if delta > 0 {
				delta -= 9
				idx.lagIndex = s.ecPrevLagIndex + int16(delta)
				absolute = false
			}
		}
		if absolute {
			idx.lagIndex = int16(rd.ICDF(tPitch_lag_iCDF[:], 8) * (s.fsKHz >> 1))
			idx.lagIndex += int16(rd.ICDF(s.pitchLagLowBitsICDF, 8))
		}
		s.ecPrevLagIndex = idx.lagIndex
		idx.contourIndex = int8(rd.ICDF(s.pitchContourICDF, 8))

		// LTP gains.
		idx.perIndex = int8(rd.ICDF(tLTP_per_index_iCDF[:], 8))
		for k := 0; k < s.nbSubfr; k++ {
			idx.ltpIndex[k] = int8(rd.ICDF(ltpGainICDFPtrs[idx.perIndex], 8))
		}
		if condCoding == codeIndependently {
			idx.ltpScaleIndex = int8(rd.ICDF(tLTPscale_iCDF[:], 8))
		} else {
			idx.ltpScaleIndex = 0
		}
	}
	s.ecPrevSignalType = int(idx.signalType)
	idx.seed = int8(rd.ICDF(tUniform4_iCDF[:], 8))
}

// nlsfUnpack is silk_NLSF_unpack.
func nlsfUnpack(ecIx *[maxLPCOrder]int16, predQ8 *[maxLPCOrder]uint8, cb *nlsfCB, cb1Index int) {
	sel := cb.ecSel[cb1Index*cb.order/2:]
	for i := 0; i < cb.order; i += 2 {
		entry := sel[i/2]
		ecIx[i] = int16(((entry >> 1) & 7) * (2*nlsfQuantMaxAmp + 1))
		predQ8[i] = cb.predQ8[i+int(entry&1)*(cb.order-1)]
		ecIx[i+1] = int16(((entry >> 5) & 7) * (2*nlsfQuantMaxAmp + 1))
		predQ8[i+1] = cb.predQ8[i+int((entry>>4)&1)*(cb.order-1)+1]
	}
}

// decodePulses is silk_decode_pulses. pulses must hold maxFrameLength values.
func decodePulses(rd *ec.Decoder, pulses []int16, signalType, quantOffsetType, frameLength int) {
	var sumPulses, nLshifts [maxNbShellBlocks]int
	st := signalType >> 1
	rateLevelIndex := rd.ICDF(tRate_levels_iCDF[st*9:st*9+9], 8)
	iter := frameLength >> log2ShellFrameLength
	if iter*shellFrameLength < frameLength {
		iter++
	}
	cdf := tPulses_per_block_iCDF[rateLevelIndex*18 : rateLevelIndex*18+18]
	for i := 0; i < iter; i++ {
		nLshifts[i] = 0
		sumPulses[i] = rd.ICDF(cdf, 8)
		for sumPulses[i] == silkMaxPulses+1 {
			nLshifts[i]++
			o := (nRateLevels - 1) * 18
			if nLshifts[i] == 10 {
				o++
			}
			sumPulses[i] = rd.ICDF(tPulses_per_block_iCDF[o:(nRateLevels-1)*18+18], 8)
		}
	}
	for i := 0; i < iter; i++ {
		p := pulses[i*shellFrameLength : i*shellFrameLength+shellFrameLength]
		if sumPulses[i] > 0 {
			shellDecoder(p, rd, sumPulses[i])
		} else {
			clear(p)
		}
	}
	for i := 0; i < iter; i++ {
		if nLshifts[i] > 0 {
			nLS := nLshifts[i]
			p := pulses[i*shellFrameLength : i*shellFrameLength+shellFrameLength]
			for k := range p {
				absQ := int32(p[k])
				for j := 0; j < nLS; j++ {
					absQ <<= 1
					absQ += int32(rd.ICDF(tLsb_iCDF[:], 8))
				}
				p[k] = int16(absQ)
			}
			sumPulses[i] |= nLS << 5
		}
	}
	decodeSigns(rd, pulses, frameLength, signalType, quantOffsetType, &sumPulses)
}

func decodeSplit(rd *ec.Decoder, p int16, table []uint8) (int16, int16) {
	if p > 0 {
		c1 := int16(rd.ICDF(table[tShell_code_table_offsets[p]:], 8))
		return c1, p - c1
	}
	return 0, 0
}

// shellDecoder is silk_shell_decoder (16 pulses).
func shellDecoder(p0 []int16, rd *ec.Decoder, pulses4 int) {
	var p3 [2]int16
	var p2 [4]int16
	var p1 [8]int16
	t0, t1, t2, t3 := shellCodeTables[0], shellCodeTables[1], shellCodeTables[2], shellCodeTables[3]
	p3[0], p3[1] = decodeSplit(rd, int16(pulses4), t3)
	p2[0], p2[1] = decodeSplit(rd, p3[0], t2)
	p1[0], p1[1] = decodeSplit(rd, p2[0], t1)
	p0[0], p0[1] = decodeSplit(rd, p1[0], t0)
	p0[2], p0[3] = decodeSplit(rd, p1[1], t0)
	p1[2], p1[3] = decodeSplit(rd, p2[1], t1)
	p0[4], p0[5] = decodeSplit(rd, p1[2], t0)
	p0[6], p0[7] = decodeSplit(rd, p1[3], t0)
	p2[2], p2[3] = decodeSplit(rd, p3[1], t2)
	p1[4], p1[5] = decodeSplit(rd, p2[2], t1)
	p0[8], p0[9] = decodeSplit(rd, p1[4], t0)
	p0[10], p0[11] = decodeSplit(rd, p1[5], t0)
	p1[6], p1[7] = decodeSplit(rd, p2[3], t1)
	p0[12], p0[13] = decodeSplit(rd, p1[6], t0)
	p0[14], p0[15] = decodeSplit(rd, p1[7], t0)
}

// decodeSigns is silk_decode_signs.
func decodeSigns(rd *ec.Decoder, pulses []int16, length, signalType, quantOffsetType int, sumPulses *[maxNbShellBlocks]int) {
	var icdf [2]uint8
	i0 := 7 * (quantOffsetType + signalType<<1)
	icdfPtr := tSign_iCDF[i0:]
	length = (length + shellFrameLength/2) >> log2ShellFrameLength
	for i := 0; i < length; i++ {
		p := sumPulses[i]
		if p > 0 {
			icdf[0] = icdfPtr[min(p&0x1F, 6)]
			q := pulses[i*shellFrameLength : i*shellFrameLength+shellFrameLength]
			for j := range q {
				if q[j] > 0 {
					// silk_dec_map: 2*bit - 1
					q[j] *= int16(rd.ICDF(icdf[:], 8)<<1 - 1)
				}
			}
		}
	}
}
