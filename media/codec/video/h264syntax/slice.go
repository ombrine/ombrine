package h264syntax

import "math/bits"

// Slice types (slice_type % 5, Table 7-6).
const (
	SliceP  = 0
	SliceB  = 1
	SliceI  = 2
	SliceSP = 3
	SliceSI = 4
)

// Limits of the slice header loops.
const (
	MaxRefIdxActive = 32 // num_ref_idx_lX_active_minus1+1 for field pictures
	MaxMMCOs        = 66 // memory_management_control_operation entries kept
)

// RefPicListMod is one ref_pic_list_modification() entry.
type RefPicListMod struct {
	Idc int // modification_of_pic_nums_idc: 0, 1 or 2 (3 ends the list and is not stored)
	// AbsDiffPicNumMinus1 (Idc 0, 1) or LongTermPicNum (Idc 2).
	Value int
}

// MMCO is one memory_management_control_operation entry.
type MMCO struct {
	Op                        int // 1..6 (0 ends the list and is not stored)
	DifferenceOfPicNumsMinus1 int // ops 1, 3
	LongTermPicNum            int // op 2
	LongTermFrameIdx          int // ops 3, 6
	MaxLongTermFrameIdxPlus1  int // op 4
}

// PredWeight holds the explicit weights of one reference list.
type PredWeight struct {
	LumaWeightFlag   [MaxRefIdxActive]bool
	LumaWeight       [MaxRefIdxActive]int16
	LumaOffset       [MaxRefIdxActive]int16
	ChromaWeightFlag [MaxRefIdxActive]bool
	ChromaWeight     [MaxRefIdxActive][2]int16
	ChromaOffset     [MaxRefIdxActive][2]int16
}

// SliceHeader is a parsed slice_header() (7.3.3) with the NAL header
// fields. Derived values are noted.
type SliceHeader struct {
	NALRefIdc int
	NALType   int
	IDR       bool // IdrPicFlag

	FirstMbInSlice         int
	SliceTypeRaw           int // slice_type, 0..9
	SliceType              int // slice_type % 5
	PPSID                  int
	ColourPlaneID          int
	FrameNum               int
	FieldPic               bool
	BottomField            bool
	IDRPicID               int
	PicOrderCntLsb         int
	DeltaPicOrderCntBottom int32
	DeltaPicOrderCnt       [2]int32
	RedundantPicCnt        int

	DirectSpatialMvPred     bool
	NumRefIdxActiveOverride bool
	NumRefIdxL0Active       int // final value (PPS default or override), 0 for I/SI
	NumRefIdxL1Active       int // final value, 0 unless B

	RefPicListModFlag [2]bool
	RefPicListMod     [2][MaxRefIdxActive + 1]RefPicListMod
	NumRefPicListMod  [2]int

	// Explicit weighted prediction, present when HasPredWeightTable.
	HasPredWeightTable    bool
	LumaLog2WeightDenom   int
	ChromaLog2WeightDenom int
	PredWeight            [2]PredWeight

	// dec_ref_pic_marking()
	NoOutputOfPriorPics   bool
	LongTermReference     bool
	AdaptiveRefPicMarking bool
	MMCO                  [MaxMMCOs]MMCO
	NumMMCO               int
	// DecRefPicMarkingBits is the size in bits of dec_ref_pic_marking()
	// (some hardware APIs ask for it), 0 when absent.
	DecRefPicMarkingBits int

	CabacInitIdc int
	SliceQPDelta int
	SPForSwitch  bool
	SliceQSDelta int

	DisableDeblockingFilterIdc int
	SliceAlphaC0OffsetDiv2     int
	SliceBetaOffsetDiv2        int

	SliceGroupChangeCycle int

	// HeaderBits is the size of the NAL header and slice_header() in RBSP
	// bits (emulation prevention bytes removed): the bit offset of
	// slice_data() from the start of the NAL unit, VA-API's
	// slice_data_bit_offset. For CABAC, slice_data() starts with
	// cabac_alignment_one_bit up to the next byte boundary.
	HeaderBits int
	// HeaderEPB is the number of emulation prevention bytes removed
	// within the first HeaderBits bits. The offset in the escaped NAL is
	// HeaderBits + 8*HeaderEPB.
	HeaderEPB int
}

// IsI etc. report the slice type class.
func (h *SliceHeader) IsI() bool { return h.SliceType == SliceI || h.SliceType == SliceSI }
func (h *SliceHeader) IsB() bool { return h.SliceType == SliceB }
func (h *SliceHeader) IsP() bool { return h.SliceType == SliceP || h.SliceType == SliceSP }

// MbaffFrame reports MbaffFrameFlag.
func (h *SliceHeader) MbaffFrame(sps *SPS) bool { return sps.MbAdaptiveFrameField && !h.FieldPic }

// SliceHeaderPPSID returns the pic_parameter_set_id of a slice NAL unit
// (escaped, with NAL header) without needing any parameter set.
func SliceHeaderPPSID(nal []byte) (int, error) {
	if len(nal) < 2 {
		return 0, corruptf("slice NAL too short")
	}
	r := NewEscapedBitReader(nal[1:])
	r.UE() // first_mb_in_slice
	r.ueMax(9, "slice_type")
	id := r.ueMax(255, "pic_parameter_set_id")
	return id, r.Err()
}

// ParseSliceHeader parses the header of a slice NAL unit (types 1 and 5;
// escaped, starting with the NAL header byte) with its PPS and SPS (the
// caller looks the PPS up by SliceHeaderPPSID). It fills h.
func ParseSliceHeader(h *SliceHeader, nal []byte, pps *PPS, sps *SPS) (err error) {
	defer recoverErr(&err)
	var r BitReader
	return parseSliceHeader(&r, h, nal, pps, sps)
}

func parseSliceHeader(r *BitReader, h *SliceHeader, nal []byte, pps *PPS, sps *SPS) error {
	nh, err := ParseNALHeader(nal)
	if err != nil {
		return err
	}
	switch nh.Type {
	case NALSlice, NALSliceIDR:
	case NALSliceDPA, NALSliceDPB, NALSliceDPC:
		return unsupportedf("data partitioning")
	default:
		return corruptf("NAL type %d is not a slice", nh.Type)
	}
	if pps == nil || sps == nil || pps.SPS != sps {
		return corruptf("slice without matching parameter sets")
	}
	*h = SliceHeader{NALRefIdc: nh.RefIdc, NALType: nh.Type, IDR: nh.Type == NALSliceIDR}
	r.reset(nal, true)
	r.U(8)
	picSizeInMbs := sps.PicWidthInMbs * sps.FrameHeightInMbs()
	h.FirstMbInSlice = r.ueMax(uint32(picSizeInMbs-1), "first_mb_in_slice")
	h.SliceTypeRaw = r.ueMax(9, "slice_type")
	h.SliceType = h.SliceTypeRaw % 5
	h.PPSID = r.ueMax(255, "pic_parameter_set_id")
	if err := r.Err(); err != nil {
		return err
	}
	if h.PPSID != pps.ID {
		return corruptf("slice refers to PPS %d, got %d", h.PPSID, pps.ID)
	}
	if h.IDR && !h.IsI() {
		return corruptf("IDR slice of type %d", h.SliceTypeRaw)
	}
	if h.NALRefIdc == 0 && h.IDR {
		return corruptf("IDR slice with nal_ref_idc 0")
	}
	if sps.SeparateColourPlane {
		h.ColourPlaneID = int(r.U(2))
		if r.Err() == nil && h.ColourPlaneID > 2 {
			return corruptf("colour_plane_id 3")
		}
	}
	h.FrameNum = int(r.U(sps.Log2MaxFrameNum))
	if !sps.FrameMbsOnly {
		h.FieldPic = r.Flag()
		if h.FieldPic {
			h.BottomField = r.Flag()
		}
	}
	if r.Err() == nil {
		mbs := picSizeInMbs
		if h.FieldPic {
			mbs /= 2
		}
		first := h.FirstMbInSlice
		if h.MbaffFrame(sps) {
			first *= 2
		}
		if first >= mbs {
			return corruptf("first_mb_in_slice %d out of range", h.FirstMbInSlice)
		}
	}
	if h.IDR {
		if h.FrameNum != 0 {
			return corruptf("IDR picture with frame_num %d", h.FrameNum)
		}
		h.IDRPicID = r.ueMax(65535, "idr_pic_id")
	}
	if sps.PicOrderCntType == 0 {
		h.PicOrderCntLsb = int(r.U(sps.Log2MaxPOCLsb))
		if pps.BottomFieldPicOrderInFramePresent && !h.FieldPic {
			h.DeltaPicOrderCntBottom = int32(r.seRange(-(1<<31 - 1), 1<<31-1, "delta_pic_order_cnt_bottom"))
		}
	}
	if sps.PicOrderCntType == 1 && !sps.DeltaPicOrderAlwaysZero {
		h.DeltaPicOrderCnt[0] = int32(r.seRange(-(1<<31 - 1), 1<<31-1, "delta_pic_order_cnt[0]"))
		if pps.BottomFieldPicOrderInFramePresent && !h.FieldPic {
			h.DeltaPicOrderCnt[1] = int32(r.seRange(-(1<<31 - 1), 1<<31-1, "delta_pic_order_cnt[1]"))
		}
	}
	if pps.RedundantPicCntPresent {
		h.RedundantPicCnt = r.ueMax(127, "redundant_pic_cnt")
	}
	if h.IsB() {
		h.DirectSpatialMvPred = r.Flag()
	}
	if !h.IsI() {
		h.NumRefIdxL0Active = pps.NumRefIdxL0DefaultActive
		if h.IsB() {
			h.NumRefIdxL1Active = pps.NumRefIdxL1DefaultActive
		}
		h.NumRefIdxActiveOverride = r.Flag()
		if h.NumRefIdxActiveOverride {
			h.NumRefIdxL0Active = 1 + r.ueMax(31, "num_ref_idx_l0_active_minus1")
			if h.IsB() {
				h.NumRefIdxL1Active = 1 + r.ueMax(31, "num_ref_idx_l1_active_minus1")
			}
		}
		max := 16
		if h.FieldPic {
			max = 32
		}
		if r.Err() == nil && (h.NumRefIdxL0Active > max || h.NumRefIdxL1Active > max) {
			return corruptf("num_ref_idx_active %d/%d exceeds %d", h.NumRefIdxL0Active, h.NumRefIdxL1Active, max)
		}
	}
	// ref_pic_list_modification()
	maxPicNum := sps.MaxFrameNum()
	if h.FieldPic {
		maxPicNum *= 2
	}
	for list := 0; list < 2; list++ {
		if (list == 0 && h.IsI()) || (list == 1 && !h.IsB()) {
			continue
		}
		h.RefPicListModFlag[list] = r.Flag()
		if !h.RefPicListModFlag[list] {
			continue
		}
		n := h.NumRefIdxL0Active
		if list == 1 {
			n = h.NumRefIdxL1Active
		}
		for {
			if r.Err() != nil {
				return r.Err()
			}
			idc := r.ueMax(3, "modification_of_pic_nums_idc")
			if idc == 3 {
				break
			}
			if h.NumRefPicListMod[list] >= n+1 {
				return corruptf("too many ref_pic_list_modification entries")
			}
			m := RefPicListMod{Idc: idc}
			if idc < 2 {
				m.Value = r.ueMax(uint32(maxPicNum-1), "abs_diff_pic_num_minus1")
			} else {
				m.Value = r.ueMax(uint32(maxPicNum-1), "long_term_pic_num")
			}
			h.RefPicListMod[list][h.NumRefPicListMod[list]] = m
			h.NumRefPicListMod[list]++
		}
	}
	if (pps.WeightedPred && h.IsP()) || (pps.WeightedBipredIdc == 1 && h.IsB()) {
		h.HasPredWeightTable = true
		h.LumaLog2WeightDenom = r.ueMax(7, "luma_log2_weight_denom")
		cat := sps.ChromaArrayType()
		if cat != 0 {
			h.ChromaLog2WeightDenom = r.ueMax(7, "chroma_log2_weight_denom")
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
			for i := 0; i < n && r.Err() == nil; i++ {
				pw.LumaWeight[i] = int16(1 << uint(h.LumaLog2WeightDenom))
				pw.LumaWeightFlag[i] = r.Flag()
				if pw.LumaWeightFlag[i] {
					pw.LumaWeight[i] = int16(r.seRange(-128, 127, "luma_weight"))
					pw.LumaOffset[i] = int16(r.seRange(-128, 127, "luma_offset"))
				}
				if cat != 0 {
					pw.ChromaWeight[i] = [2]int16{int16(1 << uint(h.ChromaLog2WeightDenom)), int16(1 << uint(h.ChromaLog2WeightDenom))}
					pw.ChromaWeightFlag[i] = r.Flag()
					if pw.ChromaWeightFlag[i] {
						for j := 0; j < 2; j++ {
							pw.ChromaWeight[i][j] = int16(r.seRange(-128, 127, "chroma_weight"))
							pw.ChromaOffset[i][j] = int16(r.seRange(-128, 127, "chroma_offset"))
						}
					}
				}
			}
		}
	}
	if h.NALRefIdc != 0 {
		start := r.BitPos()
		if h.IDR {
			h.NoOutputOfPriorPics = r.Flag()
			h.LongTermReference = r.Flag()
		} else {
			h.AdaptiveRefPicMarking = r.Flag()
			if h.AdaptiveRefPicMarking {
				for {
					if r.Err() != nil {
						return r.Err()
					}
					op := r.ueMax(6, "memory_management_control_operation")
					if op == 0 {
						break
					}
					if h.NumMMCO >= MaxMMCOs {
						return corruptf("more than %d memory_management_control_operations", MaxMMCOs)
					}
					m := MMCO{Op: op}
					if op == 1 || op == 3 {
						m.DifferenceOfPicNumsMinus1 = r.ueMax(uint32(maxPicNum-1), "difference_of_pic_nums_minus1")
					}
					if op == 2 {
						m.LongTermPicNum = r.ueMax(uint32(maxPicNum-1), "long_term_pic_num")
					}
					if op == 3 || op == 6 {
						m.LongTermFrameIdx = r.ueMax(15, "long_term_frame_idx")
					}
					if op == 4 {
						m.MaxLongTermFrameIdxPlus1 = r.ueMax(16, "max_long_term_frame_idx_plus1")
					}
					h.MMCO[h.NumMMCO] = m
					h.NumMMCO++
				}
			}
		}
		h.DecRefPicMarkingBits = r.BitPos() - start
	}
	if pps.EntropyCodingMode && !h.IsI() {
		h.CabacInitIdc = r.ueMax(2, "cabac_init_idc")
	}
	qpBdOffsetY := 6 * (sps.BitDepthLuma - 8)
	h.SliceQPDelta = r.seRange(-87, 77, "slice_qp_delta")
	if r.Err() == nil {
		qp := pps.PicInitQP + h.SliceQPDelta
		if qp < -qpBdOffsetY || qp > 51 {
			return corruptf("SliceQPY %d out of range", qp)
		}
	}
	if h.SliceType == SliceSP || h.SliceType == SliceSI {
		if h.SliceType == SliceSP {
			h.SPForSwitch = r.Flag()
		}
		h.SliceQSDelta = r.seRange(-51, 51, "slice_qs_delta")
		if r.Err() == nil {
			if qs := pps.PicInitQS + h.SliceQSDelta; qs < 0 || qs > 51 {
				return corruptf("QSY %d out of range", qs)
			}
		}
	}
	if pps.DeblockingFilterControlPresent {
		h.DisableDeblockingFilterIdc = r.ueMax(2, "disable_deblocking_filter_idc")
		if h.DisableDeblockingFilterIdc != 1 {
			h.SliceAlphaC0OffsetDiv2 = r.seRange(-6, 6, "slice_alpha_c0_offset_div2")
			h.SliceBetaOffsetDiv2 = r.seRange(-6, 6, "slice_beta_offset_div2")
		}
	}
	if pps.NumSliceGroups > 1 && pps.SliceGroupMapType >= 3 && pps.SliceGroupMapType <= 5 {
		mapUnits := sps.PicSizeInMapUnits()
		// Ceil(Log2(PicSizeInMapUnits / SliceGroupChangeRate + 1)).
		v := bits.Len(uint(mapUnits / pps.SliceGroupChangeRate))
		h.SliceGroupChangeCycle = int(r.U(v))
		maxCycle := (mapUnits + pps.SliceGroupChangeRate - 1) / pps.SliceGroupChangeRate
		if r.Err() == nil && h.SliceGroupChangeCycle > maxCycle {
			return corruptf("slice_group_change_cycle out of range")
		}
	}
	if err := r.Err(); err != nil {
		return err
	}
	h.HeaderBits = r.BitPos()
	h.HeaderEPB = r.EPBCount()
	return nil
}
