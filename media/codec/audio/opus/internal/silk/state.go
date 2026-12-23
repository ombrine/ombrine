// Decoder state: ports of libopus silk/structs.h (decoder parts),
// init_decoder.c and decoder_set_fs.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

const (
	maxFramesPerPacket   = 3
	maxFsKHz             = 16
	typeNoVoiceActivity  = 0
	typeUnvoiced         = 1
	typeVoiced           = 2
	codeIndependently    = 0
	codeIndepNoLTPScale  = 1
	codeConditionally    = 2
	maxNbSubfr           = 4
	ltpMemLengthMs       = 20
	subFrameLengthMs     = 5
	maxSubFrameLength    = subFrameLengthMs * maxFsKHz
	maxFrameLength       = 4 * maxSubFrameLength
	maxLtpMemLength      = ltpMemLengthMs * maxFsKHz
	nLevelsQGain         = 64
	maxDeltaGainQuant    = 36
	minDeltaGainQuant    = -4
	quantLevelAdjustQ10  = 80
	maxLPCStabilizeIters = 16
	maxLPCOrder          = 16
	minLPCOrder          = 10
	ltpOrder             = 5
	shellFrameLength     = 16
	log2ShellFrameLength = 4
	maxNbShellBlocks     = maxFrameLength / shellFrameLength
	nRateLevels          = 10
	silkMaxPulses        = 16
	nlsfQuantMaxAmp      = 4
	bweAfterLossQ16      = 63570
	cngBufMaskMax        = 255
	cngGainSmthQ16       = 4634
	cngGainSmthThreshQ16 = 46396
	cngNLSFSmthQ16       = 16348
	peMaxLagMs           = 18
	peMinLagMs           = 2
	stereoInterpLenMs    = 8
)

type sideInfoIndices struct {
	gainsIndices     [maxNbSubfr]int8
	ltpIndex         [maxNbSubfr]int8
	nlsfIndices      [maxLPCOrder + 1]int8
	lagIndex         int16
	contourIndex     int8
	signalType       int8
	quantOffsetType  int8
	nlsfInterpCoefQ2 int8
	perIndex         int8
	ltpScaleIndex    int8
	seed             int8
}

// plcState is silk_PLC_struct.
type plcState struct {
	pitchLQ8        int32
	ltpCoefQ14      [ltpOrder]int16
	prevLPCQ12      [maxLPCOrder]int16
	lastFrameLost   bool
	randSeed        int32
	randScaleQ14    int16
	concEnergy      int32
	concEnergyShift int
	prevLTPScaleQ14 int16
	prevGainQ16     [2]int32
	fsKHz           int
	nbSubfr         int
	subfrLength     int
}

// cngState is silk_CNG_struct.
type cngState struct {
	excBufQ14   [maxFrameLength]int32
	smthNLSFQ15 [maxLPCOrder]int16
	synthState  [maxLPCOrder]int32
	smthGainQ16 int32
	randSeed    int32
	fsKHz       int
}

// chanState is silk_decoder_state.
type chanState struct {
	// Fields from prevGainQ16 on are reset by reset (SILK_DECODER_STATE_RESET_START).
	prevGainQ16          int32
	excQ14               [maxFrameLength]int32
	sLPCQ14Buf           [maxLPCOrder]int32
	outBuf               [maxFrameLength + 2*maxSubFrameLength]int16
	lagPrev              int
	lastGainIndex        int8
	fsKHz                int
	fsAPIHz              int
	nbSubfr              int
	frameLength          int
	subfrLength          int
	ltpMemLength         int
	lpcOrder             int
	prevNLSFQ15          [maxLPCOrder]int16
	firstFrameAfterReset bool
	pitchLagLowBitsICDF  []uint8
	pitchContourICDF     []uint8
	nFramesDecoded       int
	nFramesPerPacket     int
	ecPrevSignalType     int
	ecPrevLagIndex       int16
	vadFlags             [maxFramesPerPacket]int
	lbrrFlag             int
	lbrrFlags            [maxFramesPerPacket]int
	resampler            resamplerState
	nlsfCB               *nlsfCB
	indices              sideInfoIndices
	cng                  cngState
	lossCnt              int
	prevSignalType       int
	plc                  plcState
}

// decCtrl is silk_decoder_control.
type decCtrl struct {
	pitchL      [maxNbSubfr]int
	gainsQ16    [maxNbSubfr]int32
	predCoefQ12 [2][maxLPCOrder]int16
	ltpCoefQ14  [ltpOrder * maxNbSubfr]int16
	ltpScaleQ14 int32
}

// reset is silk_reset_decoder.
func (s *chanState) reset() {
	*s = chanState{}
	s.firstFrameAfterReset = true
	s.prevGainQ16 = 65536
	s.cngReset()
	s.plcReset()
}

// init is silk_init_decoder.
func (s *chanState) init() { s.reset() }

// setFs is silk_decoder_set_fs.
func (s *chanState) setFs(fsKHz, fsAPIHz int) error {
	var err error
	s.subfrLength = subFrameLengthMs * fsKHz
	frameLength := s.nbSubfr * s.subfrLength
	if s.fsKHz != fsKHz || s.fsAPIHz != fsAPIHz {
		err = s.resampler.init(fsKHz*1000, fsAPIHz)
		s.fsAPIHz = fsAPIHz
	}
	if s.fsKHz != fsKHz || frameLength != s.frameLength {
		if fsKHz == 8 {
			if s.nbSubfr == maxNbSubfr {
				s.pitchContourICDF = tPitch_contour_NB_iCDF[:]
			} else {
				s.pitchContourICDF = tPitch_contour_10_ms_NB_iCDF[:]
			}
		} else {
			if s.nbSubfr == maxNbSubfr {
				s.pitchContourICDF = tPitch_contour_iCDF[:]
			} else {
				s.pitchContourICDF = tPitch_contour_10_ms_iCDF[:]
			}
		}
		if s.fsKHz != fsKHz {
			s.ltpMemLength = ltpMemLengthMs * fsKHz
			if fsKHz == 8 || fsKHz == 12 {
				s.lpcOrder = minLPCOrder
				s.nlsfCB = &nlsfCBNBMB
			} else {
				s.lpcOrder = maxLPCOrder
				s.nlsfCB = &nlsfCBWB
			}
			switch fsKHz {
			case 16:
				s.pitchLagLowBitsICDF = tUniform8_iCDF[:]
			case 12:
				s.pitchLagLowBitsICDF = tUniform6_iCDF[:]
			default:
				s.pitchLagLowBitsICDF = tUniform4_iCDF[:]
			}
			s.firstFrameAfterReset = true
			s.lagPrev = 100
			s.lastGainIndex = 10
			s.prevSignalType = typeNoVoiceActivity
			s.outBuf = [len(s.outBuf)]int16{}
			s.sLPCQ14Buf = [maxLPCOrder]int32{}
		}
		s.fsKHz = fsKHz
		s.frameLength = frameLength
	}
	return err
}
