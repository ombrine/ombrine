package h264

// PPS is a picture parameter set (7.3.2.2).
type PPS struct {
	ID, SPSID                         int
	EntropyCodingMode                 bool // CABAC
	BottomFieldPicOrderInFramePresent bool
	NumSliceGroups                    int // 1..8
	SliceGroupMapType                 int
	NumRefIdxDefaultActive            [2]int // 1..32
	WeightedPred                      bool
	WeightedBipredIDC                 int // 0..2
	PicInitQP, PicInitQS              int // 26 + pic_init_q*_minus26
	ChromaQPIndexOffset               int // -12..12
	DeblockingFilterControlPresent    bool
	ConstrainedIntraPred              bool
	RedundantPicCntPresent            bool
	Transform8x8Mode                  bool
	ScalingMatrixPresent              bool
	ScalingList4x4                    [6][16]uint8 // zig-zag order, after fall-back rule B
	ScalingList8x8                    [6][64]uint8
	SecondChromaQPIndexOffset         int

	// Slice group map parameters (FMO, Baseline and Extended profiles).
	RunLengthMinus1           []uint32
	TopLeft, BottomRight      []uint32
	SliceGroupChangeDirection bool
	SliceGroupChangeRate      int
	SliceGroupID              []uint8 // map type 6

	Raw []byte // escaped NAL unit copy (header byte included)
}

// ParsePPS parses a picture parameter set; sps looks up the SPS it refers
// to (needed for the tail fields and scaling lists).
func ParsePPS(nal []byte, sps func(id int) *SPS) (*PPS, error) {
	if len(nal) < 2 || nal[0]&31 != NALPPS {
		return nil, invalidf("not a PPS")
	}
	if len(nal) > maxParamSetSize {
		return nil, limitf("PPS of %d bytes", len(nal))
	}
	stop := stopBit(nal[1:])
	r := newBitReader(nal[1:])
	p := &PPS{}
	id, sid := r.ue(), r.ue()
	if id > 255 || sid > 31 {
		return nil, invalidf("parameter set id")
	}
	p.ID, p.SPSID = int(id), int(sid)
	s := sps(p.SPSID)
	if s == nil {
		return nil, invalidf("PPS %d refers to missing SPS %d", id, sid)
	}
	p.EntropyCodingMode = r.flag()
	p.BottomFieldPicOrderInFramePresent = r.flag()
	ng := r.ue()
	if ng > 7 {
		return nil, invalidf("num_slice_groups_minus1 %d", ng)
	}
	p.NumSliceGroups = int(ng) + 1
	mapUnits := s.PicWidthInMbs * s.PicHeightInMapUnits
	if p.NumSliceGroups > 1 {
		t := r.ue()
		if t > 6 {
			return nil, invalidf("slice_group_map_type %d", t)
		}
		p.SliceGroupMapType = int(t)
		switch t {
		case 0:
			p.RunLengthMinus1 = make([]uint32, p.NumSliceGroups)
			for i := range p.RunLengthMinus1 {
				p.RunLengthMinus1[i] = r.ue()
				if int(p.RunLengthMinus1[i]) >= mapUnits {
					return nil, invalidf("run_length_minus1")
				}
			}
		case 2:
			p.TopLeft = make([]uint32, p.NumSliceGroups-1)
			p.BottomRight = make([]uint32, p.NumSliceGroups-1)
			for i := range p.TopLeft {
				p.TopLeft[i], p.BottomRight[i] = r.ue(), r.ue()
				if p.TopLeft[i] > p.BottomRight[i] || int(p.BottomRight[i]) >= mapUnits ||
					p.TopLeft[i]%uint32(s.PicWidthInMbs) > p.BottomRight[i]%uint32(s.PicWidthInMbs) {
					return nil, invalidf("slice group rectangle")
				}
			}
		case 3, 4, 5:
			p.SliceGroupChangeDirection = r.flag()
			v := r.ue()
			if int(v) >= mapUnits {
				return nil, invalidf("slice_group_change_rate_minus1")
			}
			p.SliceGroupChangeRate = int(v) + 1
		case 6:
			n := r.ue()
			if int(n)+1 != mapUnits {
				return nil, invalidf("pic_size_in_map_units_minus1")
			}
			bits := 0
			for (1 << bits) < p.NumSliceGroups {
				bits++
			}
			p.SliceGroupID = make([]uint8, mapUnits)
			for i := range p.SliceGroupID {
				p.SliceGroupID[i] = uint8(r.u(bits))
				if r.err != nil {
					return nil, r.err
				}
				if int(p.SliceGroupID[i]) >= p.NumSliceGroups {
					return nil, invalidf("slice_group_id")
				}
			}
		}
	}
	a, b := r.ue(), r.ue()
	if a > 31 || b > 31 {
		return nil, invalidf("num_ref_idx_default_active_minus1")
	}
	p.NumRefIdxDefaultActive = [2]int{int(a) + 1, int(b) + 1}
	p.WeightedPred = r.flag()
	p.WeightedBipredIDC = int(r.u(2))
	if p.WeightedBipredIDC > 2 {
		return nil, invalidf("weighted_bipred_idc 3")
	}
	qpBdOffset := 6 * (s.BitDepthLuma - 8)
	qp, qs := r.se(), r.se()
	if qp < int32(-26-qpBdOffset) || qp > 25 || qs < -26 || qs > 25 {
		return nil, invalidf("pic_init_qp/qs")
	}
	p.PicInitQP, p.PicInitQS = 26+int(qp), 26+int(qs)
	c := r.se()
	if c < -12 || c > 12 {
		return nil, invalidf("chroma_qp_index_offset %d", c)
	}
	p.ChromaQPIndexOffset = int(c)
	p.SecondChromaQPIndexOffset = int(c)
	p.DeblockingFilterControlPresent = r.flag()
	p.ConstrainedIntraPred = r.flag()
	p.RedundantPicCntPresent = r.flag()
	p.ScalingList4x4, p.ScalingList8x8 = s.ScalingList4x4, s.ScalingList8x8
	if r.err != nil {
		return nil, r.err
	}
	if r.moreRBSPData(stop) {
		p.Transform8x8Mode = r.flag()
		p.ScalingMatrixPresent = r.flag()
		if p.ScalingMatrixPresent {
			n := 6
			if p.Transform8x8Mode {
				if s.ChromaFormatIDC == 3 {
					n += 6
				} else {
					n += 2
				}
			}
			// Fall-back rule B uses the SPS lists when the SPS has a
			// matrix; otherwise rule A (defaults).
			var fb4 *[6][16]uint8
			var fb8 *[6][64]uint8
			if s.ScalingMatrixPresent {
				fb4, fb8 = &s.ScalingList4x4, &s.ScalingList8x8
			}
			parseScalingMatrix(r, n, &p.ScalingList4x4, &p.ScalingList8x8, fb4, fb8)
		}
		c := r.se()
		if c < -12 || c > 12 {
			return nil, invalidf("second_chroma_qp_index_offset %d", c)
		}
		p.SecondChromaQPIndexOffset = int(c)
	}
	if r.err != nil {
		return nil, r.err
	}
	p.Raw = append([]byte(nil), nal...)
	return p, nil
}
