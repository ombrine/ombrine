// Encoder control: ports of libopus silk/check_control_input.c,
// init_encoder.c, control_codec.c, control_audio_bandwidth.c and
// control_SNR.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "errors"

// Encoder errors (the SILK_ENC_* codes of errors.h).
var (
	ErrEncFsNotSupported      = errors.New("silk: unsupported sampling rate configuration")
	ErrEncPacketSize          = errors.New("silk: unsupported packet size")
	ErrEncLossRate            = errors.New("silk: invalid packet loss percentage")
	ErrEncChannels            = errors.New("silk: invalid number of channels")
	ErrEncComplexity          = errors.New("silk: invalid complexity")
	ErrEncInputSamples        = errors.New("silk: invalid number of input samples")
	ErrEncBitRate             = errors.New("silk: invalid bitrate")
	ErrEncMaxBits             = errors.New("silk: invalid maxBits")
	errEncNotInitialized      = errors.New("silk: encoder not initialized")
	errEncResamplerConfigured = errors.New("silk: resampler setup failed")
)

func validInternalRate(r int) bool { return r == 8000 || r == 12000 || r == 16000 }

// checkControlInput is check_control_input, extended with the bounds that
// libopus guarantees through its callers (bitrate, maxBits).
func checkControlInput(c *EncControl) error {
	switch c.APISampleRate {
	case 8000, 12000, 16000, 24000, 32000, 44100, 48000:
	default:
		return ErrEncFsNotSupported
	}
	if !validInternalRate(c.DesiredInternalSampleRate) || !validInternalRate(c.MaxInternalSampleRate) ||
		!validInternalRate(c.MinInternalSampleRate) ||
		c.MinInternalSampleRate > c.DesiredInternalSampleRate ||
		c.MaxInternalSampleRate < c.DesiredInternalSampleRate ||
		c.MinInternalSampleRate > c.MaxInternalSampleRate {
		return ErrEncFsNotSupported
	}
	switch c.PayloadSizeMs {
	case 10, 20, 40, 60:
	default:
		return ErrEncPacketSize
	}
	if c.PacketLossPercentage < 0 || c.PacketLossPercentage > 100 {
		return ErrEncLossRate
	}
	if c.NChannelsAPI < 1 || c.NChannelsAPI > encNumChannels ||
		c.NChannelsInternal < 1 || c.NChannelsInternal > encNumChannels ||
		c.NChannelsInternal > c.NChannelsAPI {
		return ErrEncChannels
	}
	if c.Complexity < 0 || c.Complexity > 10 {
		return ErrEncComplexity
	}
	// Not checked by libopus, whose callers keep these in range; bounding
	// them keeps all intermediate arithmetic within 32 bits.
	if c.BitRate < 0 || c.BitRate > 10000000 {
		return ErrEncBitRate
	}
	if c.MaxBits < 0 || c.MaxBits > 1<<20 {
		return ErrEncMaxBits
	}
	return nil
}

// init is silk_init_encoder.
func (e *encChan) init() {
	*e = encChan{}
	e.variableHPSmth1Q15 = (lin2log(fixc(60, 16)) - 16<<7) << 8
	e.variableHPSmth2Q15 = e.variableHPSmth1Q15
	e.firstFrameAfterReset = true
	e.sVAD.init()
}

// controlEncoder is silk_control_encoder.
func (e *encChan) controlEncoder(enc *Encoder, c *EncControl, allowBWSwitch bool, channelNb, forceFsKHz int) error {
	e.useDTX = c.UseDTX
	e.useCBR = c.UseCBR
	e.apiFsHz = c.APISampleRate
	e.maxInternalFsHz = c.MaxInternalSampleRate
	e.minInternalFsHz = c.MinInternalSampleRate
	e.desiredInternalFsHz = c.DesiredInternalSampleRate
	e.useInBandFEC = c.UseInBandFEC
	e.nChannelsAPI = c.NChannelsAPI
	e.nChannelsInternal = c.NChannelsInternal
	e.allowBandwidthSwitch = allowBWSwitch
	e.channelNb = channelNb
	if e.controlledSinceLastPay && !e.prefillFlag {
		if e.apiFsHz != e.prevAPIFsHz && e.fsKHz > 0 {
			return e.setupResamplers(enc, e.fsKHz)
		}
		return nil
	}
	fsKHz := e.controlAudioBandwidth(c)
	if forceFsKHz != 0 {
		fsKHz = forceFsKHz
	}
	if err := e.setupResamplers(enc, fsKHz); err != nil {
		return err
	}
	e.setupFs(fsKHz, c.PayloadSizeMs)
	e.setupComplexity(c.Complexity)
	e.packetLossPerc = c.PacketLossPercentage
	e.setupLBRR(c)
	e.controlledSinceLastPay = true
	return nil
}

// setupResamplers is silk_setup_resamplers.
func (e *encChan) setupResamplers(enc *Encoder, fsKHz int) error {
	if e.fsKHz != fsKHz || e.prevAPIFsHz != e.apiFsHz {
		if e.fsKHz == 0 {
			if err := e.resampler.init(e.apiFsHz, fsKHz*1000, true); err != nil {
				return err
			}
		} else {
			bufLengthMs := (e.nbSubfr*5)<<1 + laShapeMs
			oldBufSamples := bufLengthMs * e.fsKHz
			tmp := &enc.tmpResampler
			if err := tmp.init(e.fsKHz*1000, e.apiFsHz); err != nil {
				return err
			}
			apiBufSamples := bufLengthMs * (e.apiFsHz / 1000)
			xAPI := enc.xBufAPI[:apiBufSamples]
			tmp.resample(xAPI, e.xBuf[:oldBufSamples])
			if err := e.resampler.init(e.apiFsHz, fsKHz*1000, true); err != nil {
				return err
			}
			e.resampler.resample(e.xBuf[:bufLengthMs*fsKHz], xAPI)
		}
	}
	e.prevAPIFsHz = e.apiFsHz
	return nil
}

// setupFs is silk_setup_fs (the packet size was validated already).
func (e *encChan) setupFs(fsKHz, packetSizeMs int) {
	if packetSizeMs != e.packetSizeMs {
		if packetSizeMs <= 10 {
			e.nFramesPerPacket = 1
			if packetSizeMs == 10 {
				e.nbSubfr = 2
			} else {
				e.nbSubfr = 1
			}
			e.frameLength = packetSizeMs * fsKHz
			e.pitchLPCWinLength = findPitchLPCWinMs2SF * fsKHz
			if e.fsKHz == 8 {
				e.pitchContourICDF = tPitch_contour_10_ms_NB_iCDF[:]
			} else {
				e.pitchContourICDF = tPitch_contour_10_ms_iCDF[:]
			}
		} else {
			e.nFramesPerPacket = packetSizeMs / 20
			e.nbSubfr = maxNbSubfr
			e.frameLength = 20 * fsKHz
			e.pitchLPCWinLength = findPitchLPCWinMs * fsKHz
			if e.fsKHz == 8 {
				e.pitchContourICDF = tPitch_contour_NB_iCDF[:]
			} else {
				e.pitchContourICDF = tPitch_contour_iCDF[:]
			}
		}
		e.packetSizeMs = packetSizeMs
		e.targetRateBps = 0
	}
	if e.fsKHz != fsKHz {
		e.sShape = shapeState{}
		e.sNSQ = nsqState{}
		e.prevNLSFqQ15 = [maxLPCOrder]int16{}
		e.sLP.inLPState = [2]int32{}
		e.inputBufIx = 0
		e.nFramesEncoded = 0
		e.targetRateBps = 0
		e.prevLag = 100
		e.firstFrameAfterReset = true
		e.sShape.lastGainIndex = 10
		e.sNSQ.lagPrev = 100
		e.sNSQ.prevGainQ16 = 65536
		e.prevSignalType = typeNoVoiceActivity
		e.fsKHz = fsKHz
		if e.fsKHz == 8 {
			if e.nbSubfr == maxNbSubfr {
				e.pitchContourICDF = tPitch_contour_NB_iCDF[:]
			} else {
				e.pitchContourICDF = tPitch_contour_10_ms_NB_iCDF[:]
			}
		} else {
			if e.nbSubfr == maxNbSubfr {
				e.pitchContourICDF = tPitch_contour_iCDF[:]
			} else {
				e.pitchContourICDF = tPitch_contour_10_ms_iCDF[:]
			}
		}
		if e.fsKHz == 8 || e.fsKHz == 12 {
			e.predictLPCOrder = minLPCOrder
			e.nlsfCB = &nlsfCBNBMB
		} else {
			e.predictLPCOrder = maxLPCOrder
			e.nlsfCB = &nlsfCBWB
		}
		e.subfrLength = subFrameLengthMs * fsKHz
		e.frameLength = e.subfrLength * e.nbSubfr
		e.ltpMemLength = ltpMemLengthMs * fsKHz
		e.laPitch = laPitchMs * fsKHz
		e.maxPitchLag = 18 * fsKHz
		if e.nbSubfr == maxNbSubfr {
			e.pitchLPCWinLength = findPitchLPCWinMs * fsKHz
		} else {
			e.pitchLPCWinLength = findPitchLPCWinMs2SF * fsKHz
		}
		switch e.fsKHz {
		case 16:
			e.pitchLagLowBitsICDF = tUniform8_iCDF[:]
		case 12:
			e.pitchLagLowBitsICDF = tUniform6_iCDF[:]
		default:
			e.pitchLagLowBitsICDF = tUniform4_iCDF[:]
		}
	}
}

// setupComplexity is silk_setup_complexity.
func (e *encChan) setupComplexity(complexity int) {
	warp := e.fsKHz * int(fixcf(0.015, 16))
	switch {
	case complexity < 1:
		e.pitchEstimationComplex = silkPEMinComplex
		e.pitchEstThresholdQ16 = fixc(0.8, 16)
		e.pitchEstimationLPCOrder = 6
		e.shapingLPCOrder = 12
		e.laShape = 3 * e.fsKHz
		e.nStatesDelayedDecision = 1
		e.useInterpolatedNLSFs = false
		e.nlsfMSVQSurvivors = 2
		e.warpingQ16 = 0
	case complexity < 2:
		e.pitchEstimationComplex = silkPEMidComplex
		e.pitchEstThresholdQ16 = fixc(0.76, 16)
		e.pitchEstimationLPCOrder = 8
		e.shapingLPCOrder = 14
		e.laShape = 5 * e.fsKHz
		e.nStatesDelayedDecision = 1
		e.useInterpolatedNLSFs = false
		e.nlsfMSVQSurvivors = 3
		e.warpingQ16 = 0
	case complexity < 3:
		e.pitchEstimationComplex = silkPEMinComplex
		e.pitchEstThresholdQ16 = fixc(0.8, 16)
		e.pitchEstimationLPCOrder = 6
		e.shapingLPCOrder = 12
		e.laShape = 3 * e.fsKHz
		e.nStatesDelayedDecision = 2
		e.useInterpolatedNLSFs = false
		e.nlsfMSVQSurvivors = 2
		e.warpingQ16 = 0
	case complexity < 4:
		e.pitchEstimationComplex = silkPEMidComplex
		e.pitchEstThresholdQ16 = fixc(0.76, 16)
		e.pitchEstimationLPCOrder = 8
		e.shapingLPCOrder = 14
		e.laShape = 5 * e.fsKHz
		e.nStatesDelayedDecision = 2
		e.useInterpolatedNLSFs = false
		e.nlsfMSVQSurvivors = 4
		e.warpingQ16 = 0
	case complexity < 6:
		e.pitchEstimationComplex = silkPEMidComplex
		e.pitchEstThresholdQ16 = fixc(0.74, 16)
		e.pitchEstimationLPCOrder = 10
		e.shapingLPCOrder = 16
		e.laShape = 5 * e.fsKHz
		e.nStatesDelayedDecision = 2
		e.useInterpolatedNLSFs = true
		e.nlsfMSVQSurvivors = 6
		e.warpingQ16 = warp
	case complexity < 8:
		e.pitchEstimationComplex = silkPEMidComplex
		e.pitchEstThresholdQ16 = fixc(0.72, 16)
		e.pitchEstimationLPCOrder = 12
		e.shapingLPCOrder = 20
		e.laShape = 5 * e.fsKHz
		e.nStatesDelayedDecision = 3
		e.useInterpolatedNLSFs = true
		e.nlsfMSVQSurvivors = 8
		e.warpingQ16 = warp
	default:
		e.pitchEstimationComplex = silkPEMaxComplex
		e.pitchEstThresholdQ16 = fixc(0.7, 16)
		e.pitchEstimationLPCOrder = 16
		e.shapingLPCOrder = 24
		e.laShape = 5 * e.fsKHz
		e.nStatesDelayedDecision = maxDelDecStates
		e.useInterpolatedNLSFs = true
		e.nlsfMSVQSurvivors = 16
		e.warpingQ16 = warp
	}
	e.pitchEstimationLPCOrder = min(e.pitchEstimationLPCOrder, e.predictLPCOrder)
	e.shapeWinLength = subFrameLengthMs*e.fsKHz + 2*e.laShape
	e.complexity = complexity
}

// setupLBRR is silk_setup_LBRR.
func (e *encChan) setupLBRR(c *EncControl) {
	prev := e.lbrrEnabled
	e.lbrrEnabled = c.LBRRCoded
	if e.lbrrEnabled {
		if !prev {
			e.lbrrGainIncreases = 7
		} else {
			e.lbrrGainIncreases = max(7-int(smulwb(int32(e.packetLossPerc), fixc(0.2, 16))), 3)
		}
	}
}

// controlAudioBandwidth is silk_control_audio_bandwidth.
func (e *encChan) controlAudioBandwidth(c *EncControl) int {
	origKHz := e.fsKHz
	if origKHz == 0 {
		origKHz = int(e.sLP.savedFsKHz)
	}
	fsKHz := origKHz
	fsHz := fsKHz * 1000
	if fsHz == 0 {
		fsHz = min(e.desiredInternalFsHz, e.apiFsHz)
		fsKHz = fsHz / 1000
	} else if fsHz > e.apiFsHz || fsHz > e.maxInternalFsHz || fsHz < e.minInternalFsHz {
		fsHz = e.apiFsHz
		fsHz = min(fsHz, e.maxInternalFsHz)
		fsHz = max(fsHz, e.minInternalFsHz)
		fsKHz = fsHz / 1000
	} else {
		if e.sLP.transitionFrameNo >= transitionFrames {
			e.sLP.mode = 0
		}
		if e.allowBandwidthSwitch || c.OpusCanSwitch {
			if origKHz*1000 > e.desiredInternalFsHz {
				if e.sLP.mode == 0 {
					e.sLP.transitionFrameNo = transitionFrames
					e.sLP.inLPState = [2]int32{}
				}
				if c.OpusCanSwitch {
					e.sLP.mode = 0
					if origKHz == 16 {
						fsKHz = 12
					} else {
						fsKHz = 8
					}
				} else if e.sLP.transitionFrameNo <= 0 {
					c.SwitchReady = true
					c.MaxBits -= c.MaxBits * 5 / (c.PayloadSizeMs + 5)
				} else {
					e.sLP.mode = -2
				}
			} else if origKHz*1000 < e.desiredInternalFsHz {
				if c.OpusCanSwitch {
					if origKHz == 8 {
						fsKHz = 12
					} else {
						fsKHz = 16
					}
					e.sLP.transitionFrameNo = 0
					e.sLP.inLPState = [2]int32{}
					e.sLP.mode = 1
				} else if e.sLP.mode == 0 {
					c.SwitchReady = true
					c.MaxBits -= c.MaxBits * 5 / (c.PayloadSizeMs + 5)
				} else {
					e.sLP.mode = 1
				}
			} else if e.sLP.mode < 0 {
				e.sLP.mode = 1
			}
		}
	}
	return fsKHz
}

// controlSNR is silk_control_SNR.
func (e *encChan) controlSNR(targetRateBps int32) {
	e.targetRateBps = int(targetRateBps)
	if e.nbSubfr == 2 {
		targetRateBps -= 2000 + int32(e.fsKHz/16)
	}
	var table []uint8
	switch e.fsKHz {
	case 8:
		table = targetRateNB21[:]
	case 12:
		table = targetRateMB21[:]
	default:
		table = targetRateWB21[:]
	}
	id := int((targetRateBps + 200) / 400)
	id = min(id-10, len(table)-1)
	if id <= 0 {
		e.snrDBQ7 = 0
	} else {
		e.snrDBQ7 = int(table[id]) * 21
	}
}

var targetRateNB21 = [...]uint8{
	0, 15, 39, 52, 61, 68, 74, 79, 84, 88, 92, 95, 99, 102, 105, 108,
	111, 114, 117, 119, 122, 124, 126, 129, 131, 133, 135, 137, 139, 142, 143, 145,
	147, 149, 151, 153, 155, 157, 158, 160, 162, 163, 165, 167, 168, 170, 171, 173,
	174, 176, 177, 179, 180, 182, 183, 185, 186, 187, 189, 190, 192, 193, 194, 196,
	197, 199, 200, 201, 203, 204, 205, 207, 208, 209, 211, 212, 213, 215, 216, 217,
	219, 220, 221, 223, 224, 225, 227, 228, 230, 231, 232, 234, 235, 236, 238, 239,
	241, 242, 243, 245, 246, 248, 249, 250, 252, 253, 255,
}

var targetRateMB21 = [...]uint8{
	0, 0, 28, 43, 52, 59, 65, 70, 74, 78, 81, 85, 87, 90, 93, 95,
	98, 100, 102, 105, 107, 109, 111, 113, 115, 116, 118, 120, 122, 123, 125, 127,
	128, 130, 131, 133, 134, 136, 137, 138, 140, 141, 143, 144, 145, 147, 148, 149,
	151, 152, 153, 154, 156, 157, 158, 159, 160, 162, 163, 164, 165, 166, 167, 168,
	169, 171, 172, 173, 174, 175, 176, 177, 178, 179, 180, 181, 182, 183, 184, 185,
	186, 187, 188, 188, 189, 190, 191, 192, 193, 194, 195, 196, 197, 198, 199, 200,
	201, 202, 203, 203, 204, 205, 206, 207, 208, 209, 210, 211, 212, 213, 214, 214,
	215, 216, 217, 218, 219, 220, 221, 222, 223, 224, 224, 225, 226, 227, 228, 229,
	230, 231, 232, 233, 234, 235, 236, 236, 237, 238, 239, 240, 241, 242, 243, 244,
	245, 246, 247, 248, 249, 250, 251, 252, 253, 254, 255,
}

var targetRateWB21 = [...]uint8{
	0, 0, 0, 8, 29, 41, 49, 56, 62, 66, 70, 74, 77, 80, 83, 86,
	88, 91, 93, 95, 97, 99, 101, 103, 105, 107, 108, 110, 112, 113, 115, 116,
	118, 119, 121, 122, 123, 125, 126, 127, 129, 130, 131, 132, 134, 135, 136, 137,
	138, 140, 141, 142, 143, 144, 145, 146, 147, 148, 149, 150, 151, 152, 153, 154,
	156, 157, 158, 159, 159, 160, 161, 162, 163, 164, 165, 166, 167, 168, 169, 170,
	171, 171, 172, 173, 174, 175, 176, 177, 177, 178, 179, 180, 181, 181, 182, 183,
	184, 185, 185, 186, 187, 188, 189, 189, 190, 191, 192, 192, 193, 194, 195, 195,
	196, 197, 198, 198, 199, 200, 200, 201, 202, 203, 203, 204, 205, 206, 206, 207,
	208, 209, 209, 210, 211, 211, 212, 213, 214, 214, 215, 216, 216, 217, 218, 219,
	219, 220, 221, 221, 222, 223, 224, 224, 225, 226, 226, 227, 228, 229, 229, 230,
	231, 232, 232, 233, 234, 234, 235, 236, 237, 237, 238, 239, 240, 240, 241, 242,
	243, 243, 244, 245, 246, 246, 247, 248, 249, 249, 250, 251, 252, 253, 255,
}
