package vaapi

import (
	"browser/media/codec/video/h264syntax"
)

// VA-API H.264 decode parameter buffers from parsed headers. Every value
// copied here has been range checked by h264syntax against the
// specification; the narrowing conversions below are therefore exact
// (field widths in the comments). h264CheckSupported rejects what VA
// drivers do not decode (FMO/ASO, 4:4:4, >8 bit) before any buffer is
// built.

// h264CheckSupported reports whether VA can decode the stream.
func h264CheckSupported(sps *h264syntax.SPS, pps *h264syntax.PPS) error {
	switch {
	case sps.ChromaFormatIdc != 1:
		return errUnsupportedf("H.264 chroma_format_idc %d", sps.ChromaFormatIdc)
	case sps.BitDepthLuma != 8 || sps.BitDepthChroma != 8:
		return errUnsupportedf("H.264 bit depth %d/%d", sps.BitDepthLuma, sps.BitDepthChroma)
	case pps.NumSliceGroups > 1:
		return errUnsupportedf("H.264 slice groups (FMO)")
	case sps.PicWidthInMbs > 512 || sps.PicHeightInMapUnits*2 > 512 || sps.PicWidthInMbs*h264FrameHeightMbs(sps) > 0xffff:
		return errUnsupportedf("H.264 picture %dx%d MBs", sps.PicWidthInMbs, sps.PicHeightInMapUnits)
	}
	return nil
}

// h264FrameHeightMbs is FrameHeightInMbs (7-18).
func h264FrameHeightMbs(sps *h264syntax.SPS) int {
	if sps.FrameMbsOnly {
		return sps.PicHeightInMapUnits
	}
	return 2 * sps.PicHeightInMapUnits
}

// h264VAProfile picks the VA profile that decodes sps.
func h264VAProfile(sps *h264syntax.SPS) int32 {
	switch sps.ProfileIdc {
	case 66:
		if sps.ConstraintFlags&0x40 != 0 { // constraint_set1: decodable as Main
			return ProfileH264ConstrainedBase
		}
		return ProfileH264Main // Baseline with FMO/ASO is rejected separately
	case 77, 88:
		return ProfileH264Main
	}
	return ProfileH264High
}

func boolBit(b bool, shift uint) uint32 {
	if b {
		return 1 << shift
	}
	return 0
}

// fillH264PicParams fills everything except CurrPic and ReferenceFrames.
func fillH264PicParams(pp *vaPictureParameterBufferH264, sps *h264syntax.SPS, pps *h264syntax.PPS, sh *h264syntax.SliceHeader) {
	pp.PictureWidthInMbsMinus1 = uint16(sps.PicWidthInMbs - 1)        // <= 511
	pp.PictureHeightInMbsMinus1 = uint16(h264FrameHeightMbs(sps) - 1) // <= 511
	pp.BitDepthLumaMinus8 = uint8(sps.BitDepthLuma - 8)
	pp.BitDepthChromaMinus8 = uint8(sps.BitDepthChroma - 8)
	pp.NumRefFrames = uint8(sps.MaxNumRefFrames) // 0..16
	pp.SeqFields = uint32(sps.ChromaFormatIdc)<<h264SeqChromaFormatIdc |
		boolBit(sps.SeparateColourPlane, h264SeqSeparateColour) |
		boolBit(sps.GapsInFrameNumAllowed, h264SeqGapsAllowed) |
		boolBit(sps.FrameMbsOnly, h264SeqFrameMbsOnly) |
		boolBit(sps.MbAdaptiveFrameField, h264SeqMbAdaptiveFF) |
		boolBit(sps.Direct8x8Inference, h264SeqDirect8x8) |
		boolBit(sps.LevelIdc >= 31, h264SeqMinLumaBiPred8x8) |
		uint32(sps.Log2MaxFrameNum-4)<<h264SeqLog2MaxFrameNumM4 | // 0..12
		uint32(sps.PicOrderCntType)<<h264SeqPOCType |
		boolBit(sps.DeltaPicOrderAlwaysZero, h264SeqDeltaPOCAlwaysZero)
	if sps.PicOrderCntType == 0 {
		pp.SeqFields |= uint32(sps.Log2MaxPOCLsb-4) << h264SeqLog2MaxPOCLsbM4 // 0..12
	}
	pp.NumSliceGroupsMinus1 = uint8(pps.NumSliceGroups - 1)
	pp.SliceGroupMapType = uint8(pps.SliceGroupMapType)
	if pps.SliceGroupChangeRate > 0 {
		pp.SliceGroupChangeRateMinus1 = uint16(pps.SliceGroupChangeRate - 1)
	}
	pp.PicInitQPMinus26 = int8(pps.PicInitQP - 26)         // -26..25
	pp.PicInitQSMinus26 = int8(pps.PicInitQS - 26)         // -26..25
	pp.ChromaQPIndexOffset = int8(pps.ChromaQPIndexOffset) // -12..12
	pp.SecondChromaQPIndexOffset = int8(pps.SecondChromaQPIndexOffset)
	pp.PicFields = boolBit(pps.EntropyCodingMode, h264PicEntropyCoding) |
		boolBit(pps.WeightedPred, h264PicWeightedPred) |
		uint32(pps.WeightedBipredIdc)<<h264PicWeightedBipredIdc |
		boolBit(pps.Transform8x8Mode, h264PicTransform8x8) |
		boolBit(sh.FieldPic, h264PicFieldPic) |
		boolBit(pps.ConstrainedIntraPred, h264PicConstrainedIntra) |
		boolBit(pps.BottomFieldPicOrderInFramePresent, h264PicPOCPresent) |
		boolBit(pps.DeblockingFilterControlPresent, h264PicDeblockingCtrl) |
		boolBit(pps.RedundantPicCntPresent, h264PicRedundantPicCnt) |
		boolBit(sh.NALRefIdc != 0, h264PicReference)
	pp.FrameNum = uint16(sh.FrameNum) // < 2^16
}

// fillH264IQMatrix copies the scaling lists. VA (checked on Mesa with
// the FRExt conformance streams) takes them in raster order; h264syntax
// keeps them in scan (coded) order.
func fillH264IQMatrix(iq *vaIQMatrixBufferH264, pps *h264syntax.PPS) {
	for i := range iq.ScalingList4x4 {
		iq.ScalingList4x4[i] = h264syntax.ScanToRaster4x4(&pps.ScalingList4x4[i])
	}
	iq.ScalingList8x8[0] = h264syntax.ScanToRaster8x8(&pps.ScalingList8x8[0])
	iq.ScalingList8x8[1] = h264syntax.ScanToRaster8x8(&pps.ScalingList8x8[1])
}

// fillH264SliceParams fills everything except the reference lists.
func fillH264SliceParams(sp *vaSliceParameterBufferH264, sh *h264syntax.SliceHeader, nalSize int) {
	sp.SliceDataSize = uint32(nalSize)
	sp.SliceDataOffset = 0
	sp.SliceDataFlag = sliceDataFlagAll
	sp.SliceDataBitOffset = uint16(sh.HeaderBits) // bounded by the NAL size limit / header syntax
	sp.FirstMbInSlice = uint16(sh.FirstMbInSlice)
	sp.SliceType = uint8(sh.SliceType)
	sp.DirectSpatialMvPredFlag = uint8(boolBit(sh.DirectSpatialMvPred, 0))
	if sh.NumRefIdxL0Active > 0 {
		sp.NumRefIdxL0ActiveMinus1 = uint8(sh.NumRefIdxL0Active - 1) // <= 31
	}
	if sh.NumRefIdxL1Active > 0 {
		sp.NumRefIdxL1ActiveMinus1 = uint8(sh.NumRefIdxL1Active - 1)
	}
	sp.CabacInitIdc = uint8(sh.CabacInitIdc)
	sp.SliceQPDelta = int8(sh.SliceQPDelta) // -51..51 after the header checks
	sp.DisableDeblockingFilterIdc = uint8(sh.DisableDeblockingFilterIdc)
	sp.SliceAlphaC0OffsetDiv2 = int8(sh.SliceAlphaC0OffsetDiv2)
	sp.SliceBetaOffsetDiv2 = int8(sh.SliceBetaOffsetDiv2)
	sp.LumaLog2WeightDenom = uint8(sh.LumaLog2WeightDenom)
	sp.ChromaLog2WeightDenom = uint8(sh.ChromaLog2WeightDenom)
	// Default (implicit-free) weights everywhere, explicit ones on top.
	lw, cw := int16(1)<<sh.LumaLog2WeightDenom, int16(1)<<sh.ChromaLog2WeightDenom
	for i := 0; i < 32; i++ {
		sp.LumaWeightL0[i], sp.LumaWeightL1[i] = lw, lw
		sp.ChromaWeightL0[i] = [2]int16{cw, cw}
		sp.ChromaWeightL1[i] = [2]int16{cw, cw}
	}
	if !sh.HasPredWeightTable {
		return
	}
	for l := 0; l < 2; l++ {
		n := sh.NumRefIdxL0Active
		if l == 1 {
			n = sh.NumRefIdxL1Active
		}
		w := &sh.PredWeight[l]
		var lumaAny, chromaAny bool
		for i := 0; i < n && i < 32; i++ {
			if w.LumaWeightFlag[i] {
				lumaAny = true
				if l == 0 {
					sp.LumaWeightL0[i], sp.LumaOffsetL0[i] = w.LumaWeight[i], w.LumaOffset[i]
				} else {
					sp.LumaWeightL1[i], sp.LumaOffsetL1[i] = w.LumaWeight[i], w.LumaOffset[i]
				}
			}
			if w.ChromaWeightFlag[i] {
				chromaAny = true
				if l == 0 {
					sp.ChromaWeightL0[i], sp.ChromaOffsetL0[i] = w.ChromaWeight[i], w.ChromaOffset[i]
				} else {
					sp.ChromaWeightL1[i], sp.ChromaOffsetL1[i] = w.ChromaWeight[i], w.ChromaOffset[i]
				}
			}
		}
		if l == 0 {
			sp.LumaWeightL0Flag, sp.ChromaWeightL0Flag = uint8(boolBit(lumaAny, 0)), uint8(boolBit(chromaAny, 0))
		} else {
			sp.LumaWeightL1Flag, sp.ChromaWeightL1Flag = uint8(boolBit(lumaAny, 0)), uint8(boolBit(chromaAny, 0))
		}
	}
}

func invalidPic() vaPictureH264 {
	return vaPictureH264{PictureID: invalidID, Flags: picH264Invalid}
}

// vaRef converts a reference picture (ID -1: no picture).
func vaRef(r *h264syntax.RefPic) vaPictureH264 {
	if r.ID < 0 {
		return invalidPic()
	}
	p := vaPictureH264{PictureID: uint32(r.ID), FrameIdx: uint32(r.FrameIdx), TopFieldOrderCnt: r.TopPOC, BottomFieldOrderCnt: r.BottomPOC}
	if r.LongTerm {
		p.Flags |= picH264LongTerm
	} else {
		p.Flags |= picH264ShortTerm
	}
	switch {
	case r.Top && !r.Bottom:
		p.Flags |= picH264TopField
	case r.Bottom && !r.Top:
		p.Flags |= picH264BottomField
	}
	return p
}
