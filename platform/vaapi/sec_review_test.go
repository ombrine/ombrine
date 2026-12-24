package vaapi

import (
	"testing"

	"browser/media/codec/video/h264syntax"
)

// TestH264CheckSupportedRejectsFirstMbOverflow verifies that streams with more
// than 65535 macroblocks are rejected rather than silently truncating
// FirstMbInSlice (uint16) in fillH264SliceParams.
func TestH264CheckSupportedRejectsFirstMbOverflow(t *testing.T) {
	sps := &h264syntax.SPS{
		ChromaFormatIdc:     1,
		BitDepthLuma:        8,
		BitDepthChroma:      8,
		FrameMbsOnly:        true,
		PicWidthInMbs:       512, // 8192 px
		PicHeightInMapUnits: 256, // 4096 px -> 131,072 MBs > 65535
	}
	pps := &h264syntax.PPS{NumSliceGroups: 1}
	if err := h264CheckSupported(sps, pps); err == nil {
		t.Fatal("h264CheckSupported accepted 512x256 (131072 MBs), which overflows uint16 FirstMbInSlice")
	}
}
