// Input resampler for the encoder (silk_resampler_init with forEnc = 1:
// 8/12/16/24/48 kHz in, 8/12/16 kHz out) and the fixed 2x and 3/2
// downsamplers of the pitch analysis: ports of libopus silk/resampler.c,
// resampler_private_*.c, resampler_down2.c and resampler_down2_3.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

const encResMaxInKHz = maxAPIFsKHz

// encResampler is silk_resampler_state_struct sized for 48 kHz input.
type encResampler struct {
	sIIR        [resamplerMaxIIROrder]int32
	sFIR32      [resamplerMaxFIROrder]int32
	sFIR16      [resamplerMaxFIROrder]int16
	delayBuf    [96]int16
	function    int
	batchSize   int
	invRatioQ16 int32
	firOrder    int
	firFracs    int
	fsInKHz     int
	fsOutKHz    int
	inputDelay  int
	coefs       []int16
	buf16       [2*encResMaxInKHz*resamplerMaxBatchMs + resamplerOrderFIR12]int16
	buf32       [encResMaxInKHz*resamplerMaxBatchMs + resamplerMaxFIROrder]int32
}

var delayMatrixEnc = [5][3]int8{
	{6, 0, 3},
	{0, 7, 3},
	{0, 1, 10},
	{0, 2, 6},
	{18, 10, 12},
}

// init is silk_resampler_init. forEnc selects the encoder rate set.
func (s *encResampler) init(fsIn, fsOut int, forEnc bool) error {
	*s = encResampler{}
	if forEnc {
		if (fsIn != 8000 && fsIn != 12000 && fsIn != 16000 && fsIn != 24000 && fsIn != 48000) ||
			(fsOut != 8000 && fsOut != 12000 && fsOut != 16000) {
			return errResamplerRate
		}
		s.inputDelay = int(delayMatrixEnc[rateID(fsIn)][rateID(fsOut)])
	} else {
		if (fsIn != 8000 && fsIn != 12000 && fsIn != 16000) ||
			(fsOut != 8000 && fsOut != 12000 && fsOut != 16000 && fsOut != 24000 && fsOut != 48000) {
			return errResamplerRate
		}
		s.inputDelay = int(delayMatrixDec[rateID(fsIn)][rateID(fsOut)])
	}
	s.fsInKHz = fsIn / 1000
	s.fsOutKHz = fsOut / 1000
	s.batchSize = s.fsInKHz * resamplerMaxBatchMs
	up2x := 0
	if fsOut > fsIn {
		if fsOut == fsIn*2 {
			s.function = useUp2HQ
		} else {
			s.function = useIIRFIR
			up2x = 1
		}
	} else if fsOut < fsIn {
		s.function = useDownFIR
		switch {
		case fsOut*4 == fsIn*3:
			s.firFracs, s.firOrder, s.coefs = 3, resamplerDownOrderFIR0, tResampler_3_4_COEFS[:]
		case fsOut*3 == fsIn*2:
			s.firFracs, s.firOrder, s.coefs = 2, resamplerDownOrderFIR0, tResampler_2_3_COEFS[:]
		case fsOut*2 == fsIn:
			s.firFracs, s.firOrder, s.coefs = 1, resamplerDownOrderFIR1, tResampler_1_2_COEFS[:]
		case fsOut*3 == fsIn:
			s.firFracs, s.firOrder, s.coefs = 1, resamplerDownOrderFIR2, tResampler_1_3_COEFS[:]
		case fsOut*4 == fsIn:
			s.firFracs, s.firOrder, s.coefs = 1, resamplerDownOrderFIR2, tResampler_1_4_COEFS[:]
		case fsOut*6 == fsIn:
			s.firFracs, s.firOrder, s.coefs = 1, resamplerDownOrderFIR2, tResampler_1_6_COEFS[:]
		default:
			return errResamplerRate
		}
	} else {
		s.function = useCopy
	}
	s.invRatioQ16 = int32((int32(fsIn<<(14+up2x)) / int32(fsOut)) << 2)
	for smulww(s.invRatioQ16, int32(fsOut)) < int32(fsIn<<up2x) {
		s.invRatioQ16++
	}
	return nil
}

// resample is silk_resampler. len(in) >= fsInKHz; out must hold
// len(in)*fsOut/fsIn samples.
func (s *encResampler) resample(out, in []int16) {
	inLen := len(in)
	if s.fsInKHz == 0 || inLen < s.fsInKHz {
		return
	}
	nSamples := s.fsInKHz - s.inputDelay
	copy(s.delayBuf[s.inputDelay:s.inputDelay+nSamples], in[:nSamples])
	switch s.function {
	case useUp2HQ:
		up2HQ(&s.sIIR, out, s.delayBuf[:s.fsInKHz])
		up2HQ(&s.sIIR, out[s.fsOutKHz:], in[nSamples:nSamples+inLen-s.fsInKHz])
	case useIIRFIR:
		s.iirFIR(out, s.delayBuf[:s.fsInKHz])
		s.iirFIR(out[s.fsOutKHz:], in[nSamples:nSamples+inLen-s.fsInKHz])
	case useDownFIR:
		s.downFIR(out, s.delayBuf[:s.fsInKHz])
		s.downFIR(out[s.fsOutKHz:], in[nSamples:nSamples+inLen-s.fsInKHz])
	default:
		copy(out, s.delayBuf[:s.fsInKHz])
		copy(out[s.fsOutKHz:], in[nSamples:nSamples+inLen-s.fsInKHz])
	}
	copy(s.delayBuf[:s.inputDelay], in[inLen-s.inputDelay:])
}

// iirFIR is silk_resampler_private_IIR_FIR.
func (s *encResampler) iirFIR(out []int16, in []int16) {
	buf := s.buf16[:2*s.batchSize+resamplerOrderFIR12]
	copy(buf, s.sFIR16[:resamplerOrderFIR12])
	inc := s.invRatioQ16
	inLen := len(in)
	var nSamplesIn int
	o := 0
	for {
		nSamplesIn = min(inLen, s.batchSize)
		up2HQ(&s.sIIR, buf[resamplerOrderFIR12:], in[:nSamplesIn])
		maxIndexQ16 := int32(nSamplesIn) << (16 + 1)
		for indexQ16 := int32(0); indexQ16 < maxIndexQ16; indexQ16 += inc {
			ti := smulwb(indexQ16&0xFFFF, 12)
			b := buf[indexQ16>>16:]
			f := tResampler_frac_FIR_12[ti*4 : ti*4+4]
			g := tResampler_frac_FIR_12[(11-ti)*4 : (11-ti)*4+4]
			r := smulbb(int32(b[0]), int32(f[0]))
			r = smlabb(r, int32(b[1]), int32(f[1]))
			r = smlabb(r, int32(b[2]), int32(f[2]))
			r = smlabb(r, int32(b[3]), int32(f[3]))
			r = smlabb(r, int32(b[4]), int32(g[3]))
			r = smlabb(r, int32(b[5]), int32(g[2]))
			r = smlabb(r, int32(b[6]), int32(g[1]))
			r = smlabb(r, int32(b[7]), int32(g[0]))
			out[o] = int16(sat16(rshiftRound(r, 15)))
			o++
		}
		in = in[nSamplesIn:]
		inLen -= nSamplesIn
		if inLen > 0 {
			copy(buf, buf[nSamplesIn<<1:nSamplesIn<<1+resamplerOrderFIR12])
		} else {
			break
		}
	}
	copy(s.sFIR16[:resamplerOrderFIR12], buf[nSamplesIn<<1:])
}

// downFIR is silk_resampler_private_down_FIR.
func (s *encResampler) downFIR(out []int16, in []int16) {
	order := s.firOrder
	buf := s.buf32[:s.batchSize+order]
	copy(buf, s.sFIR32[:order])
	coefs := s.coefs[2:]
	inc := s.invRatioQ16
	inLen := len(in)
	var nSamplesIn int
	o := 0
	for {
		nSamplesIn = min(inLen, s.batchSize)
		ar2(s.sIIR[:2], buf[order:], in[:nSamplesIn], s.coefs)
		maxIndexQ16 := int32(nSamplesIn) << 16
		switch order {
		case resamplerDownOrderFIR0:
			fracs := int32(s.firFracs)
			for indexQ16 := int32(0); indexQ16 < maxIndexQ16; indexQ16 += inc {
				b := buf[indexQ16>>16:]
				ii := smulwb(indexQ16&0xFFFF, fracs)
				p := coefs[resamplerDownOrderFIR0/2*ii:]
				r := smulwb(b[0], int32(p[0]))
				for j := 1; j < 9; j++ {
					r = smlawb(r, b[j], int32(p[j]))
				}
				p = coefs[resamplerDownOrderFIR0/2*(fracs-1-ii):]
				for j := 0; j < 9; j++ {
					r = smlawb(r, b[17-j], int32(p[j]))
				}
				out[o] = int16(sat16(rshiftRound(r, 6)))
				o++
			}
		case resamplerDownOrderFIR1:
			for indexQ16 := int32(0); indexQ16 < maxIndexQ16; indexQ16 += inc {
				b := buf[indexQ16>>16:]
				r := smulwb(b[0]+b[23], int32(coefs[0]))
				for j := 1; j < 12; j++ {
					r = smlawb(r, b[j]+b[23-j], int32(coefs[j]))
				}
				out[o] = int16(sat16(rshiftRound(r, 6)))
				o++
			}
		case resamplerDownOrderFIR2:
			for indexQ16 := int32(0); indexQ16 < maxIndexQ16; indexQ16 += inc {
				b := buf[indexQ16>>16:]
				r := smulwb(b[0]+b[35], int32(coefs[0]))
				for j := 1; j < 18; j++ {
					r = smlawb(r, b[j]+b[35-j], int32(coefs[j]))
				}
				out[o] = int16(sat16(rshiftRound(r, 6)))
				o++
			}
		}
		in = in[nSamplesIn:]
		inLen -= nSamplesIn
		if inLen > 1 {
			copy(buf, buf[nSamplesIn:nSamplesIn+order])
		} else {
			break
		}
	}
	copy(s.sFIR32[:order], buf[nSamplesIn:nSamplesIn+order])
}

// Coefficients of the 2x downsampler (resampler_rom.h).
const (
	resamplerDown2_0 = 9872
	resamplerDown2_1 = 39809 - 65536
)

// resamplerDown2 is silk_resampler_down2; out holds len(in)/2 samples.
func resamplerDown2(S *[2]int32, out []int16, in []int16) {
	len2 := len(in) >> 1
	for k := 0; k < len2; k++ {
		in32 := int32(in[2*k]) << 10
		y := in32 - S[0]
		x := smlawb(y, y, resamplerDown2_1)
		out32 := S[0] + x
		S[0] = in32 + x
		in32 = int32(in[2*k+1]) << 10
		y = in32 - S[1]
		x = smulwb(y, resamplerDown2_0)
		out32 = out32 + S[1]
		out32 = out32 + x
		S[1] = in32 + x
		out[k] = int16(sat16(rshiftRound(out32, 11)))
	}
}

const orderFIR2_3 = 4

// resamplerDown2_3 is silk_resampler_down2_3; out holds len(in)*2/3
// samples. buf is scratch of at least min(len(in), 480)+4 int32.
func resamplerDown2_3(S *[orderFIR2_3 + 2]int32, out []int16, in []int16, buf []int32) {
	inLen := len(in)
	copy(buf[:orderFIR2_3], S[:orderFIR2_3])
	o := 0
	var nSamplesIn int
	for {
		nSamplesIn = min(inLen, resamplerMaxBatchMs*48)
		ar2(S[orderFIR2_3:], buf[orderFIR2_3:], in[:nSamplesIn], tResampler_2_3_COEFS_LQ[:])
		b := 0
		counter := nSamplesIn
		for counter > 2 {
			r := smulwb(buf[b], int32(tResampler_2_3_COEFS_LQ[2]))
			r = smlawb(r, buf[b+1], int32(tResampler_2_3_COEFS_LQ[3]))
			r = smlawb(r, buf[b+2], int32(tResampler_2_3_COEFS_LQ[5]))
			r = smlawb(r, buf[b+3], int32(tResampler_2_3_COEFS_LQ[4]))
			out[o] = int16(sat16(rshiftRound(r, 6)))
			o++
			r = smulwb(buf[b+1], int32(tResampler_2_3_COEFS_LQ[4]))
			r = smlawb(r, buf[b+2], int32(tResampler_2_3_COEFS_LQ[5]))
			r = smlawb(r, buf[b+3], int32(tResampler_2_3_COEFS_LQ[3]))
			r = smlawb(r, buf[b+4], int32(tResampler_2_3_COEFS_LQ[2]))
			out[o] = int16(sat16(rshiftRound(r, 6)))
			o++
			b += 3
			counter -= 3
		}
		in = in[nSamplesIn:]
		inLen -= nSamplesIn
		if inLen > 0 {
			copy(buf[:orderFIR2_3], buf[nSamplesIn:nSamplesIn+orderFIR2_3])
		} else {
			break
		}
	}
	copy(S[:orderFIR2_3], buf[nSamplesIn:nSamplesIn+orderFIR2_3])
}

// silk_Resampler_2_3_COEFS_LQ (resampler_rom.c).
var tResampler_2_3_COEFS_LQ = [6]int16{-2797, -6507, 4697, 10739, 1567, 8276}
