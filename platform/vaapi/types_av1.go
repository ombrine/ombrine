package vaapi

// Mirrors of va/va_dec_av1.h (libva 2.x; Copyright (c) 2019 Intel
// Corporation, MIT licence, see doc.go). Checked by layout_test.go.

// vaSegmentationStructAV1 is VASegmentationStructAV1.
type vaSegmentationStructAV1 struct {
	SegmentInfoFields uint32 // bit 0 enabled, 1 update_map, 2 temporal_update, 3 update_data
	FeatureData       [8][8]int16
	FeatureMask       [8]uint8
	Reserved          [4]uint32
}

// vaFilmGrainStructAV1 is VAFilmGrainStructAV1.
type vaFilmGrainStructAV1 struct {
	FilmGrainInfoFields uint32
	GrainSeed           uint16
	NumYPoints          uint8
	PointYValue         [14]uint8
	PointYScaling       [14]uint8
	NumCbPoints         uint8
	PointCbValue        [10]uint8
	PointCbScaling      [10]uint8
	NumCrPoints         uint8
	PointCrValue        [10]uint8
	PointCrScaling      [10]uint8
	ArCoeffsY           [24]int8
	ArCoeffsCb          [25]int8
	ArCoeffsCr          [25]int8
	CbMult              uint8
	CbLumaMult          uint8
	CbOffset            uint16
	CrMult              uint8
	CrLumaMult          uint8
	CrOffset            uint16
	Reserved            [4]uint32
}

// Bit positions in vaFilmGrainStructAV1.FilmGrainInfoFields.
const (
	av1GrainApply                 = 0
	av1GrainChromaScalingFromLuma = 1
	av1GrainScalingMinus8         = 2 // 2 bits
	av1GrainArCoeffLag            = 4 // 2 bits
	av1GrainArCoeffShiftMinus6    = 6 // 2 bits
	av1GrainScaleShift            = 8 // 2 bits
	av1GrainOverlap               = 10
	av1GrainClipToRestricted      = 11
)

// vaWarpedMotionParamsAV1 is VAWarpedMotionParamsAV1.
type vaWarpedMotionParamsAV1 struct {
	WMType   int32
	WMMat    [8]int32
	Invalid  uint8
	Reserved [4]uint32
}

// vaDecPictureParameterBufferAV1 is VADecPictureParameterBufferAV1.
type vaDecPictureParameterBufferAV1 struct {
	Profile                        uint8
	OrderHintBitsMinus1            uint8
	BitDepthIdx                    uint8
	MatrixCoefficients             uint8
	SeqInfoFields                  uint32
	CurrentFrame                   uint32
	CurrentDisplayPicture          uint32
	AnchorFramesNum                uint8
	AnchorFramesList               uintptr // VASurfaceID*: always NULL (large scale tile only)
	FrameWidthMinus1               uint16
	FrameHeightMinus1              uint16
	OutputFrameWidthInTilesMinus1  uint16
	OutputFrameHeightInTilesMinus1 uint16
	RefFrameMap                    [8]uint32
	RefFrameIdx                    [7]uint8
	PrimaryRefFrame                uint8
	OrderHint                      uint8
	SegInfo                        vaSegmentationStructAV1
	FilmGrainInfo                  vaFilmGrainStructAV1
	TileCols                       uint8
	TileRows                       uint8
	WidthInSbsMinus1               [63]uint16
	HeightInSbsMinus1              [63]uint16
	TileCountMinus1                uint16
	ContextUpdateTileID            uint16
	PicInfoFields                  uint32
	SuperresScaleDenominator       uint8
	InterpFilter                   uint8
	FilterLevel                    [2]uint8
	FilterLevelU                   uint8
	FilterLevelV                   uint8
	LoopFilterInfoFields           uint8 // bits 0-2 sharpness, 3 mode_ref_delta_enabled, 4 mode_ref_delta_update
	RefDeltas                      [8]int8
	ModeDeltas                     [2]int8
	BaseQIndex                     uint8
	YDcDeltaQ                      int8
	UDcDeltaQ                      int8
	UAcDeltaQ                      int8
	VDcDeltaQ                      int8
	VAcDeltaQ                      int8
	QMatrixFields                  uint16 // bit 0 using_qmatrix, 1-4 qm_y, 5-8 qm_u, 9-12 qm_v
	ModeControlFields              uint32
	CdefDampingMinus3              uint8
	CdefBits                       uint8
	CdefYStrengths                 [8]uint8
	CdefUVStrengths                [8]uint8
	LoopRestorationFields          uint16
	WM                             [7]vaWarpedMotionParamsAV1
	Reserved                       [8]uint32
}

// Bit positions in vaDecPictureParameterBufferAV1.SeqInfoFields.
const (
	av1SeqStillPicture         = 0
	av1SeqUse128x128SB         = 1
	av1SeqEnableFilterIntra    = 2
	av1SeqEnableIntraEdge      = 3
	av1SeqEnableInterintraComp = 4
	av1SeqEnableMaskedComp     = 5
	av1SeqEnableDualFilter     = 6
	av1SeqEnableOrderHint      = 7
	av1SeqEnableJntComp        = 8
	av1SeqEnableCdef           = 9
	av1SeqMonoChrome           = 10
	av1SeqColorRange           = 11
	av1SeqSubsamplingX         = 12
	av1SeqSubsamplingY         = 13
	av1SeqChromaSamplePosition = 14
	av1SeqFilmGrainPresent     = 15
)

// Bit positions in vaDecPictureParameterBufferAV1.PicInfoFields.
const (
	av1PicFrameType              = 0 // 2 bits
	av1PicShowFrame              = 2
	av1PicShowableFrame          = 3
	av1PicErrorResilient         = 4
	av1PicDisableCdfUpdate       = 5
	av1PicAllowScreenContent     = 6
	av1PicForceIntegerMV         = 7
	av1PicAllowIntrabc           = 8
	av1PicUseSuperres            = 9
	av1PicAllowHighPrecisionMV   = 10
	av1PicIsMotionModeSwitchable = 11
	av1PicUseRefFrameMvs         = 12
	av1PicDisableFrameEndCdf     = 13
	av1PicUniformTileSpacing     = 14
	av1PicAllowWarpedMotion      = 15
	av1PicLargeScaleTile         = 16
)

// Bit positions in vaDecPictureParameterBufferAV1.ModeControlFields.
const (
	av1ModeDeltaQPresent    = 0
	av1ModeLog2DeltaQRes    = 1 // 2 bits
	av1ModeDeltaLfPresent   = 3
	av1ModeLog2DeltaLfRes   = 4 // 2 bits
	av1ModeDeltaLfMulti     = 6
	av1ModeTxMode           = 7 // 2 bits
	av1ModeReferenceSelect  = 9
	av1ModeReducedTxSetUsed = 10
	av1ModeSkipModePresent  = 11
)

// vaSliceParameterBufferAV1 is VASliceParameterBufferAV1 (one per tile).
type vaSliceParameterBufferAV1 struct {
	SliceDataSize     uint32
	SliceDataOffset   uint32
	SliceDataFlag     uint32
	TileRow           uint16
	TileColumn        uint16
	TGStart           uint16
	TGEnd             uint16
	AnchorFrameIdx    uint8
	TileIdxInTileList uint16
	Reserved          [4]uint32
}
