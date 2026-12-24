package vaapi

// Mirrors of va/va_dec_vp9.h (libva 2.x; Copyright (c) 2014 Intel
// Corporation, MIT licence, see doc.go). Checked by layout_test.go.

// vaDecPictureParameterBufferVP9 is VADecPictureParameterBufferVP9.
type vaDecPictureParameterBufferVP9 struct {
	FrameWidth               uint16
	FrameHeight              uint16
	ReferenceFrames          [8]uint32
	PicFields                uint32
	FilterLevel              uint8
	SharpnessLevel           uint8
	Log2TileRows             uint8
	Log2TileColumns          uint8
	FrameHeaderLengthInBytes uint8
	FirstPartitionSize       uint16
	MbSegmentTreeProbs       [7]uint8
	SegmentPredProbs         [3]uint8
	Profile                  uint8
	BitDepth                 uint8
	Reserved                 [8]uint32
}

// Bit positions in vaDecPictureParameterBufferVP9.PicFields.
const (
	vp9PicSubsamplingX        = 0
	vp9PicSubsamplingY        = 1
	vp9PicFrameType           = 2 // 0 key frame, 1 inter frame
	vp9PicShowFrame           = 3
	vp9PicErrorResilient      = 4
	vp9PicIntraOnly           = 5
	vp9PicAllowHighPrecMV     = 6
	vp9PicMcompFilterType     = 7 // 3 bits
	vp9PicFrameParallel       = 10
	vp9PicResetFrameContext   = 11 // 2 bits
	vp9PicRefreshFrameContext = 13
	vp9PicFrameContextIdx     = 14 // 2 bits
	vp9PicSegEnabled          = 16
	vp9PicSegTemporalUpdate   = 17
	vp9PicSegUpdateMap        = 18
	vp9PicLastRefFrame        = 19 // 3 bits
	vp9PicLastRefSignBias     = 22
	vp9PicGoldenRefFrame      = 23 // 3 bits
	vp9PicGoldenRefSignBias   = 26
	vp9PicAltRefFrame         = 27 // 3 bits
	vp9PicAltRefSignBias      = 30
	vp9PicLosslessFlag        = 31
)

// vaSegmentParameterVP9 is VASegmentParameterVP9.
type vaSegmentParameterVP9 struct {
	SegmentFlags       uint16 // bit 0 reference_enabled, bits 1-2 reference, bit 3 reference_skipped
	FilterLevel        [4][2]uint8
	LumaACQuantScale   int16
	LumaDCQuantScale   int16
	ChromaACQuantScale int16
	ChromaDCQuantScale int16
	Reserved           [4]uint32
}

// vaSliceParameterBufferVP9 is VASliceParameterBufferVP9.
type vaSliceParameterBufferVP9 struct {
	SliceDataSize   uint32
	SliceDataOffset uint32
	SliceDataFlag   uint32
	SegParam        [8]vaSegmentParameterVP9
	Reserved        [4]uint32
}
