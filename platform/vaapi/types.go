package vaapi

import "unsafe"

// Mirrors of the libva 2.x ABI (va/va.h, va/va_enc_h264.h; libva is
// Copyright (c) 2007-2024 Intel Corporation, MIT licence, see doc.go).
// Field order and types follow the C headers exactly. Go lays out these
// fixed-size integer fields like the C ABI on every supported platform
// (amd64, arm64), which layout_test.go checks against offsets printed by
// a C compiler. C bitfield unions are represented by their uint32
// "value" member; the bit positions are the constants below (GCC/Clang
// allocate bitfields from the least significant bit).

// VAStatus codes (subset).
const (
	statusSuccess           = 0x00
	statusOperationFailed   = 0x01
	statusAllocationFailed  = 0x02
	statusUnsupportedProf   = 0x0c
	statusUnsupportedEntry  = 0x0d
	statusSurfaceBusy       = 0x0e
	statusTimedOut          = 0x26
	statusUnimplemented     = 0x14
	statusSurfaceInDisplay  = 0x15
	statusDecodingError     = 0x17
	statusEncodingError     = 0x18
	statusInvalidParameter  = 0x12
	statusMaxNumExceeded    = 0x1d
	statusUnsupportedRTFmt  = 0x10
	statusUnsupportedBufTyp = 0x11
)

// Profiles (VAProfile).
const (
	ProfileNone                = -1
	ProfileH264Main            = 6
	ProfileH264High            = 7
	ProfileJPEGBaseline        = 12
	ProfileH264ConstrainedBase = 13
	ProfileVP8Version0_3       = 14
	ProfileHEVCMain            = 17
	ProfileHEVCMain10          = 18
	ProfileVP9Profile0         = 19
	ProfileVP9Profile1         = 20
	ProfileVP9Profile2         = 21
	ProfileVP9Profile3         = 22
	ProfileAV1Profile0         = 32
	ProfileAV1Profile1         = 33
	ProfileH264High10          = 36
	maxProfileValue            = 64
	maxEntrypointValue         = 32
	maxImageFormats            = 64
	maxConfigAttribs           = 128
	maxSurfaceAttribs          = 64
	maxProfilesQueried         = 128
	maxEntrypointsQueried      = 32
	maxCodedSegments           = 1024
	maxCodedSegmentBytes       = 64 << 20
)

// Entrypoints (VAEntrypoint).
const (
	EntrypointVLD        = 1
	EntrypointEncSlice   = 6
	EntrypointEncPic     = 7
	EntrypointEncSliceLP = 8
	EntrypointVideoProc  = 10
)

// Config attribute types (VAConfigAttribType).
const (
	attribRTFormat          = 0
	attribRateControl       = 5
	attribDecSliceMode      = 6
	attribEncPackedHeaders  = 10
	attribEncMaxRefFrames   = 13
	attribEncMaxSlices      = 14
	attribEncSliceStructure = 15
	attribMaxPictureWidth   = 18
	attribMaxPictureHeight  = 19
	attribEncQualityRange   = 21
	attribNotSupported      = 0x80000000
)

// Render target formats, rate control modes, packed header flags.
const (
	rtFormatYUV420    = 0x00000001
	rtFormatYUV420_10 = 0x00000100

	rcNone = 0x01
	rcCBR  = 0x02
	rcVBR  = 0x04
	rcCQP  = 0x10

	packedHeaderNone     = 0x0
	packedHeaderSequence = 0x1
	packedHeaderPicture  = 0x2
	packedHeaderSlice    = 0x4
	packedHeaderMisc     = 0x8
	packedHeaderRaw      = 0x10

	encPackedHeaderSequence = 1 // VAEncPackedHeaderType
	encPackedHeaderPicture  = 2
	encPackedHeaderSlice    = 3
	encPackedHeaderRaw      = 4
)

// Image fourccs.
const (
	fourccNV12 = 0x3231564E
	fourccI420 = 0x30323449
	fourccYV12 = 0x32315659
	fourccP010 = 0x30313050
)

// Buffer types (VABufferType).
const (
	bufPictureParameter     = 0
	bufIQMatrix             = 1
	bufSliceParameter       = 4
	bufSliceData            = 5
	bufProbability          = 13
	bufEncCoded             = 21
	bufEncSequenceParameter = 22
	bufEncPictureParameter  = 23
	bufEncSliceParameter    = 24
	bufEncPackedHeaderParam = 25
	bufEncPackedHeaderData  = 26
	bufEncMiscParameter     = 27
)

// Misc encoder parameter types (VAEncMiscParameterType).
const (
	miscFrameRate      = 0
	miscRateControl    = 1
	miscHRD            = 5
	miscTemporalLayers = 12
)

const (
	invalidID        = 0xffffffff
	progressive      = 0x1 // vaCreateContext flag
	sliceDataFlagAll = 0x00

	picH264Invalid     = 0x01
	picH264TopField    = 0x02
	picH264BottomField = 0x04
	picH264ShortTerm   = 0x08
	picH264LongTerm    = 0x10

	codedBufStatusAvgQPMask = 0xff
)

// vaConfigAttrib is VAConfigAttrib.
type vaConfigAttrib struct {
	Type  int32
	Value uint32
}

// vaImageFormat is VAImageFormat.
type vaImageFormat struct {
	Fourcc       uint32
	ByteOrder    uint32
	BitsPerPixel uint32
	Depth        uint32
	RedMask      uint32
	GreenMask    uint32
	BlueMask     uint32
	AlphaMask    uint32
	Reserved     [4]uint32
}

// vaImage is VAImage.
type vaImage struct {
	ImageID           uint32
	Format            vaImageFormat
	Buf               uint32
	Width, Height     uint16
	DataSize          uint32
	NumPlanes         uint32
	Pitches           [3]uint32
	Offsets           [3]uint32
	NumPaletteEntries int32
	EntryBytes        int32
	ComponentOrder    [4]int8
	Reserved          [4]uint32
}

// vaCodedBufferSegment is VACodedBufferSegment.
type vaCodedBufferSegment struct {
	Size      uint32
	BitOffset uint32
	Status    uint32
	Reserved  uint32
	Buf       unsafe.Pointer
	Next      unsafe.Pointer
	Reserved2 [4]uint32
}

// vaPictureH264 is VAPictureH264.
type vaPictureH264 struct {
	PictureID           uint32
	FrameIdx            uint32
	Flags               uint32
	TopFieldOrderCnt    int32
	BottomFieldOrderCnt int32
	Reserved            [4]uint32
}

// vaPictureParameterBufferH264 is VAPictureParameterBufferH264.
type vaPictureParameterBufferH264 struct {
	CurrPic                    vaPictureH264
	ReferenceFrames            [16]vaPictureH264
	PictureWidthInMbsMinus1    uint16
	PictureHeightInMbsMinus1   uint16
	BitDepthLumaMinus8         uint8
	BitDepthChromaMinus8       uint8
	NumRefFrames               uint8
	SeqFields                  uint32
	NumSliceGroupsMinus1       uint8
	SliceGroupMapType          uint8
	SliceGroupChangeRateMinus1 uint16
	PicInitQPMinus26           int8
	PicInitQSMinus26           int8
	ChromaQPIndexOffset        int8
	SecondChromaQPIndexOffset  int8
	PicFields                  uint32
	FrameNum                   uint16
	Reserved                   [8]uint32
}

// Bit positions in vaPictureParameterBufferH264.SeqFields.
const (
	h264SeqChromaFormatIdc    = 0 // 2 bits
	h264SeqSeparateColour     = 2
	h264SeqGapsAllowed        = 3
	h264SeqFrameMbsOnly       = 4
	h264SeqMbAdaptiveFF       = 5
	h264SeqDirect8x8          = 6
	h264SeqMinLumaBiPred8x8   = 7
	h264SeqLog2MaxFrameNumM4  = 8  // 4 bits
	h264SeqPOCType            = 12 // 2 bits
	h264SeqLog2MaxPOCLsbM4    = 14 // 4 bits
	h264SeqDeltaPOCAlwaysZero = 18
)

// Bit positions in vaPictureParameterBufferH264.PicFields.
const (
	h264PicEntropyCoding     = 0
	h264PicWeightedPred      = 1
	h264PicWeightedBipredIdc = 2 // 2 bits
	h264PicTransform8x8      = 4
	h264PicFieldPic          = 5
	h264PicConstrainedIntra  = 6
	h264PicPOCPresent        = 7
	h264PicDeblockingCtrl    = 8
	h264PicRedundantPicCnt   = 9
	h264PicReference         = 10
)

// vaIQMatrixBufferH264 is VAIQMatrixBufferH264.
type vaIQMatrixBufferH264 struct {
	ScalingList4x4 [6][16]uint8
	ScalingList8x8 [2][64]uint8
	Reserved       [4]uint32
}

// vaSliceParameterBufferH264 is VASliceParameterBufferH264.
type vaSliceParameterBufferH264 struct {
	SliceDataSize              uint32
	SliceDataOffset            uint32
	SliceDataFlag              uint32
	SliceDataBitOffset         uint16
	FirstMbInSlice             uint16
	SliceType                  uint8
	DirectSpatialMvPredFlag    uint8
	NumRefIdxL0ActiveMinus1    uint8
	NumRefIdxL1ActiveMinus1    uint8
	CabacInitIdc               uint8
	SliceQPDelta               int8
	DisableDeblockingFilterIdc uint8
	SliceAlphaC0OffsetDiv2     int8
	SliceBetaOffsetDiv2        int8
	RefPicList0                [32]vaPictureH264
	RefPicList1                [32]vaPictureH264
	LumaLog2WeightDenom        uint8
	ChromaLog2WeightDenom      uint8
	LumaWeightL0Flag           uint8
	LumaWeightL0               [32]int16
	LumaOffsetL0               [32]int16
	ChromaWeightL0Flag         uint8
	ChromaWeightL0             [32][2]int16
	ChromaOffsetL0             [32][2]int16
	LumaWeightL1Flag           uint8
	LumaWeightL1               [32]int16
	LumaOffsetL1               [32]int16
	ChromaWeightL1Flag         uint8
	ChromaWeightL1             [32][2]int16
	ChromaOffsetL1             [32][2]int16
	Reserved                   [4]uint32
}

// vaEncSequenceParameterBufferH264 is VAEncSequenceParameterBufferH264.
type vaEncSequenceParameterBufferH264 struct {
	SeqParameterSetID              uint8
	LevelIdc                       uint8
	IntraPeriod                    uint32
	IntraIdrPeriod                 uint32
	IPPeriod                       uint32
	BitsPerSecond                  uint32
	MaxNumRefFrames                uint32
	PictureWidthInMbs              uint16
	PictureHeightInMbs             uint16
	SeqFields                      uint32
	BitDepthLumaMinus8             uint8
	BitDepthChromaMinus8           uint8
	NumRefFramesInPicOrderCntCycle uint8
	OffsetForNonRefPic             int32
	OffsetForTopToBottomField      int32
	OffsetForRefFrame              [256]int32
	FrameCroppingFlag              uint8
	FrameCropLeftOffset            uint32
	FrameCropRightOffset           uint32
	FrameCropTopOffset             uint32
	FrameCropBottomOffset          uint32
	VUIParametersPresentFlag       uint8
	VUIFields                      uint32
	AspectRatioIdc                 uint8
	SarWidth                       uint32
	SarHeight                      uint32
	NumUnitsInTick                 uint32
	TimeScale                      uint32
	Reserved                       [4]uint32
}

// Bit positions in vaEncSequenceParameterBufferH264.SeqFields.
const (
	h264EncSeqChromaFormatIdc   = 0 // 2 bits
	h264EncSeqFrameMbsOnly      = 2
	h264EncSeqMbAdaptiveFF      = 3
	h264EncSeqScalingMatrix     = 4
	h264EncSeqDirect8x8         = 5
	h264EncSeqLog2MaxFrameNumM4 = 6  // 4 bits
	h264EncSeqPOCType           = 10 // 2 bits
	h264EncSeqLog2MaxPOCLsbM4   = 12 // 4 bits
	h264EncSeqDeltaPOCZero      = 16
)

// Bit positions in vaEncSequenceParameterBufferH264.VUIFields.
const (
	h264VUIAspectRatioPresent = 0
	h264VUITimingInfoPresent  = 1
	h264VUIBitstreamRestrict  = 2
	h264VUILog2MaxMvLenH      = 3 // 5 bits
	h264VUILog2MaxMvLenV      = 8 // 5 bits
	h264VUIFixedFrameRate     = 13
	h264VUILowDelayHRD        = 14
	h264VUIMvOverPicBounds    = 15
)

// vaEncPictureParameterBufferH264 is VAEncPictureParameterBufferH264.
type vaEncPictureParameterBufferH264 struct {
	CurrPic                   vaPictureH264
	ReferenceFrames           [16]vaPictureH264
	CodedBuf                  uint32
	PicParameterSetID         uint8
	SeqParameterSetID         uint8
	LastPicture               uint8
	FrameNum                  uint16
	PicInitQP                 uint8
	NumRefIdxL0ActiveMinus1   uint8
	NumRefIdxL1ActiveMinus1   uint8
	ChromaQPIndexOffset       int8
	SecondChromaQPIndexOffset int8
	PicFields                 uint32
	Reserved                  [4]uint32
}

// Bit positions in vaEncPictureParameterBufferH264.PicFields.
const (
	h264EncPicIdr              = 0
	h264EncPicReference        = 1 // 2 bits
	h264EncPicEntropyCoding    = 3
	h264EncPicWeightedPred     = 4
	h264EncPicWeightedBipred   = 5 // 2 bits
	h264EncPicConstrainedIntra = 7
	h264EncPicTransform8x8     = 8
	h264EncPicDeblockingCtrl   = 9
	h264EncPicRedundantPicCnt  = 10
	h264EncPicPOCPresent       = 11
	h264EncPicScalingMatrix    = 12
)

// vaEncSliceParameterBufferH264 is VAEncSliceParameterBufferH264.
type vaEncSliceParameterBufferH264 struct {
	MacroblockAddress           uint32
	NumMacroblocks              uint32
	MacroblockInfo              uint32
	SliceType                   uint8
	PicParameterSetID           uint8
	IdrPicID                    uint16
	PicOrderCntLsb              uint16
	DeltaPicOrderCntBottom      int32
	DeltaPicOrderCnt            [2]int32
	DirectSpatialMvPredFlag     uint8
	NumRefIdxActiveOverrideFlag uint8
	NumRefIdxL0ActiveMinus1     uint8
	NumRefIdxL1ActiveMinus1     uint8
	RefPicList0                 [32]vaPictureH264
	RefPicList1                 [32]vaPictureH264
	LumaLog2WeightDenom         uint8
	ChromaLog2WeightDenom       uint8
	LumaWeightL0Flag            uint8
	LumaWeightL0                [32]int16
	LumaOffsetL0                [32]int16
	ChromaWeightL0Flag          uint8
	ChromaWeightL0              [32][2]int16
	ChromaOffsetL0              [32][2]int16
	LumaWeightL1Flag            uint8
	LumaWeightL1                [32]int16
	LumaOffsetL1                [32]int16
	ChromaWeightL1Flag          uint8
	ChromaWeightL1              [32][2]int16
	ChromaOffsetL1              [32][2]int16
	CabacInitIdc                uint8
	SliceQPDelta                int8
	DisableDeblockingFilterIdc  uint8
	SliceAlphaC0OffsetDiv2      int8
	SliceBetaOffsetDiv2         int8
	Reserved                    [4]uint32
}

// vaEncMiscRateControl is VAEncMiscParameterBuffer{type} followed by
// VAEncMiscParameterRateControl (the C flexible array member).
type vaEncMiscRateControl struct {
	Type             uint32
	BitsPerSecond    uint32
	TargetPercentage uint32
	WindowSize       uint32
	InitialQP        uint32
	MinQP            uint32
	BasicUnitSize    uint32
	RCFlags          uint32
	ICQQualityFactor uint32
	MaxQP            uint32
	QualityFactor    uint32
	TargetFrameSize  uint32
	Reserved         [4]uint32
}

// Bit positions in vaEncMiscRateControl.RCFlags.
const (
	rcFlagReset            = 0
	rcFlagDisableFrameSkip = 1
	rcFlagDisableStuffing  = 2
	rcFlagTemporalID       = 7 // 8 bits
)

// vaEncMiscFrameRate is VAEncMiscParameterBuffer + VAEncMiscParameterFrameRate.
type vaEncMiscFrameRate struct {
	Type           uint32
	Framerate      uint32 // numerator | denominator<<16 (denominator 0 = 1)
	FramerateFlags uint32 // temporal_id in bits 0..7
	Reserved       [4]uint32
}

// vaEncMiscHRD is VAEncMiscParameterBuffer + VAEncMiscParameterHRD.
type vaEncMiscHRD struct {
	Type                  uint32
	InitialBufferFullness uint32
	BufferSize            uint32
	Reserved              [4]uint32
}

// vaEncMiscTemporalLayers is VAEncMiscParameterBuffer +
// VAEncMiscParameterTemporalLayerStructure.
type vaEncMiscTemporalLayers struct {
	Type           uint32
	NumberOfLayers uint32
	Periodicity    uint32
	LayerID        [32]uint32
	Reserved       [4]uint32
}

// vaEncPackedHeaderParameterBuffer is VAEncPackedHeaderParameterBuffer.
type vaEncPackedHeaderParameterBuffer struct {
	Type              uint32
	BitLength         uint32
	HasEmulationBytes uint8
	Reserved          [4]uint32
}
