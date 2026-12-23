package h264syntax

import "math/bits"

// PPS is a parsed picture parameter set (7.3.2.2). It is interpreted with
// the SPS it references (SPS), which is kept: when that SPS is replaced
// by a different one, the Session parses the PPS again.
type PPS struct {
	ID                                int  // pic_parameter_set_id, 0..255
	SPSID                             int  // seq_parameter_set_id, 0..31
	EntropyCodingMode                 bool // CABAC
	BottomFieldPicOrderInFramePresent bool

	// Slice groups (FMO). NumSliceGroups > 1 is not supported by hardware
	// decoders; the syntax is parsed and validated fully, but per-map-unit
	// slice_group_id values are not stored.
	NumSliceGroups            int    // 1..8
	SliceGroupMapType         int    // 0..6
	RunLengthMinus1           [8]int // type 0
	TopLeft, BottomRight      [8]int // type 2
	SliceGroupChangeDirection bool   // types 3..5
	SliceGroupChangeRate      int    // types 3..5: slice_group_change_rate_minus1+1

	NumRefIdxL0DefaultActive       int // 1..32
	NumRefIdxL1DefaultActive       int // 1..32
	WeightedPred                   bool
	WeightedBipredIdc              int // 0..2
	PicInitQP                      int // pic_init_qp_minus26+26
	PicInitQS                      int // pic_init_qs_minus26+26
	ChromaQPIndexOffset            int // -12..12
	DeblockingFilterControlPresent bool
	ConstrainedIntraPred           bool
	RedundantPicCntPresent         bool

	Transform8x8Mode        bool
	PicScalingMatrixPresent bool
	// Scaling lists in scan order after the fall-back rules: the SPS lists
	// when PicScalingMatrixPresent is false.
	ScalingList4x4            [6][16]uint8
	ScalingList8x8            [6][64]uint8
	SecondChromaQPIndexOffset int // -12..12 (ChromaQPIndexOffset when absent)

	SPS *SPS   // the SPS this PPS was interpreted with
	Raw []byte // RBSP, NAL header excluded
}

// PPSRefSPSID returns the seq_parameter_set_id a PPS NAL unit refers to,
// without needing the SPS.
func PPSRefSPSID(nal []byte) (ppsID, spsID int, err error) {
	defer recoverErr(&err)
	if len(nal) < 2 {
		return 0, 0, corruptf("PPS too short")
	}
	r := NewEscapedBitReader(nal[1:])
	ppsID = r.ueMax(255, "pic_parameter_set_id")
	spsID = r.ueMax(31, "seq_parameter_set_id")
	return ppsID, spsID, r.Err()
}

// ParsePPS parses a PPS NAL unit (escaped, starting with the NAL header
// byte) with the SPS it references (sps.ID must equal the PPS's
// seq_parameter_set_id).
func ParsePPS(nal []byte, sps *SPS, l Limits) (pps *PPS, err error) {
	defer recoverErr(&err)
	l = l.withDefaults()
	if len(nal) > l.MaxParamSetSize {
		return nil, unsupportedf("PPS of %d bytes", len(nal))
	}
	h, err := ParseNALHeader(nal)
	if err != nil {
		return nil, err
	}
	if h.Type != NALPPS {
		return nil, corruptf("NAL type %d is not a PPS", h.Type)
	}
	rbsp, _ := Unescape(nil, nal[1:])
	return parsePPSRBSP(rbsp, sps)
}

func parsePPSRBSP(rbsp []byte, sps *SPS) (*PPS, error) {
	if sps == nil {
		return nil, corruptf("PPS without SPS")
	}
	r := NewBitReader(rbsp)
	p := &PPS{SPS: sps, Raw: trimTrailingZeros(rbsp)}
	p.ID = r.ueMax(255, "pic_parameter_set_id")
	p.SPSID = r.ueMax(31, "seq_parameter_set_id")
	if r.Err() == nil && p.SPSID != sps.ID {
		return nil, corruptf("PPS refers to SPS %d, got %d", p.SPSID, sps.ID)
	}
	p.EntropyCodingMode = r.Flag()
	p.BottomFieldPicOrderInFramePresent = r.Flag()
	p.NumSliceGroups = 1 + r.ueMax(7, "num_slice_groups_minus1")
	mapUnits := sps.PicSizeInMapUnits()
	if p.NumSliceGroups > 1 && r.Err() == nil {
		p.SliceGroupMapType = r.ueMax(6, "slice_group_map_type")
		switch p.SliceGroupMapType {
		case 0:
			for i := 0; i < p.NumSliceGroups; i++ {
				p.RunLengthMinus1[i] = r.ueMax(uint32(mapUnits-1), "run_length_minus1")
			}
		case 2:
			for i := 0; i < p.NumSliceGroups-1; i++ {
				p.TopLeft[i] = r.ueMax(uint32(mapUnits-1), "top_left")
				p.BottomRight[i] = r.ueMax(uint32(mapUnits-1), "bottom_right")
				if r.Err() == nil && (p.TopLeft[i] > p.BottomRight[i] ||
					p.TopLeft[i]%sps.PicWidthInMbs > p.BottomRight[i]%sps.PicWidthInMbs) {
					return nil, corruptf("slice group rectangle %d invalid", i)
				}
			}
		case 3, 4, 5:
			p.SliceGroupChangeDirection = r.Flag()
			p.SliceGroupChangeRate = 1 + r.ueMax(uint32(mapUnits-1), "slice_group_change_rate_minus1")
		case 6:
			n := 1 + r.ueMax(uint32(mapUnits-1), "pic_size_in_map_units_minus1")
			if r.Err() == nil && n != mapUnits {
				return nil, corruptf("pic_size_in_map_units %d != %d", n, mapUnits)
			}
			v := bits.Len(uint(p.NumSliceGroups - 1))
			for i := 0; i < n && r.Err() == nil; i++ {
				if int(r.U(v)) > p.NumSliceGroups-1 {
					return nil, corruptf("slice_group_id out of range")
				}
			}
		}
	}
	p.NumRefIdxL0DefaultActive = 1 + r.ueMax(31, "num_ref_idx_l0_default_active_minus1")
	p.NumRefIdxL1DefaultActive = 1 + r.ueMax(31, "num_ref_idx_l1_default_active_minus1")
	p.WeightedPred = r.Flag()
	p.WeightedBipredIdc = int(r.U(2))
	if r.Err() == nil && p.WeightedBipredIdc > 2 {
		return nil, corruptf("weighted_bipred_idc 3")
	}
	qpBdOffsetY := 6 * (sps.BitDepthLuma - 8)
	p.PicInitQP = 26 + r.seRange(int32(-(26+qpBdOffsetY)), 25, "pic_init_qp_minus26")
	p.PicInitQS = 26 + r.seRange(-26, 25, "pic_init_qs_minus26")
	p.ChromaQPIndexOffset = r.seRange(-12, 12, "chroma_qp_index_offset")
	p.DeblockingFilterControlPresent = r.Flag()
	p.ConstrainedIntraPred = r.Flag()
	p.RedundantPicCntPresent = r.Flag()
	if err := r.Err(); err != nil {
		return nil, err
	}
	p.ScalingList4x4, p.ScalingList8x8 = sps.ScalingList4x4, sps.ScalingList8x8
	p.SecondChromaQPIndexOffset = p.ChromaQPIndexOffset
	if r.MoreRBSPData() {
		p.Transform8x8Mode = r.Flag()
		p.PicScalingMatrixPresent = r.Flag()
		if p.PicScalingMatrixPresent {
			n := 6
			if p.Transform8x8Mode {
				if sps.ChromaFormatIdc == 3 {
					n += 6
				} else {
					n += 2
				}
			}
			var seq *SPS
			if sps.SeqScalingMatrixPresent {
				seq = sps // fall-back rule B
			}
			parseScalingLists(r, n, &p.ScalingList4x4, &p.ScalingList8x8, seq)
		}
		p.SecondChromaQPIndexOffset = r.seRange(-12, 12, "second_chroma_qp_index_offset")
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	return p, nil
}
