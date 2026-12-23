package h264syntax

import (
	"errors"
	"fmt"
)

// ErrInvalidParams is wrapped by writer errors for parameter values the
// syntax cannot express.
var ErrInvalidParams = errors.New("h264syntax: invalid parameters for writing")

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidParams}, args...)...)
}

// WriteSPS encodes sps as an SPS NAL unit (escaped, NAL header included,
// no start code, nal_ref_idc 3). Every field of SPS is written, VUI
// included; HRD parameters are written with one CPB and zero rate and
// size values. Scaling lists, when present, are written explicitly.
func WriteSPS(sps *SPS) ([]byte, error) {
	if err := checkSPSForWrite(sps); err != nil {
		return nil, err
	}
	var w BitWriter
	w.U(8, 0x60|NALSPS)
	w.U(8, uint32(sps.ProfileIdc))
	w.U(8, uint32(sps.ConstraintFlags&0xFC))
	w.U(8, uint32(sps.LevelIdc))
	w.UE(uint32(sps.ID))
	if profileHasChromaInfo(sps.ProfileIdc) {
		w.UE(uint32(sps.ChromaFormatIdc))
		if sps.ChromaFormatIdc == 3 {
			w.Flag(sps.SeparateColourPlane)
		}
		w.UE(uint32(sps.BitDepthLuma - 8))
		w.UE(uint32(sps.BitDepthChroma - 8))
		w.Flag(sps.QpprimeYZeroTransBypass)
		w.Flag(sps.SeqScalingMatrixPresent)
		if sps.SeqScalingMatrixPresent {
			n := 8
			if sps.ChromaFormatIdc == 3 {
				n = 12
			}
			writeScalingLists(&w, n, &sps.ScalingList4x4, &sps.ScalingList8x8)
		}
	}
	w.UE(uint32(sps.Log2MaxFrameNum - 4))
	w.UE(uint32(sps.PicOrderCntType))
	switch sps.PicOrderCntType {
	case 0:
		w.UE(uint32(sps.Log2MaxPOCLsb - 4))
	case 1:
		w.Flag(sps.DeltaPicOrderAlwaysZero)
		w.SE(sps.OffsetForNonRefPic)
		w.SE(sps.OffsetForTopToBottomField)
		w.UE(uint32(sps.NumRefFramesInPOCCycle))
		for i := 0; i < sps.NumRefFramesInPOCCycle; i++ {
			w.SE(sps.OffsetForRefFrame[i])
		}
	}
	w.UE(uint32(sps.MaxNumRefFrames))
	w.Flag(sps.GapsInFrameNumAllowed)
	w.UE(uint32(sps.PicWidthInMbs - 1))
	w.UE(uint32(sps.PicHeightInMapUnits - 1))
	w.Flag(sps.FrameMbsOnly)
	if !sps.FrameMbsOnly {
		w.Flag(sps.MbAdaptiveFrameField)
	}
	w.Flag(sps.Direct8x8Inference)
	w.Flag(sps.FrameCropping)
	if sps.FrameCropping {
		w.UE(uint32(sps.CropLeft))
		w.UE(uint32(sps.CropRight))
		w.UE(uint32(sps.CropTop))
		w.UE(uint32(sps.CropBottom))
	}
	w.Flag(sps.VUIPresent)
	if sps.VUIPresent {
		writeVUI(&w, &sps.VUI)
	}
	w.TrailingBits()
	return Escape(nil, w.Bytes()), nil
}

func checkSPSForWrite(s *SPS) error {
	switch {
	case s == nil:
		return invalidf("nil SPS")
	case s.ID < 0 || s.ID > 31:
		return invalidf("SPS id %d", s.ID)
	case s.ChromaFormatIdc < 0 || s.ChromaFormatIdc > 3:
		return invalidf("chroma_format_idc %d", s.ChromaFormatIdc)
	case !profileHasChromaInfo(s.ProfileIdc) && (s.ChromaFormatIdc != 1 || s.BitDepthLuma != 8 || s.BitDepthChroma != 8 || s.SeqScalingMatrixPresent):
		return invalidf("profile %d cannot signal chroma format, bit depth or scaling lists", s.ProfileIdc)
	case s.BitDepthLuma < 8 || s.BitDepthLuma > 14 || s.BitDepthChroma < 8 || s.BitDepthChroma > 14:
		return invalidf("bit depth %d/%d", s.BitDepthLuma, s.BitDepthChroma)
	case s.Log2MaxFrameNum < 4 || s.Log2MaxFrameNum > 16:
		return invalidf("log2_max_frame_num %d", s.Log2MaxFrameNum)
	case s.PicOrderCntType < 0 || s.PicOrderCntType > 2:
		return invalidf("pic_order_cnt_type %d", s.PicOrderCntType)
	case s.PicOrderCntType == 0 && (s.Log2MaxPOCLsb < 4 || s.Log2MaxPOCLsb > 16):
		return invalidf("log2_max_pic_order_cnt_lsb %d", s.Log2MaxPOCLsb)
	case s.NumRefFramesInPOCCycle < 0 || s.NumRefFramesInPOCCycle > 255:
		return invalidf("num_ref_frames_in_pic_order_cnt_cycle %d", s.NumRefFramesInPOCCycle)
	case s.MaxNumRefFrames < 0 || s.MaxNumRefFrames > 16:
		return invalidf("max_num_ref_frames %d", s.MaxNumRefFrames)
	case s.PicWidthInMbs < 1 || s.PicHeightInMapUnits < 1:
		return invalidf("picture size %dx%d", s.PicWidthInMbs, s.PicHeightInMapUnits)
	case s.CropLeft < 0 || s.CropRight < 0 || s.CropTop < 0 || s.CropBottom < 0:
		return invalidf("negative crop")
	}
	return nil
}

func writeScalingLists(w *BitWriter, n int, l4 *[6][16]uint8, l8 *[6][64]uint8) {
	for i := 0; i < n; i++ {
		w.Flag(true)
		if i < 6 {
			writeScalingList(w, l4[i][:])
		} else {
			writeScalingList(w, l8[i-6][:])
		}
	}
}

func writeScalingList(w *BitWriter, list []uint8) {
	last := 8
	for _, v := range list {
		d := (int(v) - last + 256) % 256
		if d > 127 {
			d -= 256
		}
		w.SE(int32(d))
		last = int(v)
	}
}

func writeVUI(w *BitWriter, v *VUI) {
	w.Flag(v.AspectRatioInfoPresent)
	if v.AspectRatioInfoPresent {
		w.U(8, uint32(v.AspectRatioIdc))
		if v.AspectRatioIdc == 255 {
			w.U(16, uint32(v.SarWidth))
			w.U(16, uint32(v.SarHeight))
		}
	}
	w.Flag(v.OverscanInfoPresent)
	if v.OverscanInfoPresent {
		w.Flag(v.OverscanAppropriate)
	}
	w.Flag(v.VideoSignalTypePresent)
	if v.VideoSignalTypePresent {
		w.U(3, uint32(v.VideoFormat))
		w.Flag(v.VideoFullRange)
		w.Flag(v.ColourDescriptionPresent)
		if v.ColourDescriptionPresent {
			w.U(8, uint32(v.ColourPrimaries))
			w.U(8, uint32(v.TransferCharacteristics))
			w.U(8, uint32(v.MatrixCoefficients))
		}
	}
	w.Flag(v.ChromaLocInfoPresent)
	if v.ChromaLocInfoPresent {
		w.UE(uint32(v.ChromaSampleLocTop))
		w.UE(uint32(v.ChromaSampleLocBottom))
	}
	w.Flag(v.TimingInfoPresent)
	if v.TimingInfoPresent {
		w.U(32, v.NumUnitsInTick)
		w.U(32, v.TimeScale)
		w.Flag(v.FixedFrameRate)
	}
	w.Flag(v.NALHRDPresent)
	if v.NALHRDPresent {
		writeHRD(w, &v.NALHRD)
	}
	w.Flag(v.VCLHRDPresent)
	if v.VCLHRDPresent {
		writeHRD(w, &v.VCLHRD)
	}
	if v.NALHRDPresent || v.VCLHRDPresent {
		w.Flag(v.LowDelayHRD)
	}
	w.Flag(v.PicStructPresent)
	w.Flag(v.BitstreamRestriction)
	if v.BitstreamRestriction {
		w.Flag(v.MotionVectorsOverPicBoundaries)
		w.UE(uint32(v.MaxBytesPerPicDenom))
		w.UE(uint32(v.MaxBitsPerMbDenom))
		w.UE(uint32(v.Log2MaxMvLengthHorizontal))
		w.UE(uint32(v.Log2MaxMvLengthVertical))
		w.UE(uint32(v.MaxNumReorderFrames))
		w.UE(uint32(v.MaxDecFrameBuffering))
	}
}

func writeHRD(w *BitWriter, h *HRD) {
	n := h.CpbCnt
	if n < 1 {
		n = 1
	}
	w.UE(uint32(n - 1))
	w.U(4, uint32(h.BitRateScale))
	w.U(4, uint32(h.CpbSizeScale))
	for i := 0; i < n; i++ {
		w.UE(0) // bit_rate_value_minus1
		w.UE(0) // cpb_size_value_minus1
		w.Flag(false)
	}
	w.U(5, uint32(max(h.InitialCpbRemovalDelayLength, 1)-1))
	w.U(5, uint32(max(h.CpbRemovalDelayLength, 1)-1))
	w.U(5, uint32(max(h.DpbOutputDelayLength, 1)-1))
	w.U(5, uint32(h.TimeOffsetLength))
}

// WritePPS encodes pps (interpreted with sps) as a PPS NAL unit (escaped,
// NAL header included, nal_ref_idc 3). Slice groups are not supported.
// The tail (transform_8x8_mode_flag and later) is written when
// Transform8x8Mode, PicScalingMatrixPresent or a second chroma QP offset
// different from the first needs it.
func WritePPS(pps *PPS, sps *SPS) ([]byte, error) {
	switch {
	case pps == nil || sps == nil:
		return nil, invalidf("nil parameter set")
	case pps.ID < 0 || pps.ID > 255 || sps.ID != pps.SPSID:
		return nil, invalidf("PPS id %d / SPS id %d", pps.ID, pps.SPSID)
	case pps.NumSliceGroups > 1:
		return nil, unsupportedf("writing slice groups")
	case pps.NumRefIdxL0DefaultActive < 1 || pps.NumRefIdxL0DefaultActive > 32 ||
		pps.NumRefIdxL1DefaultActive < 1 || pps.NumRefIdxL1DefaultActive > 32:
		return nil, invalidf("num_ref_idx_default_active %d/%d", pps.NumRefIdxL0DefaultActive, pps.NumRefIdxL1DefaultActive)
	case pps.WeightedBipredIdc < 0 || pps.WeightedBipredIdc > 2:
		return nil, invalidf("weighted_bipred_idc %d", pps.WeightedBipredIdc)
	}
	var w BitWriter
	w.U(8, 0x60|NALPPS)
	w.UE(uint32(pps.ID))
	w.UE(uint32(pps.SPSID))
	w.Flag(pps.EntropyCodingMode)
	w.Flag(pps.BottomFieldPicOrderInFramePresent)
	w.UE(0) // num_slice_groups_minus1
	w.UE(uint32(pps.NumRefIdxL0DefaultActive - 1))
	w.UE(uint32(pps.NumRefIdxL1DefaultActive - 1))
	w.Flag(pps.WeightedPred)
	w.U(2, uint32(pps.WeightedBipredIdc))
	w.SE(int32(pps.PicInitQP - 26))
	w.SE(int32(pps.PicInitQS - 26))
	w.SE(int32(pps.ChromaQPIndexOffset))
	w.Flag(pps.DeblockingFilterControlPresent)
	w.Flag(pps.ConstrainedIntraPred)
	w.Flag(pps.RedundantPicCntPresent)
	if pps.Transform8x8Mode || pps.PicScalingMatrixPresent || pps.SecondChromaQPIndexOffset != pps.ChromaQPIndexOffset {
		w.Flag(pps.Transform8x8Mode)
		w.Flag(pps.PicScalingMatrixPresent)
		if pps.PicScalingMatrixPresent {
			n := 6
			if pps.Transform8x8Mode {
				if sps.ChromaFormatIdc == 3 {
					n += 6
				} else {
					n += 2
				}
			}
			writeScalingLists(&w, n, &pps.ScalingList4x4, &pps.ScalingList8x8)
		}
		w.SE(int32(pps.SecondChromaQPIndexOffset))
	}
	w.TrailingBits()
	return Escape(nil, w.Bytes()), nil
}

// WriteSliceHeader writes the NAL header byte and slice_header() of h
// (an RBSP, not escaped) to w. NALRefIdc, NALType (1 or 5) and IDR come
// from h. NumRefIdxActiveOverride is honoured: when it is false the
// active counts must equal the PPS defaults. The caller appends
// slice_data() (after cabac_alignment_one_bit for CABAC) and the
// trailing bits, then escapes the result with Escape.
func WriteSliceHeader(w *BitWriter, h *SliceHeader, sps *SPS, pps *PPS) error {
	if h == nil || sps == nil || pps == nil {
		return invalidf("nil argument")
	}
	if h.NALType != NALSlice && h.NALType != NALSliceIDR {
		return invalidf("NAL type %d", h.NALType)
	}
	if h.IDR != (h.NALType == NALSliceIDR) {
		return invalidf("IDR flag does not match NAL type")
	}
	if h.SliceTypeRaw%5 != h.SliceType || h.SliceTypeRaw < 0 || h.SliceTypeRaw > 9 {
		return invalidf("slice_type %d/%d", h.SliceTypeRaw, h.SliceType)
	}
	if pps.NumSliceGroups > 1 {
		return unsupportedf("writing slice groups")
	}
	if !h.IsI() && !h.NumRefIdxActiveOverride && (h.NumRefIdxL0Active != pps.NumRefIdxL0DefaultActive ||
		(h.IsB() && h.NumRefIdxL1Active != pps.NumRefIdxL1DefaultActive)) {
		return invalidf("num_ref_idx_active differs from the PPS default without override")
	}
	if h.NumMMCO > MaxMMCOs || h.NumRefPicListMod[0] > MaxRefIdxActive+1 || h.NumRefPicListMod[1] > MaxRefIdxActive+1 {
		return invalidf("too many list entries")
	}
	w.U(8, uint32(h.NALRefIdc&3)<<5|uint32(h.NALType))
	w.UE(uint32(h.FirstMbInSlice))
	w.UE(uint32(h.SliceTypeRaw))
	w.UE(uint32(h.PPSID))
	if sps.SeparateColourPlane {
		w.U(2, uint32(h.ColourPlaneID))
	}
	w.U(sps.Log2MaxFrameNum, uint32(h.FrameNum))
	if !sps.FrameMbsOnly {
		w.Flag(h.FieldPic)
		if h.FieldPic {
			w.Flag(h.BottomField)
		}
	}
	if h.IDR {
		w.UE(uint32(h.IDRPicID))
	}
	if sps.PicOrderCntType == 0 {
		w.U(sps.Log2MaxPOCLsb, uint32(h.PicOrderCntLsb))
		if pps.BottomFieldPicOrderInFramePresent && !h.FieldPic {
			w.SE(h.DeltaPicOrderCntBottom)
		}
	}
	if sps.PicOrderCntType == 1 && !sps.DeltaPicOrderAlwaysZero {
		w.SE(h.DeltaPicOrderCnt[0])
		if pps.BottomFieldPicOrderInFramePresent && !h.FieldPic {
			w.SE(h.DeltaPicOrderCnt[1])
		}
	}
	if pps.RedundantPicCntPresent {
		w.UE(uint32(h.RedundantPicCnt))
	}
	if h.IsB() {
		w.Flag(h.DirectSpatialMvPred)
	}
	if !h.IsI() {
		w.Flag(h.NumRefIdxActiveOverride)
		if h.NumRefIdxActiveOverride {
			w.UE(uint32(h.NumRefIdxL0Active - 1))
			if h.IsB() {
				w.UE(uint32(h.NumRefIdxL1Active - 1))
			}
		}
	}
	for list := 0; list < 2; list++ {
		if (list == 0 && h.IsI()) || (list == 1 && !h.IsB()) {
			continue
		}
		w.Flag(h.RefPicListModFlag[list])
		if h.RefPicListModFlag[list] {
			for i := 0; i < h.NumRefPicListMod[list]; i++ {
				m := h.RefPicListMod[list][i]
				w.UE(uint32(m.Idc))
				w.UE(uint32(m.Value))
			}
			w.UE(3)
		}
	}
	if (pps.WeightedPred && h.IsP()) || (pps.WeightedBipredIdc == 1 && h.IsB()) {
		w.UE(uint32(h.LumaLog2WeightDenom))
		cat := sps.ChromaArrayType()
		if cat != 0 {
			w.UE(uint32(h.ChromaLog2WeightDenom))
		}
		for list := 0; list < 2; list++ {
			n := h.NumRefIdxL0Active
			if list == 1 {
				if !h.IsB() {
					break
				}
				n = h.NumRefIdxL1Active
			}
			pw := &h.PredWeight[list]
			for i := 0; i < n && i < MaxRefIdxActive; i++ {
				w.Flag(pw.LumaWeightFlag[i])
				if pw.LumaWeightFlag[i] {
					w.SE(int32(pw.LumaWeight[i]))
					w.SE(int32(pw.LumaOffset[i]))
				}
				if cat != 0 {
					w.Flag(pw.ChromaWeightFlag[i])
					if pw.ChromaWeightFlag[i] {
						for j := 0; j < 2; j++ {
							w.SE(int32(pw.ChromaWeight[i][j]))
							w.SE(int32(pw.ChromaOffset[i][j]))
						}
					}
				}
			}
		}
	}
	if h.NALRefIdc != 0 {
		if h.IDR {
			w.Flag(h.NoOutputOfPriorPics)
			w.Flag(h.LongTermReference)
		} else {
			w.Flag(h.AdaptiveRefPicMarking)
			if h.AdaptiveRefPicMarking {
				for i := 0; i < h.NumMMCO; i++ {
					m := h.MMCO[i]
					w.UE(uint32(m.Op))
					if m.Op == 1 || m.Op == 3 {
						w.UE(uint32(m.DifferenceOfPicNumsMinus1))
					}
					if m.Op == 2 {
						w.UE(uint32(m.LongTermPicNum))
					}
					if m.Op == 3 || m.Op == 6 {
						w.UE(uint32(m.LongTermFrameIdx))
					}
					if m.Op == 4 {
						w.UE(uint32(m.MaxLongTermFrameIdxPlus1))
					}
				}
				w.UE(0)
			}
		}
	}
	if pps.EntropyCodingMode && !h.IsI() {
		w.UE(uint32(h.CabacInitIdc))
	}
	w.SE(int32(h.SliceQPDelta))
	if h.SliceType == SliceSP || h.SliceType == SliceSI {
		if h.SliceType == SliceSP {
			w.Flag(h.SPForSwitch)
		}
		w.SE(int32(h.SliceQSDelta))
	}
	if pps.DeblockingFilterControlPresent {
		w.UE(uint32(h.DisableDeblockingFilterIdc))
		if h.DisableDeblockingFilterIdc != 1 {
			w.SE(int32(h.SliceAlphaC0OffsetDiv2))
			w.SE(int32(h.SliceBetaOffsetDiv2))
		}
	}
	return nil
}

// WriteAUD returns an access unit delimiter NAL unit with the given
// primary_pic_type (0..7; 0 = I, 1 = I/P, 2 = I/P/B, 7 = any).
func WriteAUD(primaryPicType int) []byte {
	var w BitWriter
	w.U(8, NALAUD)
	w.U(3, uint32(primaryPicType&7))
	w.TrailingBits()
	return Escape(nil, w.Bytes())
}

// WebRTCVUI returns a VUI with timing information (time scale 2*fps, as
// encoders conventionally signal frame rate) and a bitstream restriction
// of max_num_reorder_frames 0 and max_dec_frame_buffering maxDecFrames,
// as real-time receivers want: every frame is output as soon as it is
// decoded.
func WebRTCVUI(fps uint32, maxDecFrames int) VUI {
	return VUI{
		TimingInfoPresent:              fps > 0,
		NumUnitsInTick:                 1,
		TimeScale:                      2 * fps,
		BitstreamRestriction:           true,
		MotionVectorsOverPicBoundaries: true,
		Log2MaxMvLengthHorizontal:      16,
		Log2MaxMvLengthVertical:        16,
		MaxNumReorderFrames:            0,
		MaxDecFrameBuffering:           maxDecFrames,
	}
}
