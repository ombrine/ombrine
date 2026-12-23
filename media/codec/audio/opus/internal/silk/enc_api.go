// SILK encoder API: a port of libopus silk/enc_API.c (silk_InitEncoder,
// silk_QueryEncoder, silk_Encode) for the fixed-point encoder.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "browser/media/codec/audio/opus/internal/ec"

// Values of Encode's activity argument (VAD_NO_DECISION etc. in libopus).
const (
	ActivityNoDecision = -1
	ActivityInactive   = 0
	ActivityActive     = 1
)

// EncControl is silk_EncControlStruct.
type EncControl struct {
	NChannelsAPI, NChannelsInternal int
	APISampleRate                   int
	MaxInternalSampleRate           int
	MinInternalSampleRate           int
	DesiredInternalSampleRate       int
	PayloadSizeMs                   int
	BitRate                         int
	PacketLossPercentage            int
	Complexity                      int
	UseInBandFEC, LBRRCoded         bool
	UseDTX, UseCBR                  bool
	MaxBits                         int
	ToMono, OpusCanSwitch           bool
	ReducedDependency               bool

	// Outputs.
	InternalSampleRate        int
	AllowBandwidthSwitch      bool
	InWBModeWithoutVariableLP bool
	StereoWidthQ14            int
	SwitchReady               bool
	SignalType, Offset        int
}

// Encoder is silk_encoder: the fixed-point SILK encoder of libopus 1.5.2,
// bit-exact. The zero value is unusable; call Init.
type Encoder struct {
	stateFxx                 [encNumChannels]encChan
	sStereo                  stereoEncState
	nBitsUsedLBRR            int32
	nBitsExceeded            int32
	nChannelsAPI             int
	nChannelsInternal        int
	nPrevChannelsInternal    int
	timeSinceSwitchAllowedMs int32
	allowBandwidthSwitch     bool
	prevDecodeOnlyMiddle     int8
	initialized              bool

	// Scratch.
	tmpResampler resamplerState
	xBufAPI      [(2*maxNbSubfr*subFrameLengthMs + laShapeMs) * maxAPIFsKHz]int16
	buf          [3 * 20 * maxAPIFsKHz]int16
	spill        [4 * maxFrameLength]int16 // resampleClipped output
	stereoScr    stereoScratch
}

// speechActThrSlopeQ24 is
// SILK_FIX_CONST((1 - SPEECH_ACTIVITY_DTX_THRES) / MAX_BANDWIDTH_SWITCH_DELAY_MS, 16 + 8),
// evaluated in single precision as the C expression is.
var speechActThrSlopeQ24 = func() int32 {
	one, thr, delay := float32(1), float32(0.05), float32(maxBandwidthSwitchDelay)
	v := (one - thr) / delay
	v *= float32(1 << 24)
	return int32(float64(v) + 0.5)
}()

// Init is silk_InitEncoder followed by silk_QueryEncoder into ctl.
func (e *Encoder) Init(ctl *EncControl) error {
	*e = Encoder{}
	for n := range e.stateFxx {
		e.stateFxx[n].init()
	}
	e.nChannelsAPI = 1
	e.nChannelsInternal = 1
	e.initialized = true
	if ctl != nil {
		e.query(ctl)
	}
	return nil
}

// query is silk_QueryEncoder.
func (e *Encoder) query(c *EncControl) {
	s := &e.stateFxx[0]
	c.NChannelsAPI = e.nChannelsAPI
	c.NChannelsInternal = e.nChannelsInternal
	c.APISampleRate = s.apiFsHz
	c.MaxInternalSampleRate = s.maxInternalFsHz
	c.MinInternalSampleRate = s.minInternalFsHz
	c.DesiredInternalSampleRate = s.desiredInternalFsHz
	c.PayloadSizeMs = s.packetSizeMs
	c.BitRate = s.targetRateBps
	c.PacketLossPercentage = s.packetLossPerc
	c.Complexity = s.complexity
	c.UseInBandFEC = s.useInBandFEC
	c.UseDTX = s.useDTX
	c.UseCBR = s.useCBR
	c.InternalSampleRate = s.fsKHz * 1000
	c.AllowBandwidthSwitch = s.allowBandwidthSwitch
	c.InWBModeWithoutVariableLP = s.fsKHz == 16 && s.sLP.mode == 0
}

// VariableHPSmth1Q15 returns state_Fxx[0].sCmn.variable_HP_smth1_Q15.
func (e *Encoder) VariableHPSmth1Q15() int32 { return e.stateFxx[0].variableHPSmth1Q15 }

// InDTX reports the SILK part of OPUS_GET_IN_DTX.
func (e *Encoder) InDTX() bool {
	if e.stateFxx[0].noSpeechCounter < nbSpeechFramesBeforeDTX {
		return false
	}
	if e.nChannelsInternal == 2 && e.prevDecodeOnlyMiddle == 0 {
		return e.stateFxx[1].noSpeechCounter >= nbSpeechFramesBeforeDTX
	}
	return true
}

// Encode is silk_Encode. in holds nSamplesIn samples per channel
// (interleaved when NChannelsAPI is 2). prefill is silk_Encode's
// prefillFlag: 0, 1, or 2 (prefill keeping the LP filter state); enc may
// be nil only when prefilling. *nBytesOut is written when a packet
// completes (0 for prefill and DTX).
func (e *Encoder) Encode(ctl *EncControl, in []int16, nSamplesIn int, enc *ec.Encoder, nBytesOut *int, prefill int, activity int) error {
	if !e.initialized {
		return errEncNotInitialized
	}
	if ctl.ReducedDependency {
		e.stateFxx[0].firstFrameAfterReset = true
		e.stateFxx[1].firstFrameAfterReset = true
	}
	e.stateFxx[0].nFramesEncoded = 0
	e.stateFxx[1].nFramesEncoded = 0
	if err := checkControlInput(ctl); err != nil {
		return err
	}
	if prefill < 0 || prefill > 2 || (enc == nil && prefill == 0) || nBytesOut == nil {
		return ErrEncInputSamples
	}
	if nSamplesIn < 0 || nSamplesIn > 3*20*maxAPIFsKHz || len(in) < nSamplesIn*ctl.NChannelsAPI {
		return ErrEncInputSamples
	}
	ctl.SwitchReady = false
	if ctl.NChannelsInternal > e.nChannelsInternal {
		e.stateFxx[1].init()
		e.sStereo.predPrevQ13 = [2]int16{}
		e.sStereo.sSide = [2]int16{}
		e.sStereo.midSideAmpQ0 = [4]int32{0, 1, 0, 1}
		e.sStereo.widthPrevQ14 = 0
		e.sStereo.smthWidthQ14 = 1 << 14
		if e.nChannelsAPI == 2 {
			e.stateFxx[1].resampler = e.stateFxx[0].resampler
			e.stateFxx[1].inHPState = e.stateFxx[0].inHPState
		}
	}
	transition := ctl.PayloadSizeMs != e.stateFxx[0].packetSizeMs || e.nChannelsInternal != ctl.NChannelsInternal
	e.nChannelsAPI = ctl.NChannelsAPI
	e.nChannelsInternal = ctl.NChannelsInternal

	nBlocksOf10ms := 100 * nSamplesIn / ctl.APISampleRate
	totBlocks := 1
	if nBlocksOf10ms > 1 {
		totBlocks = nBlocksOf10ms >> 1
	}
	currBlock := 0
	// Unlike libopus, prefill input must also be a whole number of 10 ms
	// blocks, so that input reads stay within nSamplesIn.
	if nBlocksOf10ms*ctl.APISampleRate != 100*nSamplesIn {
		return ErrEncInputSamples
	}
	var tmpPayloadSizeMs, tmpComplexity int
	if prefill != 0 {
		if nBlocksOf10ms != 1 {
			return ErrEncInputSamples
		}
		var saveLP lpState
		if prefill == 2 {
			saveLP = e.stateFxx[0].sLP
			saveLP.savedFsKHz = int32(e.stateFxx[0].fsKHz)
		}
		for n := 0; n < ctl.NChannelsInternal; n++ {
			e.stateFxx[n].init()
			if prefill == 2 {
				e.stateFxx[n].sLP = saveLP
			}
		}
		tmpPayloadSizeMs = ctl.PayloadSizeMs
		ctl.PayloadSizeMs = 10
		tmpComplexity = ctl.Complexity
		ctl.Complexity = 0
		for n := 0; n < ctl.NChannelsInternal; n++ {
			e.stateFxx[n].controlledSinceLastPay = false
			e.stateFxx[n].prefillFlag = true
		}
	} else if 1000*nSamplesIn > ctl.PayloadSizeMs*ctl.APISampleRate {
		return ErrEncInputSamples
	}
	err := e.encode(ctl, in, nSamplesIn, enc, nBytesOut, prefill != 0, activity, transition, nBlocksOf10ms, totBlocks, currBlock)

	e.nPrevChannelsInternal = ctl.NChannelsInternal
	ctl.AllowBandwidthSwitch = e.allowBandwidthSwitch
	ctl.InWBModeWithoutVariableLP = e.stateFxx[0].fsKHz == 16 && e.stateFxx[0].sLP.mode == 0
	ctl.InternalSampleRate = e.stateFxx[0].fsKHz * 1000
	if ctl.ToMono {
		ctl.StereoWidthQ14 = 0
	} else {
		ctl.StereoWidthQ14 = int(e.sStereo.smthWidthQ14)
	}
	if prefill != 0 {
		ctl.PayloadSizeMs = tmpPayloadSizeMs
		ctl.Complexity = tmpComplexity
		for n := 0; n < ctl.NChannelsInternal; n++ {
			e.stateFxx[n].controlledSinceLastPay = false
			e.stateFxx[n].prefillFlag = false
		}
	}
	s0 := &e.stateFxx[0]
	ctl.SignalType = int(s0.indices.signalType)
	ctl.Offset = int(tQuantization_Offsets_Q10[int(s0.indices.signalType>>1)*2+int(s0.indices.quantOffsetType)])
	return err
}

func (e *Encoder) encode(ctl *EncControl, in []int16, nSamplesIn int, enc *ec.Encoder, nBytesOut *int, prefillFlag bool,
	activity int, transition bool, nBlocksOf10ms, totBlocks, currBlock int) error {
	s0, s1 := &e.stateFxx[0], &e.stateFxx[1]
	for n := 0; n < ctl.NChannelsInternal; n++ {
		forceFsKHz := 0
		if n == 1 {
			forceFsKHz = s0.fsKHz
		}
		st := &e.stateFxx[n]
		if err := st.controlEncoder(e, ctl, e.allowBandwidthSwitch, n, forceFsKHz); err != nil {
			return err
		}
		if st.firstFrameAfterReset || transition {
			for i := 0; i < s0.nFramesPerPacket; i++ {
				st.lbrrFlags[i] = 0
			}
		}
		st.inDTX = st.useDTX
	}
	if ctl.NChannelsInternal == 2 && s0.fsKHz != s1.fsKHz {
		return errEncResamplerConfigured
	}
	nSamplesToBufferMax := 10 * nBlocksOf10ms * s0.fsKHz
	apiFsHz := s0.apiFsHz
	nCh := ctl.NChannelsAPI
	// Each pass buffers at least 10 ms of input or ends the call, so this
	// bound is never reached for valid input.
	for pass := 0; pass < 16; pass++ {
		var currNBitsUsedLBRR int32
		nSamplesToBuffer := s0.frameLength - s0.inputBufIx
		nSamplesToBuffer = min(nSamplesToBuffer, nSamplesToBufferMax)
		nSamplesFromInput := nSamplesToBuffer * apiFsHz / (s0.fsKHz * 1000)
		if nSamplesFromInput > nSamplesIn || nSamplesFromInput*nCh > len(in) {
			return ErrEncInputSamples
		}
		buf := e.buf[:nSamplesFromInput]
		if ctl.NChannelsAPI == 2 && ctl.NChannelsInternal == 2 {
			id := s0.nFramesEncoded
			for n := range buf {
				buf[n] = in[2*n]
			}
			if e.nPrevChannelsInternal == 1 && id == 0 {
				s1.resampler = s0.resampler
			}
			s0.resampler.resample(s0.inputBuf[s0.inputBufIx+2:s0.inputBufIx+2+nSamplesToBuffer], buf)
			s0.inputBufIx += nSamplesToBuffer
			nSamplesToBuffer = s1.frameLength - s1.inputBufIx
			nSamplesToBuffer = min(nSamplesToBuffer, 10*nBlocksOf10ms*s1.fsKHz)
			for n := range buf {
				buf[n] = in[2*n+1]
			}
			s1.resampler.resample(s1.inputBuf[s1.inputBufIx+2:s1.inputBufIx+2+nSamplesToBuffer], buf)
			s1.inputBufIx += nSamplesToBuffer
		} else if ctl.NChannelsAPI == 2 && ctl.NChannelsInternal == 1 {
			for n := range buf {
				buf[n] = int16(rshiftRound(int32(in[2*n])+int32(in[2*n+1]), 1))
			}
			s0.resampler.resample(s0.inputBuf[s0.inputBufIx+2:s0.inputBufIx+2+nSamplesToBuffer], buf)
			if e.nPrevChannelsInternal == 2 && s0.nFramesEncoded == 0 {
				// Channel 1 may still be configured for another internal
				// rate, so its resampler can produce more than
				// nSamplesToBuffer samples (libopus then writes past
				// inputBuf); resampleClipped keeps the state update and
				// drops what does not fit.
				e.resampleClipped(&s1.resampler, s1.inputBuf[s1.inputBufIx+2:], buf)
				// libopus averages frame_length samples here; the bound keeps
				// the (otherwise identical) loop inside the buffers.
				lim := min(s0.frameLength, len(s0.inputBuf)-2-s0.inputBufIx, len(s1.inputBuf)-2-s1.inputBufIx)
				for n := 0; n < lim; n++ {
					a := int32(s0.inputBuf[s0.inputBufIx+n+2])
					b := int32(s1.inputBuf[s1.inputBufIx+n+2])
					s0.inputBuf[s0.inputBufIx+n+2] = int16((a + b) >> 1)
				}
			}
			s0.inputBufIx += nSamplesToBuffer
		} else {
			copy(buf, in[:nSamplesFromInput])
			s0.resampler.resample(s0.inputBuf[s0.inputBufIx+2:s0.inputBufIx+2+nSamplesToBuffer], buf)
			s0.inputBufIx += nSamplesToBuffer
		}
		in = in[nSamplesFromInput*nCh:]
		nSamplesIn -= nSamplesFromInput
		e.allowBandwidthSwitch = false
		if s0.inputBufIx < s0.frameLength {
			break
		}
		if s0.nFramesEncoded == 0 && !prefillFlag {
			var icdf [2]uint8
			icdf[0] = uint8(256 - int(256)>>uint((s0.nFramesPerPacket+1)*ctl.NChannelsInternal))
			enc.ICDF(0, icdf[:], 8)
			currNBitsUsedLBRR = int32(enc.Tell())
			for n := 0; n < ctl.NChannelsInternal; n++ {
				st := &e.stateFxx[n]
				lbrrSymbol := 0
				for i := 0; i < st.nFramesPerPacket; i++ {
					lbrrSymbol |= st.lbrrFlags[i] << uint(i)
				}
				st.lbrrFlag = b2i8(lbrrSymbol > 0)
				if lbrrSymbol != 0 && st.nFramesPerPacket > 1 {
					enc.ICDF(lbrrSymbol-1, lbrrFlagsICDFPtr[st.nFramesPerPacket-2], 8)
				}
			}
			for i := 0; i < s0.nFramesPerPacket; i++ {
				for n := 0; n < ctl.NChannelsInternal; n++ {
					st := &e.stateFxx[n]
					if st.lbrrFlags[i] != 0 {
						if ctl.NChannelsInternal == 2 && n == 0 {
							stereoEncodePred(enc, &e.sStereo.predIx[i])
							if s1.lbrrFlags[i] == 0 {
								stereoEncodeMidOnly(enc, e.sStereo.midOnlyFlags[i])
							}
						}
						condCoding := codeIndependently
						if i > 0 && st.lbrrFlags[i-1] != 0 {
							condCoding = codeConditionally
						}
						st.encodeIndices(enc, i, true, condCoding)
						encodePulses(enc, int(st.indicesLBRR[i].signalType), int(st.indicesLBRR[i].quantOffsetType),
							st.pulsesLBRR[i][:], st.frameLength)
					}
				}
			}
			for n := 0; n < ctl.NChannelsInternal; n++ {
				e.stateFxx[n].lbrrFlags = [maxFramesPerPacket]int{}
			}
			currNBitsUsedLBRR = int32(enc.Tell()) - currNBitsUsedLBRR
		}
		s0.hpVariableCutoff()
		nBits := int32(ctl.BitRate * ctl.PayloadSizeMs / 1000)
		if !prefillFlag {
			if currNBitsUsedLBRR < 10 {
				e.nBitsUsedLBRR = 0
			} else if e.nBitsUsedLBRR < 10 {
				e.nBitsUsedLBRR = currNBitsUsedLBRR
			} else {
				e.nBitsUsedLBRR = (e.nBitsUsedLBRR + currNBitsUsedLBRR) / 2
			}
			nBits -= e.nBitsUsedLBRR
		}
		nBits /= int32(s0.nFramesPerPacket)
		var targetRateBps int32
		if ctl.PayloadSizeMs == 10 {
			targetRateBps = smulbb(nBits, 100)
		} else {
			targetRateBps = smulbb(nBits, 50)
		}
		targetRateBps -= e.nBitsExceeded * 1000 / bitreservoirDecayTimeMs
		if !prefillFlag && s0.nFramesEncoded > 0 {
			bitsBalance := int32(enc.Tell()) - e.nBitsUsedLBRR - nBits*int32(s0.nFramesEncoded)
			targetRateBps -= bitsBalance * 1000 / bitreservoirDecayTimeMs
		}
		targetRateBps = limit32(targetRateBps, int32(ctl.BitRate), 5000)
		var msTargetRatesBps [2]int32
		fe := s0.nFramesEncoded
		if ctl.NChannelsInternal == 2 {
			e.sStereo.lrToMS(&e.stereoScr, s0.inputBuf[:], s1.inputBuf[:], &e.sStereo.predIx[fe], &e.sStereo.midOnlyFlags[fe],
				&msTargetRatesBps, targetRateBps, s0.speechActivityQ8, ctl.ToMono, s0.fsKHz, s0.frameLength)
			if e.sStereo.midOnlyFlags[fe] == 0 {
				if e.prevDecodeOnlyMiddle == 1 {
					s1.sShape = shapeState{}
					s1.sNSQ = nsqState{}
					s1.prevNLSFqQ15 = [maxLPCOrder]int16{}
					s1.sLP.inLPState = [2]int32{}
					s1.prevLag = 100
					s1.sNSQ.lagPrev = 100
					s1.sShape.lastGainIndex = 10
					s1.prevSignalType = typeNoVoiceActivity
					s1.sNSQ.prevGainQ16 = 65536
					s1.firstFrameAfterReset = true
				}
				s1.doVAD(activity)
			} else {
				s1.vadFlags[fe] = 0
			}
			if !prefillFlag {
				stereoEncodePred(enc, &e.sStereo.predIx[fe])
				if s1.vadFlags[fe] == 0 {
					stereoEncodeMidOnly(enc, e.sStereo.midOnlyFlags[fe])
				}
			}
		} else {
			copy(s0.inputBuf[:2], e.sStereo.sMid[:])
			copy(e.sStereo.sMid[:], s0.inputBuf[s0.frameLength:s0.frameLength+2])
		}
		s0.doVAD(activity)
		for n := 0; n < ctl.NChannelsInternal; n++ {
			st := &e.stateFxx[n]
			maxBits := ctl.MaxBits
			if totBlocks == 2 && currBlock == 0 {
				maxBits = maxBits * 3 / 5
			} else if totBlocks == 3 {
				if currBlock == 0 {
					maxBits = maxBits * 2 / 5
				} else if currBlock == 1 {
					maxBits = maxBits * 3 / 4
				}
			}
			useCBR := ctl.UseCBR && currBlock == totBlocks-1
			var channelRateBps int32
			if ctl.NChannelsInternal == 1 {
				channelRateBps = targetRateBps
			} else {
				channelRateBps = msTargetRatesBps[n]
				if n == 0 && msTargetRatesBps[1] > 0 {
					useCBR = false
					maxBits -= ctl.MaxBits / (totBlocks * 2)
				}
			}
			if channelRateBps > 0 {
				st.controlSNR(channelRateBps)
				var condCoding int
				if s0.nFramesEncoded-n <= 0 {
					condCoding = codeIndependently
				} else if n > 0 && e.prevDecodeOnlyMiddle != 0 {
					condCoding = codeIndepNoLTPScale
				} else {
					condCoding = codeConditionally
				}
				st.encodeFrame(nBytesOut, enc, condCoding, maxBits, useCBR)
			}
			st.controlledSinceLastPay = false
			st.inputBufIx = 0
			st.nFramesEncoded++
		}
		e.prevDecodeOnlyMiddle = e.sStereo.midOnlyFlags[s0.nFramesEncoded-1]
		if *nBytesOut > 0 && s0.nFramesEncoded == s0.nFramesPerPacket {
			flags := uint32(0)
			for n := 0; n < ctl.NChannelsInternal; n++ {
				st := &e.stateFxx[n]
				for i := 0; i < st.nFramesPerPacket; i++ {
					flags <<= 1
					flags |= uint32(st.vadFlags[i])
				}
				flags <<= 1
				flags |= uint32(st.lbrrFlag)
			}
			if !prefillFlag {
				enc.PatchInitialBits(flags, uint((s0.nFramesPerPacket+1)*ctl.NChannelsInternal))
			}
			if s0.inDTX && (ctl.NChannelsInternal == 1 || s1.inDTX) {
				*nBytesOut = 0
			}
			e.nBitsExceeded += int32(*nBytesOut * 8)
			e.nBitsExceeded -= int32(ctl.BitRate * ctl.PayloadSizeMs / 1000)
			e.nBitsExceeded = limit32(e.nBitsExceeded, 0, 10000)
			speechActThrForSwitchQ8 := smlawb(fixcf(0.05, 8), speechActThrSlopeQ24, e.timeSinceSwitchAllowedMs)
			if int32(s0.speechActivityQ8) < speechActThrForSwitchQ8 {
				e.allowBandwidthSwitch = true
				e.timeSinceSwitchAllowedMs = 0
			} else {
				e.allowBandwidthSwitch = false
				e.timeSinceSwitchAllowedMs += int32(ctl.PayloadSizeMs)
			}
		}
		if nSamplesIn == 0 {
			break
		}
		currBlock++
	}
	return nil
}

// resampleClipped runs r on in and writes as much of the output as fits in
// out. The output length follows r's own ratio, which may exceed out.
func (e *Encoder) resampleClipped(r *encResampler, out, in []int16) {
	if r.fsInKHz == 0 {
		return
	}
	need := (len(in)*r.fsOutKHz+r.fsInKHz-1)/r.fsInKHz + 8 // + rounding per batch
	if need <= len(out) {
		r.resample(out, in)
		return
	}
	if need > len(e.spill) {
		return // unreachable: in is at most 20 ms and fsOut at most 16 kHz
	}
	r.resample(e.spill[:need], in)
	copy(out, e.spill[:need])
}
