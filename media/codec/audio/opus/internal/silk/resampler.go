// Output resampler: ports of libopus silk/resampler.c,
// resampler_private_up2_HQ.c, resampler_private_IIR_FIR.c,
// resampler_private_down_FIR.c and resampler_private_AR2.c (decoder
// direction: 8/12/16 kHz in, 8/12/16/24/48 kHz out).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "errors"

const (
	resamplerMaxFIROrder   = 36
	resamplerMaxIIROrder   = 6
	resamplerDownOrderFIR0 = 18
	resamplerDownOrderFIR1 = 24
	resamplerDownOrderFIR2 = 36
	resamplerOrderFIR12    = 8
	resamplerMaxBatchMs    = 10

	useCopy    = 0
	useUp2HQ   = 1
	useIIRFIR  = 2
	useDownFIR = 3
)

var errResamplerRate = errors.New("silk: unsupported resampler rate")

// resamplerState is silk_resampler_state_struct.
type resamplerState struct {
	sIIR        [resamplerMaxIIROrder]int32
	sFIR32      [resamplerMaxFIROrder]int32 // sFIR.i32 (down_FIR)
	sFIR16      [resamplerMaxFIROrder]int16 // sFIR.i16 (IIR_FIR)
	delayBuf    [48]int16
	function    int
	batchSize   int
	invRatioQ16 int32
	firOrder    int
	firFracs    int
	fsInKHz     int
	fsOutKHz    int
	inputDelay  int
	coefs       []int16
	// scratch buffers
	buf16 [2*16*resamplerMaxBatchMs + resamplerOrderFIR12]int16
	buf32 [16*resamplerMaxBatchMs + resamplerMaxFIROrder]int32
}

var delayMatrixDec = [3][5]int8{
	{4, 0, 2, 0, 0},
	{0, 9, 4, 7, 4},
	{0, 3, 12, 7, 7},
}

func rateID(r int) int {
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	return (((r >> 12) - b2i(r > 16000)) >> uint(b2i(r > 24000))) - 1
}

// init is silk_resampler_init with forEnc = 0.
func (s *resamplerState) init(fsIn, fsOut int) error {
	*s = resamplerState{}
	if (fsIn != 8000 && fsIn != 12000 && fsIn != 16000) ||
		(fsOut != 8000 && fsOut != 12000 && fsOut != 16000 && fsOut != 24000 && fsOut != 48000) {
		return errResamplerRate
	}
	s.inputDelay = int(delayMatrixDec[rateID(fsIn)][rateID(fsOut)])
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
func (s *resamplerState) resample(out, in []int16) {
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

// up2HQ is silk_resampler_private_up2_HQ; out holds 2*len(in).
func up2HQ(S *[resamplerMaxIIROrder]int32, out []int16, in []int16) {
	out = out[:2*len(in)]
	c0, c1 := &resamplerUp2HQ0, &resamplerUp2HQ1
	for k, v := range in {
		in32 := int32(v) << 10

		y := in32 - S[0]
		x := smulwb(y, int32(c0[0]))
		out1 := S[0] + x
		S[0] = in32 + x
		y = out1 - S[1]
		x = smulwb(y, int32(c0[1]))
		out2 := S[1] + x
		S[1] = out1 + x
		y = out2 - S[2]
		x = smlawb(y, y, int32(c0[2]))
		out1 = S[2] + x
		S[2] = out2 + x
		out[2*k] = int16(sat16(rshiftRound(out1, 10)))

		y = in32 - S[3]
		x = smulwb(y, int32(c1[0]))
		out1 = S[3] + x
		S[3] = in32 + x
		y = out1 - S[4]
		x = smulwb(y, int32(c1[1]))
		out2 = S[4] + x
		S[4] = out1 + x
		y = out2 - S[5]
		x = smlawb(y, y, int32(c1[2]))
		out1 = S[5] + x
		S[5] = out2 + x
		out[2*k+1] = int16(sat16(rshiftRound(out1, 10)))
	}
}

// iirFIR is silk_resampler_private_IIR_FIR.
func (s *resamplerState) iirFIR(out []int16, in []int16) {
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

// ar2 is silk_resampler_private_AR2.
func ar2(S []int32, outQ8 []int32, in []int16, aQ14 []int16) {
	for k, v := range in {
		out32 := S[0] + int32(v)<<8
		outQ8[k] = out32
		out32 <<= 2
		S[0] = smlawb(S[1], out32, int32(aQ14[0]))
		S[1] = smulwb(out32, int32(aQ14[1]))
	}
}

// downFIR is silk_resampler_private_down_FIR.
func (s *resamplerState) downFIR(out []int16, in []int16) {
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
