package vaapi

import (
	"fmt"

	"browser/imagecodec/av1video"
	"browser/media/codec/video"
)

// AV1 parameter buffers from the parsed sequence and frame headers
// (av1video.HeaderParser, the software decoder's parsers), following the
// VA-API AV1 decode interface as FFmpeg and Chromium fill it. Free of
// libva calls so it is unit tested everywhere.

// av1MinSize is the smallest frame the VA path takes (smaller streams
// decode in Go).
const av1MinSize = 64

// av1CheckSupported rejects what the VA path does not take: profiles 1/2
// (4:4:4, 4:2:2, 12-bit), monochrome, sizes outside the device limit,
// more than 63 tile columns or rows (the VA arrays), several spatial
// layers.
func av1CheckSupported(seq *av1video.SeqHeader, h *av1video.FrameHeader, maxW, maxH int) error {
	if seq == nil {
		return fmt.Errorf("%w: AV1 frame without sequence header", video.ErrCorrupt)
	}
	if seq.Profile != 0 || seq.MonoChrome || seq.SubX != 1 || seq.SubY != 1 || (seq.BitDepth != 8 && seq.BitDepth != 10) {
		return fmt.Errorf("%w: AV1 profile %d, %d-bit, mono %v", video.ErrUnsupported, seq.Profile, seq.BitDepth, seq.MonoChrome)
	}
	if n := seq.OperatingPointIdc >> 8; n&(n-1) != 0 {
		return fmt.Errorf("%w: AV1 spatial layers", video.ErrUnsupported)
	}
	if h.ShowExistingFrame {
		if h.FrameToShowMapIdx < 0 || h.FrameToShowMapIdx > 7 {
			return fmt.Errorf("%w: AV1 frame_to_show_map_idx", video.ErrCorrupt)
		}
		return nil
	}
	if h.UpscaledWidth < av1MinSize || h.FrameHeight < av1MinSize || h.UpscaledWidth > maxW || h.FrameHeight > maxH ||
		h.UpscaledWidth > 1<<16 || h.FrameHeight > 1<<16 || h.FrameWidth <= 0 || h.FrameWidth > h.UpscaledWidth {
		return fmt.Errorf("%w: AV1 %dx%d outside the device range %dx%d", video.ErrUnsupported, h.UpscaledWidth, h.FrameHeight, maxW, maxH)
	}
	if h.TileCols < 1 || h.TileRows < 1 || h.TileCols > 63 || h.TileRows > 63 ||
		len(h.TileWidthSb) != h.TileCols || len(h.TileHeightSb) != h.TileRows ||
		h.ContextUpdateTileID < 0 || h.ContextUpdateTileID >= h.TileCols*h.TileRows {
		return fmt.Errorf("%w: AV1 tile layout %dx%d", video.ErrUnsupported, h.TileCols, h.TileRows)
	}
	for _, w := range h.TileWidthSb {
		if w < 1 || w > 1<<16 {
			return fmt.Errorf("%w: AV1 tile width", video.ErrCorrupt)
		}
	}
	for _, w := range h.TileHeightSb {
		if w < 1 || w > 1<<16 {
			return fmt.Errorf("%w: AV1 tile height", video.ErrCorrupt)
		}
	}
	if h.FrameType < 0 || h.FrameType > 3 || h.PrimaryRefFrame < 0 || h.PrimaryRefFrame > 7 ||
		h.InterpolationFilter < 0 || h.InterpolationFilter > 4 || h.TxMode < 0 || h.TxMode > 2 ||
		h.SuperresDenom < 8 || h.SuperresDenom > 16 || h.CdefBits < 0 || h.CdefBits > 3 ||
		h.CdefDamping < 3 || h.CdefDamping > 6 || h.OrderHint < 0 || h.OrderHint > 255 {
		return fmt.Errorf("%w: AV1 header out of range", video.ErrCorrupt)
	}
	for _, r := range h.RefFrameIdx {
		if r < 0 || r > 7 {
			return fmt.Errorf("%w: AV1 ref_frame_idx", video.ErrCorrupt)
		}
	}
	return nil
}

func log2Size(n int) int {
	l := 0
	for n > 1 {
		n >>= 1
		l++
	}
	return l
}

// av1SecRaw maps a CDEF secondary strength back to its coded value
// (the parser turns a coded 3 into 4).
func av1SecRaw(s int) uint8 {
	if s == 4 {
		return 3
	}
	return uint8(s & 3)
}

// fillAV1PicParams fills the picture parameters. cur is the
// reconstruction surface, disp the surface the shown picture goes to
// (the film grain output when the driver applies grain, else cur);
// refs are the surfaces in the 8 reference slots (invalidID if empty).
func fillAV1PicParams(pp *vaDecPictureParameterBufferAV1, seq *av1video.SeqHeader, h *av1video.FrameHeader, cur, disp uint32, refs *[8]uint32) {
	*pp = vaDecPictureParameterBufferAV1{}
	pp.Profile = uint8(seq.Profile)
	if seq.OrderHintBits > 0 {
		pp.OrderHintBitsMinus1 = uint8(seq.OrderHintBits - 1)
	}
	switch seq.BitDepth {
	case 10:
		pp.BitDepthIdx = 1
	case 12:
		pp.BitDepthIdx = 2
	}
	pp.MatrixCoefficients = uint8(seq.MatrixCoefficients)
	pp.SeqInfoFields = b32(seq.StillPicture)<<av1SeqStillPicture |
		b32(seq.Use128x128Superblock)<<av1SeqUse128x128SB |
		b32(seq.EnableFilterIntra)<<av1SeqEnableFilterIntra |
		b32(seq.EnableIntraEdgeFilter)<<av1SeqEnableIntraEdge |
		b32(seq.EnableInterintraCompound)<<av1SeqEnableInterintraComp |
		b32(seq.EnableMaskedCompound)<<av1SeqEnableMaskedComp |
		b32(seq.EnableDualFilter)<<av1SeqEnableDualFilter |
		b32(seq.EnableOrderHint)<<av1SeqEnableOrderHint |
		b32(seq.EnableJntComp)<<av1SeqEnableJntComp |
		b32(seq.EnableCdef)<<av1SeqEnableCdef |
		b32(seq.MonoChrome)<<av1SeqMonoChrome |
		b32(seq.ColorRange)<<av1SeqColorRange |
		uint32(seq.SubX&1)<<av1SeqSubsamplingX |
		uint32(seq.SubY&1)<<av1SeqSubsamplingY |
		uint32(seq.ChromaSamplePosition&1)<<av1SeqChromaSamplePosition |
		b32(seq.FilmGrainParamsPresent)<<av1SeqFilmGrainPresent
	pp.CurrentFrame, pp.CurrentDisplayPicture = cur, disp
	pp.FrameWidthMinus1 = uint16(h.UpscaledWidth - 1)
	pp.FrameHeightMinus1 = uint16(h.FrameHeight - 1)
	intra := h.FrameType == 0 || h.FrameType == 2
	for i := range pp.RefFrameMap {
		pp.RefFrameMap[i] = refs[i]
		if h.FrameType == 0 && h.ShowFrame {
			pp.RefFrameMap[i] = invalidID // a shown key frame invalidates every slot
		}
	}
	if !intra {
		for i, r := range h.RefFrameIdx {
			pp.RefFrameIdx[i] = uint8(r & 7)
		}
	}
	pp.PrimaryRefFrame = uint8(h.PrimaryRefFrame)
	pp.OrderHint = uint8(h.OrderHint)

	sg := &pp.SegInfo
	sg.SegmentInfoFields = b32(h.SegmentationEnabled) | b32(h.SegmentationUpdateMap)<<1 |
		b32(h.SegmentationTemporalUpdate)<<2 | b32(h.SegmentationUpdateData)<<3
	if h.SegmentationEnabled {
		for i := 0; i < 8; i++ {
			for j := 0; j < 8; j++ {
				if h.FeatureEnabled[i][j] {
					sg.FeatureMask[i] |= 1 << uint(j)
				}
				sg.FeatureData[i][j] = int16(h.FeatureData[i][j])
			}
		}
	}

	if g := &h.FilmGrain; seq.FilmGrainParamsPresent && g.ApplyGrain {
		fg := &pp.FilmGrainInfo
		fg.FilmGrainInfoFields = 1<<av1GrainApply |
			b32(g.ChromaScalingFromLuma)<<av1GrainChromaScalingFromLuma |
			uint32(g.GrainScalingMinus8&3)<<av1GrainScalingMinus8 |
			uint32(g.ArCoeffLag&3)<<av1GrainArCoeffLag |
			uint32(g.ArCoeffShiftMinus6&3)<<av1GrainArCoeffShiftMinus6 |
			uint32(g.GrainScaleShift&3)<<av1GrainScaleShift |
			b32(g.OverlapFlag)<<av1GrainOverlap |
			b32(g.ClipToRestricted)<<av1GrainClipToRestricted
		fg.GrainSeed = uint16(g.GrainSeed)
		fg.NumYPoints = uint8(min(g.NumYPoints, 14))
		for i := 0; i < int(fg.NumYPoints); i++ {
			fg.PointYValue[i], fg.PointYScaling[i] = uint8(g.PointYValue[i]), uint8(g.PointYScaling[i])
		}
		fg.NumCbPoints = uint8(min(g.NumCbPoints, 10))
		for i := 0; i < int(fg.NumCbPoints); i++ {
			fg.PointCbValue[i], fg.PointCbScaling[i] = uint8(g.PointCbValue[i]), uint8(g.PointCbScaling[i])
		}
		fg.NumCrPoints = uint8(min(g.NumCrPoints, 10))
		for i := 0; i < int(fg.NumCrPoints); i++ {
			fg.PointCrValue[i], fg.PointCrScaling[i] = uint8(g.PointCrValue[i]), uint8(g.PointCrScaling[i])
		}
		for i := range fg.ArCoeffsY {
			fg.ArCoeffsY[i] = int8(g.ArCoeffsYPlus128[i] - 128)
		}
		for i := range fg.ArCoeffsCb {
			fg.ArCoeffsCb[i] = int8(g.ArCoeffsCbPlus128[i] - 128)
			fg.ArCoeffsCr[i] = int8(g.ArCoeffsCrPlus128[i] - 128)
		}
		fg.CbMult, fg.CbLumaMult, fg.CbOffset = uint8(g.CbMult), uint8(g.CbLumaMult), uint16(g.CbOffset)
		fg.CrMult, fg.CrLumaMult, fg.CrOffset = uint8(g.CrMult), uint8(g.CrLumaMult), uint16(g.CrOffset)
	}

	pp.TileCols, pp.TileRows = uint8(h.TileCols), uint8(h.TileRows)
	for i, w := range h.TileWidthSb {
		if i < len(pp.WidthInSbsMinus1) {
			pp.WidthInSbsMinus1[i] = uint16(w - 1)
		}
	}
	for i, w := range h.TileHeightSb {
		if i < len(pp.HeightInSbsMinus1) {
			pp.HeightInSbsMinus1[i] = uint16(w - 1)
		}
	}
	pp.TileCountMinus1 = uint16(h.TileCols*h.TileRows - 1)
	pp.ContextUpdateTileID = uint16(h.ContextUpdateTileID)
	pp.PicInfoFields = uint32(h.FrameType&3)<<av1PicFrameType |
		b32(h.ShowFrame)<<av1PicShowFrame |
		b32(h.ShowableFrame)<<av1PicShowableFrame |
		b32(h.ErrorResilientMode)<<av1PicErrorResilient |
		b32(h.DisableCdfUpdate)<<av1PicDisableCdfUpdate |
		b32(h.AllowScreenContentTools)<<av1PicAllowScreenContent |
		b32(h.ForceIntegerMV)<<av1PicForceIntegerMV |
		b32(h.AllowIntrabc)<<av1PicAllowIntrabc |
		b32(h.UseSuperres)<<av1PicUseSuperres |
		b32(h.AllowHighPrecisionMV)<<av1PicAllowHighPrecisionMV |
		b32(h.IsMotionModeSwitchable)<<av1PicIsMotionModeSwitchable |
		b32(h.UseRefFrameMvs)<<av1PicUseRefFrameMvs |
		b32(h.DisableFrameEndUpdateCdf)<<av1PicDisableFrameEndCdf |
		b32(h.UniformTileSpacing)<<av1PicUniformTileSpacing |
		b32(h.AllowWarpedMotion)<<av1PicAllowWarpedMotion
	pp.SuperresScaleDenominator = uint8(h.SuperresDenom)
	pp.InterpFilter = uint8(h.InterpolationFilter)
	pp.FilterLevel = [2]uint8{uint8(h.LoopFilterLevel[0]), uint8(h.LoopFilterLevel[1])}
	pp.FilterLevelU, pp.FilterLevelV = uint8(h.LoopFilterLevel[2]), uint8(h.LoopFilterLevel[3])
	// The deltas are the resolved values (load_previous plus this frame's
	// updates), so they are always given as updated.
	pp.LoopFilterInfoFields = uint8(h.LoopFilterSharpness&7) | uint8(b32(h.LoopFilterDeltaEnabled))<<3 |
		uint8(b32(h.LoopFilterDeltaEnabled))<<4
	for i := range pp.RefDeltas {
		pp.RefDeltas[i] = int8(h.LoopFilterRefDeltas[i])
	}
	pp.ModeDeltas = [2]int8{int8(h.LoopFilterModeDeltas[0]), int8(h.LoopFilterModeDeltas[1])}
	pp.BaseQIndex = uint8(h.BaseQIdx)
	pp.YDcDeltaQ, pp.UDcDeltaQ, pp.UAcDeltaQ = int8(h.DeltaQYDc), int8(h.DeltaQUDc), int8(h.DeltaQUAc)
	pp.VDcDeltaQ, pp.VAcDeltaQ = int8(h.DeltaQVDc), int8(h.DeltaQVAc)
	if h.UsingQmatrix {
		pp.QMatrixFields = 1 | uint16(h.QmY&15)<<1 | uint16(h.QmU&15)<<5 | uint16(h.QmV&15)<<9
	}
	pp.ModeControlFields = b32(h.DeltaQPresent)<<av1ModeDeltaQPresent |
		uint32(h.DeltaQRes&3)<<av1ModeLog2DeltaQRes |
		b32(h.DeltaLfPresent)<<av1ModeDeltaLfPresent |
		uint32(h.DeltaLfRes&3)<<av1ModeLog2DeltaLfRes |
		b32(h.DeltaLfMulti)<<av1ModeDeltaLfMulti |
		uint32(h.TxMode&3)<<av1ModeTxMode |
		b32(h.ReferenceSelect)<<av1ModeReferenceSelect |
		b32(h.ReducedTxSet)<<av1ModeReducedTxSetUsed |
		b32(h.SkipModePresent)<<av1ModeSkipModePresent
	pp.CdefDampingMinus3 = uint8(h.CdefDamping - 3)
	pp.CdefBits = uint8(h.CdefBits)
	for i := 0; i < 8; i++ {
		pp.CdefYStrengths[i] = uint8(h.CdefYPriStrength[i]&15)<<2 | av1SecRaw(h.CdefYSecStrength[i])
		pp.CdefUVStrengths[i] = uint8(h.CdefUVPriStrength[i]&15)<<2 | av1SecRaw(h.CdefUVSecStrength[i])
	}
	lr := uint16(h.FrameRestorationType[0]&3) | uint16(h.FrameRestorationType[1]&3)<<2 | uint16(h.FrameRestorationType[2]&3)<<4
	if s0 := h.LoopRestorationSize[0]; s0 >= 64 {
		lr |= uint16((log2Size(s0)-6)&3) << 6
		if s1 := h.LoopRestorationSize[1]; s1 > 0 && s1 < s0 {
			lr |= uint16(log2Size(s0/s1)&1) << 8
		}
	}
	pp.LoopRestorationFields = lr
	for i := range pp.WM {
		ref := i + 1
		w := &pp.WM[i]
		w.WMType = int32(h.GmType[ref])
		for j := 0; j < 6; j++ {
			w.WMMat[j] = int32(h.GmParams[ref][j])
		}
		w.Invalid = uint8(b32(!h.GmValid[ref]))
	}
}

// fillAV1SliceParams fills one slice parameter per tile; base is the
// offset of the slice data buffer inside the temporal unit.
func fillAV1SliceParams(sps []vaSliceParameterBufferAV1, tiles []av1video.Tile, base int) {
	for i, t := range tiles {
		sps[i] = vaSliceParameterBufferAV1{
			SliceDataSize:   uint32(t.Size),
			SliceDataOffset: uint32(t.Offset - base),
			SliceDataFlag:   sliceDataFlagAll,
			TileRow:         uint16(t.Row),
			TileColumn:      uint16(t.Col),
		}
	}
}

// applyGrain synthesises film grain on a read-back 4:2:0 frame in place
// with the software decoder's grain process (drivers that do not apply
// grain, show_existing_frame).
func applyGrain(f *video.Frame, fg *av1video.FilmGrain, seq *av1video.SeqHeader) error {
	w, h := f.Width, f.Height
	cw, ch := (w+1)>>1, (h+1)>>1
	var planes [3][]uint16
	var strides [3]int
	dims := [3][2]int{{w, h}, {cw, ch}, {cw, ch}}
	if f.BitDepth > 8 {
		planes = [3][]uint16{f.Y16, f.U16, f.V16}
		strides = [3]int{f.YStride, f.UVStride, f.UVStride}
		for p := range planes {
			if strides[p] < dims[p][0] || len(planes[p]) < (dims[p][1]-1)*strides[p]+dims[p][0] {
				return fmt.Errorf("%w: film grain: plane %d too small", video.ErrCorrupt, p)
			}
		}
	} else {
		src := [3][]byte{f.Y, f.U, f.V}
		ss := [3]int{f.YStride, f.UVStride, f.UVStride}
		for p := range planes {
			pw, ph := dims[p][0], dims[p][1]
			if ss[p] < pw || len(src[p]) < (ph-1)*ss[p]+pw {
				return fmt.Errorf("%w: film grain: plane %d too small", video.ErrCorrupt, p)
			}
			buf := make([]uint16, pw*ph)
			for y := 0; y < ph; y++ {
				row := src[p][y*ss[p] : y*ss[p]+pw]
				for x, s := range row {
					buf[y*pw+x] = uint16(s)
				}
			}
			planes[p], strides[p] = buf, pw
		}
	}
	out, os, err := av1video.ApplyFilmGrain(fg, planes, strides, w, h, 1, 1, f.BitDepth, false, seq.MatrixCoefficients)
	if err != nil {
		return fmt.Errorf("%w: film grain: %v", video.ErrCorrupt, err)
	}
	for p := range out {
		pw, ph := dims[p][0], dims[p][1]
		if os[p] < pw || len(out[p]) < (ph-1)*os[p]+pw {
			return fmt.Errorf("%w: film grain: output plane %d too small", video.ErrCorrupt, p)
		}
		for y := 0; y < ph; y++ {
			row := out[p][y*os[p] : y*os[p]+pw]
			if f.BitDepth > 8 {
				dst := [3][]uint16{f.Y16, f.U16, f.V16}[p]
				copy(dst[y*strides[p]:], row)
			} else {
				dst := [3][]byte{f.Y, f.U, f.V}[p]
				ds := [3]int{f.YStride, f.UVStride, f.UVStride}[p]
				d := dst[y*ds : y*ds+pw]
				for x, s := range row {
					d[x] = byte(s)
				}
			}
		}
	}
	return nil
}
