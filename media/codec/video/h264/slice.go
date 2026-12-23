package h264

// Slice types (slice_type % 5).
const (
	SliceP  = 0
	SliceB  = 1
	SliceI  = 2
	SliceSP = 3
	SliceSI = 4
)

// RefPicListMod is one ref_pic_list_modification operation.
type RefPicListMod struct {
	IDC uint8  // modification_of_pic_nums_idc 0..2 (3 terminates, not stored)
	Val uint32 // abs_diff_pic_num_minus1 or long_term_pic_num
}

// MMCO is one memory_management_control_operation.
type MMCO struct {
	Op                        uint8 // 1..6
	DifferenceOfPicNumsMinus1 uint32
	LongTermPicNum            uint32
	LongTermFrameIdx          uint32
	MaxLongTermFrameIdxPlus1  uint32
}

// PredWeight is a weight and offset pair.
type PredWeight struct{ Weight, Offset int16 }

// PredWeightTable is pred_weight_table() (7.3.3.2). Entries whose flag is
// 0 hold the default weight (1 << denom) and offset 0.
type PredWeightTable struct {
	LumaLog2Denom, ChromaLog2Denom int
	LumaFlag                       [2][32]bool
	ChromaFlag                     [2][32]bool
	Luma                           [2][32]PredWeight
	Chroma                         [2][32][2]PredWeight
}

// SliceHeader is slice_header() (7.3.3) with the derived values backends
// need. Lists are bounded by the spec's maxima.
type SliceHeader struct {
	NALType   uint8
	NALRefIDC uint8
	IDR       bool

	FirstMB                    int
	SliceType                  int // 0..9 as coded
	PPSID                      int
	ColourPlaneID              int
	FrameNum                   int
	FieldPic                   bool
	BottomField                bool
	IDRPicID                   int
	PicOrderCntLsb             int
	DeltaPicOrderCntBottom     int32
	DeltaPicOrderCnt           [2]int32
	RedundantPicCnt            int
	DirectSpatialMVPred        bool
	NumRefIdxActiveOverride    bool
	NumRefIdxActive            [2]int // l0, l1 (0 when the list is unused)
	RefPicListModFlag          [2]bool
	RefPicListMod              [2][]RefPicListMod
	HasPredWeightTable         bool
	PredWeight                 PredWeightTable
	NoOutputOfPriorPics        bool
	LongTermReference          bool
	AdaptiveRefPicMarking      bool
	MMCO                       []MMCO
	CabacInitIDC               int
	SliceQPDelta               int
	SPForSwitch                bool
	SliceQSDelta               int
	DisableDeblockingFilterIDC int
	SliceAlphaC0OffsetDiv2     int
	SliceBetaOffsetDiv2        int
	SliceGroupChangeCycle      int

	// Bit sizes and offsets some stateless APIs ask for. HeaderBits is
	// the RBSP size of the header after the NAL header byte (start of
	// slice_data()); HeaderBitsRaw counts emulation prevention bytes too.
	HeaderBits, HeaderBitsRaw int
	PicOrderCntBits           int // size of pic_order_cnt_lsb .. delta_pic_order_cnt[1]
	DecRefPicMarkingBits      int // size of dec_ref_pic_marking()
	EmulationBytes            int // emulation prevention bytes inside the header
}

// Type returns slice_type % 5.
func (h *SliceHeader) Type() int { return h.SliceType % 5 }

// ParseSliceHeader parses the header of a coded slice NAL unit (type 1 or
// 5). pps and sps look up parameter sets by id.
func ParseSliceHeader(nal []byte, pps func(id int) *PPS, sps func(id int) *SPS) (*SliceHeader, *PPS, *SPS, error) {
	h := &SliceHeader{}
	p, s, err := h.parse(nal, pps, sps)
	if err != nil {
		return nil, nil, nil, err
	}
	return h, p, s, nil
}

func (h *SliceHeader) parse(nal []byte, ppsOf func(id int) *PPS, spsOf func(id int) *SPS) (*PPS, *SPS, error) {
	if len(nal) < 2 {
		return nil, nil, invalidf("empty slice")
	}
	h.NALType = nal[0] & 31
	h.NALRefIDC = (nal[0] >> 5) & 3
	if h.NALType != NALSlice && h.NALType != NALSliceIDR {
		return nil, nil, invalidf("NAL type %d is not a slice", h.NALType)
	}
	h.IDR = h.NALType == NALSliceIDR
	if h.IDR && h.NALRefIDC == 0 {
		return nil, nil, invalidf("IDR slice with nal_ref_idc 0")
	}
	r := newBitReader(nal[1:])
	first := r.ue()
	st := r.ue()
	if st > 9 {
		return nil, nil, invalidf("slice_type %d", st)
	}
	h.SliceType = int(st)
	pid := r.ue()
	if r.err != nil {
		return nil, nil, r.err
	}
	if pid > 255 {
		return nil, nil, invalidf("pic_parameter_set_id %d", pid)
	}
	h.PPSID = int(pid)
	p := ppsOf(h.PPSID)
	if p == nil {
		return nil, nil, invalidf("slice refers to missing PPS %d", pid)
	}
	s := spsOf(p.SPSID)
	if s == nil {
		return nil, nil, invalidf("PPS %d refers to missing SPS %d", pid, p.SPSID)
	}
	t := h.Type()
	if h.IDR && t != SliceI && t != SliceSI {
		return nil, nil, invalidf("IDR picture with a non-intra slice")
	}
	if s.SeparateColourPlane {
		h.ColourPlaneID = int(r.u(2))
		if h.ColourPlaneID > 2 {
			return nil, nil, invalidf("colour_plane_id 3")
		}
	}
	h.FrameNum = int(r.u(s.Log2MaxFrameNum))
	if !s.FrameMbsOnly {
		h.FieldPic = r.flag()
		if h.FieldPic {
			h.BottomField = r.flag()
		}
	}
	mbaff := s.MbAdaptiveFrameField && !h.FieldPic
	picSizeInMbs := s.PicWidthInMbs * s.FrameHeightInMbs()
	if h.FieldPic {
		picSizeInMbs /= 2
	}
	mul := uint32(1)
	if mbaff {
		mul = 2
	}
	if uint64(first)*uint64(mul) >= uint64(picSizeInMbs) {
		return nil, nil, invalidf("first_mb_in_slice %d", first)
	}
	h.FirstMB = int(first)
	if h.IDR && h.FrameNum != 0 {
		return nil, nil, invalidf("IDR with frame_num %d", h.FrameNum)
	}
	if h.IDR {
		v := r.ue()
		if v > 65535 {
			return nil, nil, invalidf("idr_pic_id %d", v)
		}
		h.IDRPicID = int(v)
	}
	pocStart := r.bits
	if s.PicOrderCntType == 0 {
		h.PicOrderCntLsb = int(r.u(s.Log2MaxPicOrderCntLsb))
		if p.BottomFieldPicOrderInFramePresent && !h.FieldPic {
			h.DeltaPicOrderCntBottom = r.se()
		}
	}
	if s.PicOrderCntType == 1 && !s.DeltaPicOrderAlwaysZero {
		h.DeltaPicOrderCnt[0] = r.se()
		if p.BottomFieldPicOrderInFramePresent && !h.FieldPic {
			h.DeltaPicOrderCnt[1] = r.se()
		}
	}
	h.PicOrderCntBits = r.bits - pocStart
	if p.RedundantPicCntPresent {
		v := r.ue()
		if v > 127 {
			return nil, nil, invalidf("redundant_pic_cnt %d", v)
		}
		h.RedundantPicCnt = int(v)
	}
	if t == SliceB {
		h.DirectSpatialMVPred = r.flag()
	}
	maxRef := 16
	if h.FieldPic {
		maxRef = 32
	}
	if t == SliceP || t == SliceSP || t == SliceB {
		h.NumRefIdxActive[0] = p.NumRefIdxDefaultActive[0]
		if t == SliceB {
			h.NumRefIdxActive[1] = p.NumRefIdxDefaultActive[1]
		}
		h.NumRefIdxActiveOverride = r.flag()
		if h.NumRefIdxActiveOverride {
			v := r.ue()
			if v > 31 {
				return nil, nil, invalidf("num_ref_idx_l0_active_minus1 %d", v)
			}
			h.NumRefIdxActive[0] = int(v) + 1
			if t == SliceB {
				v = r.ue()
				if v > 31 {
					return nil, nil, invalidf("num_ref_idx_l1_active_minus1 %d", v)
				}
				h.NumRefIdxActive[1] = int(v) + 1
			}
		}
		if h.NumRefIdxActive[0] > maxRef || h.NumRefIdxActive[1] > maxRef {
			return nil, nil, invalidf("too many active references")
		}
	}
	// ref_pic_list_modification() (7.3.3.1).
	for l := 0; l < 2; l++ {
		if (l == 0 && (t == SliceI || t == SliceSI)) || (l == 1 && t != SliceB) {
			continue
		}
		h.RefPicListModFlag[l] = r.flag()
		if !h.RefPicListModFlag[l] {
			continue
		}
		for n := 0; ; n++ {
			idc := r.ue()
			if r.err != nil {
				return nil, nil, r.err
			}
			if idc == 3 {
				break
			}
			if idc > 5 || n > h.NumRefIdxActive[l] {
				// More operations than list entries + 1 cannot be valid;
				// idc 4/5 are MVC only.
				return nil, nil, invalidf("ref_pic_list_modification")
			}
			v := r.ue()
			if idc <= 1 && v > uint32(2<<s.Log2MaxFrameNum) {
				return nil, nil, invalidf("abs_diff_pic_num_minus1 %d", v)
			}
			h.RefPicListMod[l] = append(h.RefPicListMod[l], RefPicListMod{IDC: uint8(idc), Val: v})
		}
	}
	if (p.WeightedPred && (t == SliceP || t == SliceSP)) || (p.WeightedBipredIDC == 1 && t == SliceB) {
		h.HasPredWeightTable = true
		if err := h.parsePredWeight(r, s, t); err != nil {
			return nil, nil, err
		}
	}
	if h.NALRefIDC != 0 {
		start := r.bits
		if h.IDR {
			h.NoOutputOfPriorPics = r.flag()
			h.LongTermReference = r.flag()
		} else {
			h.AdaptiveRefPicMarking = r.flag()
			if h.AdaptiveRefPicMarking {
				for n := 0; ; n++ {
					op := r.ue()
					if r.err != nil {
						return nil, nil, r.err
					}
					if op == 0 {
						break
					}
					if op > 6 || n >= 66 {
						return nil, nil, invalidf("memory_management_control_operation")
					}
					m := MMCO{Op: uint8(op)}
					if op == 1 || op == 3 {
						m.DifferenceOfPicNumsMinus1 = r.ue()
					}
					if op == 2 {
						m.LongTermPicNum = r.ue()
					}
					if op == 3 || op == 6 {
						m.LongTermFrameIdx = r.ue()
						if m.LongTermFrameIdx > 31 {
							return nil, nil, invalidf("long_term_frame_idx")
						}
					}
					if op == 4 {
						m.MaxLongTermFrameIdxPlus1 = r.ue()
						if m.MaxLongTermFrameIdxPlus1 > 16 {
							return nil, nil, invalidf("max_long_term_frame_idx_plus1")
						}
					}
					h.MMCO = append(h.MMCO, m)
				}
			}
		}
		h.DecRefPicMarkingBits = r.bits - start
	}
	if p.EntropyCodingMode && t != SliceI && t != SliceSI {
		v := r.ue()
		if v > 2 {
			return nil, nil, invalidf("cabac_init_idc %d", v)
		}
		h.CabacInitIDC = int(v)
	}
	h.SliceQPDelta = int(r.se())
	qp := p.PicInitQP + h.SliceQPDelta
	if qp < -6*(s.BitDepthLuma-8) || qp > 51 {
		return nil, nil, invalidf("slice QP %d", qp)
	}
	if t == SliceSP || t == SliceSI {
		if t == SliceSP {
			h.SPForSwitch = r.flag()
		}
		h.SliceQSDelta = int(r.se())
		if qs := p.PicInitQS + h.SliceQSDelta; qs < 0 || qs > 51 {
			return nil, nil, invalidf("slice QS %d", qs)
		}
	}
	if p.DeblockingFilterControlPresent {
		v := r.ue()
		if v > 2 {
			return nil, nil, invalidf("disable_deblocking_filter_idc %d", v)
		}
		h.DisableDeblockingFilterIDC = int(v)
		if v != 1 {
			a, b := r.se(), r.se()
			if a < -6 || a > 6 || b < -6 || b > 6 {
				return nil, nil, invalidf("deblocking offsets")
			}
			h.SliceAlphaC0OffsetDiv2, h.SliceBetaOffsetDiv2 = int(a), int(b)
		}
	}
	if p.NumSliceGroups > 1 && p.SliceGroupMapType >= 3 && p.SliceGroupMapType <= 5 {
		units := s.PicWidthInMbs * s.PicHeightInMapUnits
		n := (units + p.SliceGroupChangeRate - 1) / p.SliceGroupChangeRate
		bits := 0
		for (1 << bits) < n+1 {
			bits++
		}
		h.SliceGroupChangeCycle = int(r.u(bits))
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	h.HeaderBits = r.bits
	h.HeaderBitsRaw = r.rawBitPos()
	h.EmulationBytes = r.epb
	return p, s, nil
}

func (h *SliceHeader) parsePredWeight(r *bitReader, s *SPS, t int) error {
	pw := &h.PredWeight
	v := r.ue()
	if v > 7 {
		return invalidf("luma_log2_weight_denom %d", v)
	}
	pw.LumaLog2Denom = int(v)
	chroma := s.ChromaFormatIDC != 0 && !s.SeparateColourPlane
	if chroma {
		v = r.ue()
		if v > 7 {
			return invalidf("chroma_log2_weight_denom %d", v)
		}
		pw.ChromaLog2Denom = int(v)
	}
	lists := 1
	if t == SliceB {
		lists = 2
	}
	in := func(x int32) bool { return x >= -128 && x <= 127 }
	for l := 0; l < lists; l++ {
		for i := 0; i < h.NumRefIdxActive[l]; i++ {
			pw.Luma[l][i] = PredWeight{Weight: int16(1 << pw.LumaLog2Denom)}
			pw.Chroma[l][i][0] = PredWeight{Weight: int16(1 << pw.ChromaLog2Denom)}
			pw.Chroma[l][i][1] = pw.Chroma[l][i][0]
			if r.flag() {
				w, o := r.se(), r.se()
				if !in(w) || !in(o) {
					return invalidf("luma weight")
				}
				pw.LumaFlag[l][i] = true
				pw.Luma[l][i] = PredWeight{int16(w), int16(o)}
			}
			if chroma && r.flag() {
				pw.ChromaFlag[l][i] = true
				for c := 0; c < 2; c++ {
					w, o := r.se(), r.se()
					if !in(w) || !in(o) {
						return invalidf("chroma weight")
					}
					pw.Chroma[l][i][c] = PredWeight{int16(w), int16(o)}
				}
			}
			if r.err != nil {
				return r.err
			}
		}
	}
	return nil
}
