package vaapi

import (
	"fmt"

	"browser/media/codec/video"
	"browser/media/codec/video/vp9"
)

// VP9 parameter buffers from a parsed frame header (vp9.HeaderParser),
// following the VA-API VP9 decode interface as Chromium and FFmpeg fill
// it. Kept free of libva calls so it is unit tested everywhere.

// vp9VAProfile maps a VP9 profile to the VA profile.
func vp9VAProfile(profile int) (int32, bool) {
	switch profile {
	case 0:
		return ProfileVP9Profile0, true
	case 2:
		return ProfileVP9Profile2, true
	}
	return 0, false
}

// vp9CheckSupported rejects frames the VA path does not take (checked
// before any buffer is built): profiles 1/3 (4:4:4, 4:2:2, 4:4:0), 12-bit,
// sizes outside the device limit, impossible header values.
func vp9CheckSupported(h *vp9.FrameHeader, maxW, maxH int) error {
	if _, ok := vp9VAProfile(h.Profile); !ok {
		return fmt.Errorf("%w: VP9 profile %d", video.ErrUnsupported, h.Profile)
	}
	if h.ShowExisting {
		return nil
	}
	if h.SubX != 1 || h.SubY != 1 {
		return fmt.Errorf("%w: VP9 chroma subsampling %d,%d", video.ErrUnsupported, h.SubX, h.SubY)
	}
	if (h.Profile == 0 && h.BitDepth != 8) || (h.Profile == 2 && h.BitDepth != 10) {
		return fmt.Errorf("%w: VP9 profile %d at %d bits", video.ErrUnsupported, h.Profile, h.BitDepth)
	}
	if h.Width <= 0 || h.Height <= 0 || h.Width > maxW || h.Height > maxH || h.Width > 0xffff || h.Height > 0xffff {
		return fmt.Errorf("%w: VP9 %dx%d exceeds the device limit %dx%d", video.ErrUnsupported, h.Width, h.Height, maxW, maxH)
	}
	if h.HeaderSize <= 0 || h.HeaderSize > 0xff || h.CompressedSize <= 0 || h.CompressedSize > 0xffff ||
		h.HeaderSize+h.CompressedSize >= h.Size || h.Log2TileCols < 0 || h.Log2TileCols > 6 ||
		h.Log2TileRows < 0 || h.Log2TileRows > 2 || h.FilterLevel < 0 || h.FilterLevel > 63 ||
		h.Sharpness < 0 || h.Sharpness > 7 || h.InterpFilter < 0 || h.InterpFilter > 4 ||
		h.ResetContext < 0 || h.ResetContext > 3 || h.ContextIdx < 0 || h.ContextIdx > 3 {
		return fmt.Errorf("%w: VP9 header out of range", video.ErrCorrupt)
	}
	for _, r := range h.RefIdx {
		if r < 0 || r > 7 {
			return fmt.Errorf("%w: VP9 reference index", video.ErrCorrupt)
		}
	}
	return nil
}

func b32(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// fillVP9PicParams fills the picture parameters; refs are the surfaces in
// the 8 reference slots (invalidID for empty ones).
func fillVP9PicParams(pp *vaDecPictureParameterBufferVP9, h *vp9.FrameHeader, refs *[8]uint32) {
	*pp = vaDecPictureParameterBufferVP9{}
	pp.FrameWidth, pp.FrameHeight = uint16(h.Width), uint16(h.Height)
	pp.ReferenceFrames = *refs
	f := b32(h.SubX == 1)<<vp9PicSubsamplingX |
		b32(h.SubY == 1)<<vp9PicSubsamplingY |
		b32(!h.KeyFrame)<<vp9PicFrameType |
		b32(h.ShowFrame)<<vp9PicShowFrame |
		b32(h.ErrorRes)<<vp9PicErrorResilient |
		b32(h.IntraOnly)<<vp9PicIntraOnly |
		b32(h.AllowHP && !h.KeyFrame)<<vp9PicAllowHighPrecMV |
		uint32(h.InterpFilter&7)<<vp9PicMcompFilterType |
		b32(h.ParallelMode)<<vp9PicFrameParallel |
		uint32(h.ResetContext&3)<<vp9PicResetFrameContext |
		b32(h.RefreshContext)<<vp9PicRefreshFrameContext |
		uint32(h.ContextIdx&3)<<vp9PicFrameContextIdx |
		b32(h.SegEnabled)<<vp9PicSegEnabled |
		b32(h.SegTemporalUpdate)<<vp9PicSegTemporalUpdate |
		b32(h.SegUpdateMap)<<vp9PicSegUpdateMap |
		b32(h.Lossless)<<vp9PicLosslessFlag
	if !h.KeyFrame && !h.IntraOnly {
		f |= uint32(h.RefIdx[0]&7)<<vp9PicLastRefFrame |
			b32(h.SignBias[0])<<vp9PicLastRefSignBias |
			uint32(h.RefIdx[1]&7)<<vp9PicGoldenRefFrame |
			b32(h.SignBias[1])<<vp9PicGoldenRefSignBias |
			uint32(h.RefIdx[2]&7)<<vp9PicAltRefFrame |
			b32(h.SignBias[2])<<vp9PicAltRefSignBias
	}
	pp.PicFields = f
	pp.FilterLevel = uint8(h.FilterLevel)
	pp.SharpnessLevel = uint8(h.Sharpness)
	pp.Log2TileRows = uint8(h.Log2TileRows)
	pp.Log2TileColumns = uint8(h.Log2TileCols)
	pp.FrameHeaderLengthInBytes = uint8(h.HeaderSize)
	pp.FirstPartitionSize = uint16(h.CompressedSize)
	pp.MbSegmentTreeProbs = h.SegTreeProbs
	pp.SegmentPredProbs = h.SegPredProbs
	pp.Profile = uint8(h.Profile)
	pp.BitDepth = uint8(h.BitDepth)
}

// fillVP9SliceParams fills the slice (segment) parameters for a frame of
// size bytes passed whole as slice data.
func fillVP9SliceParams(sp *vaSliceParameterBufferVP9, h *vp9.FrameHeader, size int) {
	*sp = vaSliceParameterBufferVP9{SliceDataSize: uint32(size), SliceDataFlag: sliceDataFlagAll}
	for i := range sp.SegParam {
		s := &h.Segments[i]
		g := &sp.SegParam[i]
		g.SegmentFlags = uint16(b32(s.RefEnabled)) | uint16(s.Ref&3)<<1 | uint16(b32(s.Skip))<<3
		g.FilterLevel = s.FilterLevel
		g.LumaDCQuantScale = s.Dequant[0][0]
		g.LumaACQuantScale = s.Dequant[0][1]
		g.ChromaDCQuantScale = s.Dequant[1][0]
		g.ChromaACQuantScale = s.Dequant[1][1]
	}
}
