package h264

import (
	"browser/media"
	sx "browser/media/codec/video/h264syntax"
)

// maxParamSetSize bounds SPS/PPS NAL units (real ones are under 1 KiB even
// with scaling matrices and a full VUI; PPS slice_group_id maps can reach
// ~17 KiB for 8K pictures).
const maxParamSetSize = 64 << 10

// syntax returns the h264syntax limits matching l.
func (l Limits) syntax() sx.Limits {
	// Allow one macroblock (or two for interlaced field coding) of padding
	// above the visible limits so cropped streams still parse, while rejecting
	// huge coded grids cropped down to a tiny visible window.
	maxDim := max(l.MaxWidth, l.MaxHeight)
	maxDimMBs := (maxDim + 31) / 16
	maxFrameMBs := int((int64(l.MaxPixels) + int64(l.MaxWidth)*32 + int64(l.MaxHeight)*16 + 255) / 256)
	return sx.Limits{
		MaxNALSize:          l.MaxNALSize,
		MaxNALsPerAU:        l.MaxNALs,
		MaxParamSetSize:     maxParamSetSize,
		MaxSlicesPerPicture: l.MaxSlices,
		MaxDimensionMBs:     maxDimMBs,
		MaxFrameMBs:         maxFrameMBs,
	}
}

// Limits bounds what a Validator accepts. Zero fields mean the defaults.
type Limits struct {
	MaxWidth, MaxHeight, MaxPixels int // visible picture size (default: media package limits)
	MaxNALSize                     int // bytes per NAL unit (default 16 MiB)
	MaxAUSize                      int // bytes per access unit (default media.MaxSampleSize)
	MaxNALs                        int // NAL units per access unit (default 4096)
	MaxSlices                      int // slices per picture (default 1024)
	MaxRefFrames                   int // max_num_ref_frames (default 16, the spec maximum)
	// MaxBitDepth (default 8) and AllowedChroma (default only 4:2:0, i.e.
	// chroma_format_idc 1; bit n allows idc n) express what the backend
	// decodes; streams outside are ErrUnsupported, not ErrInvalid.
	MaxBitDepth   int
	AllowedChroma uint8
	// AllowInterlaced accepts frame_mbs_only_flag = 0 (field and MBAFF
	// coding). Off by default.
	AllowInterlaced bool
	// AllowFMO accepts pictures using slice groups (Baseline/Extended
	// flexible macroblock ordering). Off by default: OS and hardware
	// decoders do not implement it and return garbage or fail.
	AllowFMO bool
}

func (l Limits) withDefaults() Limits {
	if l.MaxWidth <= 0 || l.MaxWidth > media.MaxVideoWidth {
		l.MaxWidth = media.MaxVideoWidth
	}
	if l.MaxHeight <= 0 || l.MaxHeight > media.MaxVideoHeight {
		l.MaxHeight = media.MaxVideoHeight
	}
	if l.MaxPixels <= 0 || l.MaxPixels > media.MaxVideoPixels {
		l.MaxPixels = media.MaxVideoPixels
	}
	if l.MaxNALSize <= 0 {
		l.MaxNALSize = 16 << 20
	}
	if l.MaxAUSize <= 0 || l.MaxAUSize > media.MaxSampleSize {
		l.MaxAUSize = media.MaxSampleSize
	}
	if l.MaxNALs <= 0 {
		l.MaxNALs = 4096
	}
	if l.MaxSlices <= 0 {
		l.MaxSlices = 1024
	}
	if l.MaxRefFrames <= 0 || l.MaxRefFrames > 16 {
		l.MaxRefFrames = 16
	}
	if l.MaxBitDepth <= 0 {
		l.MaxBitDepth = 8
	}
	if l.AllowedChroma == 0 {
		l.AllowedChroma = 1 << 1
	}
	return l
}
