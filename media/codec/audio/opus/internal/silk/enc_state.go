// SILK encoder state: ports of the encoder parts of libopus silk/structs.h,
// silk/fixed/structs_FIX.h, define.h and tuning_parameters.h (fixed-point
// build).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

const (
	encNumChannels          = 2
	maxAPIFsKHz             = 48
	laPitchMs               = 2
	laPitchMax              = laPitchMs * maxFsKHz
	maxFindPitchLPCOrder    = 16
	findPitchLPCWinMs       = 20 + laPitchMs<<1
	findPitchLPCWinMs2SF    = 10 + laPitchMs<<1
	findPitchLPCWinMax      = findPitchLPCWinMs * maxFsKHz
	laShapeMs               = 5
	laShapeMax              = laShapeMs * maxFsKHz
	shapeLPCWinMax          = 15 * maxFsKHz
	maxShapeLPCOrder        = 24
	harmShapeFIRTaps        = 3
	maxDelDecStates         = 4
	ltpBufLength            = 512
	ltpMask                 = ltpBufLength - 1
	decisionDelay           = 40
	nsqLPCBufLength         = maxLPCOrder
	vadNBands               = 4
	vadInternalSubframesLg2 = 2
	vadInternalSubframes    = 1 << vadInternalSubframesLg2
	vadNoiseLevelSmoothQ16  = 1024
	vadNoiseLevelsBias      = 50
	vadNegativeOffsetQ5     = 128
	vadSNRFactorQ16         = 45000
	vadSNRSmoothCoefQ18     = 4096
	nlsfWQ                  = 2
	nlsfVQMaxVectors        = 32
	nlsfQuantMaxAmpExt      = 10
	nlsfQuantDelDecStatesL2 = 2
	nlsfQuantDelDecStates   = 1 << nlsfQuantDelDecStatesL2
	transitionTimeMs        = 5120
	transitionNB            = 3
	transitionNA            = 2
	transitionIntNum        = 5
	transitionFrames        = transitionTimeMs / (subFrameLengthMs * maxNbSubfr)
	nbSpeechFramesBeforeDTX = 10
	maxConsecutiveDTX       = 20
	maxMatrixSize           = maxLPCOrder
	nbLTPCbks               = 3
	bitreservoirDecayTimeMs = 500
	maxBandwidthSwitchDelay = 5000
	maxSumLogGainDB         = 250.0
	minQGainDB              = 2
	maxQGainDB              = 88
	stereoQuantTabSize      = 16
	stereoQuantSubSteps     = 5
	offsetVLQ10             = 32
	offsetVHQ10             = 100
	offsetUVLQ10            = 100
	offsetUVHQ10            = 240
	vadNoActivity           = 0
	peMaxNbSubfr            = 4
	peMaxFsKHz              = 16
	peSubfrLengthMs         = 5
	peLTPMemLengthMs        = 4 * peSubfrLengthMs
	peMaxFrameLengthMs      = peLTPMemLengthMs + peMaxNbSubfr*peSubfrLengthMs
	peMaxFrameLength        = peMaxFrameLengthMs * peMaxFsKHz
	peMaxFrameLengthSt1     = peMaxFrameLength >> 2
	peMaxFrameLengthSt2     = peMaxFrameLength >> 1
	peMaxLag                = peMaxLagMs * peMaxFsKHz
	peMinLag                = peMinLagMs * peMaxFsKHz
	peDSrchLength           = 24
	peNbStage3Lags          = 5
	peNbCbksStage2          = 3
	peNbCbksStage2Ext       = 11
	peNbCbksStage3Max       = 34
	peNbCbksStage3Mid       = 24
	peNbCbksStage3Min       = 16
	peNbCbksStage310ms      = 12
	peNbCbksStage210ms      = 3
	silkPEMinComplex        = 0
	silkPEMidComplex        = 1
	silkPEMaxComplex        = 2
)

// fixc is SILK_FIX_CONST for a double constant: (opus_int32)(c*2^q + 0.5).
func fixc(c float64, q uint) int32 {
	return int32(float64(c*float64(int64(1)<<q)) + 0.5)
}

// fixcf is SILK_FIX_CONST for a float (f-suffixed) constant: the product is
// formed in single precision, the rounding offset in double.
func fixcf(c float32, q uint) int32 {
	return int32(float64(float32(c*float32(int64(1)<<q))) + 0.5)
}

// nsqState is silk_nsq_state.
type nsqState struct {
	xq            [2 * maxFrameLength]int16
	sLTPShpQ14    [2 * maxFrameLength]int32
	sLPCQ14       [maxSubFrameLength + nsqLPCBufLength]int32
	sAR2Q14       [maxShapeLPCOrder]int32
	sLFARShpQ14   int32
	sDiffShpQ14   int32
	lagPrev       int
	sLTPBufIdx    int
	sLTPShpBufIdx int
	randSeed      int32
	prevGainQ16   int32
	rewhiteFlag   int
}

// vadState is silk_VAD_state.
type vadState struct {
	anaState       [2]int32
	anaState1      [2]int32
	anaState2      [2]int32
	xnrgSubfr      [vadNBands]int32
	nrgRatioSmthQ8 [vadNBands]int32
	hpState        int16
	nl             [vadNBands]int32
	invNL          [vadNBands]int32
	noiseLevelBias [vadNBands]int32
	counter        int32
}

// lpState is silk_LP_state.
type lpState struct {
	inLPState         [2]int32
	transitionFrameNo int32
	mode              int
	savedFsKHz        int32
}

// shapeState is silk_shape_state_FIX.
type shapeState struct {
	lastGainIndex      int8
	harmBoostSmthQ16   int32
	harmShapeGainSmQ16 int32
	tiltSmthQ16        int32
}

// encChan is silk_encoder_state_FIX (with its sCmn silk_encoder_state
// flattened in).
type encChan struct {
	inHPState               [2]int32
	variableHPSmth1Q15      int32
	variableHPSmth2Q15      int32
	sLP                     lpState
	sVAD                    vadState
	sNSQ                    nsqState
	prevNLSFqQ15            [maxLPCOrder]int16
	speechActivityQ8        int
	allowBandwidthSwitch    bool
	lbrrPrevLastGainIndex   int8
	prevSignalType          int8
	prevLag                 int
	pitchLPCWinLength       int
	maxPitchLag             int
	apiFsHz                 int
	prevAPIFsHz             int
	maxInternalFsHz         int
	minInternalFsHz         int
	desiredInternalFsHz     int
	fsKHz                   int
	nbSubfr                 int
	frameLength             int
	subfrLength             int
	ltpMemLength            int
	laPitch                 int
	laShape                 int
	shapeWinLength          int
	targetRateBps           int
	packetSizeMs            int
	packetLossPerc          int
	frameCounter            int32
	complexity              int
	nStatesDelayedDecision  int
	useInterpolatedNLSFs    bool
	shapingLPCOrder         int
	predictLPCOrder         int
	pitchEstimationComplex  int
	pitchEstimationLPCOrder int
	pitchEstThresholdQ16    int32
	sumLogGainQ7            int32
	nlsfMSVQSurvivors       int
	firstFrameAfterReset    bool
	controlledSinceLastPay  bool
	warpingQ16              int
	useCBR                  bool
	prefillFlag             bool
	pitchLagLowBitsICDF     []uint8
	pitchContourICDF        []uint8
	nlsfCB                  *nlsfCB
	inputQualityBandsQ15    [vadNBands]int
	inputTiltQ15            int
	snrDBQ7                 int
	vadFlags                [maxFramesPerPacket]int8
	lbrrFlag                int8
	lbrrFlags               [maxFramesPerPacket]int
	indices                 sideInfoIndices
	pulses                  [maxFrameLength]int8
	inputBuf                [maxFrameLength + 2]int16
	inputBufIx              int
	nFramesPerPacket        int
	nFramesEncoded          int
	nChannelsAPI            int
	nChannelsInternal       int
	channelNb               int
	framesSinceOnset        int
	ecPrevSignalType        int
	ecPrevLagIndex          int16
	resampler               encResampler
	useDTX                  bool
	inDTX                   bool
	noSpeechCounter         int
	useInBandFEC            bool
	lbrrEnabled             bool
	lbrrGainIncreases       int
	indicesLBRR             [maxFramesPerPacket]sideInfoIndices
	pulsesLBRR              [maxFramesPerPacket][maxFrameLength]int8

	// silk_encoder_state_FIX fields
	sShape     shapeState
	xBuf       [2*maxFrameLength + laShapeMax]int16
	ltpCorrQ15 int
	resNrgSmth int32

	scr encScratch
}

// encCtrl is silk_encoder_control_FIX.
type encCtrl struct {
	gainsQ16          [maxNbSubfr]int32
	predCoefQ12       [2][maxLPCOrder]int16
	ltpCoefQ14        [ltpOrder * maxNbSubfr]int16
	ltpScaleQ14       int
	pitchL            [maxNbSubfr]int
	arQ13             [maxNbSubfr * maxShapeLPCOrder]int16
	lfShpQ14          [maxNbSubfr]int32
	tiltQ14           [maxNbSubfr]int
	harmShapeGainQ14  [maxNbSubfr]int
	lambdaQ10         int
	inputQualityQ14   int
	codingQualityQ14  int
	predGainQ16       int32
	ltpPredCodGainQ7  int
	resNrg            [maxNbSubfr]int32
	resNrgQ           [maxNbSubfr]int
	gainsUnqQ16       [maxNbSubfr]int32
	lastGainIndexPrev int8
}

// stereoEncState is stereo_enc_state.
type stereoEncState struct {
	predPrevQ13   [2]int16
	sMid          [2]int16
	sSide         [2]int16
	midSideAmpQ0  [4]int32
	smthWidthQ14  int16
	widthPrevQ14  int16
	silentSideLen int16
	predIx        [maxFramesPerPacket][2][3]int8
	midOnlyFlags  [maxFramesPerPacket]int8
}

// nlsfEncTables returns the encoder-only fields of a codebook
// (invQuantStepSize_Q6, ec_Rates_Q5).
func nlsfEncTables(cb *nlsfCB) (invQStepQ6 int16, ratesQ5 []uint8) {
	if cb == &nlsfCBWB {
		return 427, tNLSF_CB2_BITS_WB_Q5[:] // SILK_FIX_CONST(1.0/0.15, 6)
	}
	return 356, tNLSF_CB2_BITS_NB_MB_Q5[:] // SILK_FIX_CONST(1.0/0.18, 6)
}

func b2i8(b bool) int8 {
	if b {
		return 1
	}
	return 0
}
