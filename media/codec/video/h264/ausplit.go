package h264

import sx "browser/media/codec/video/h264syntax"

// SplitAccessUnits splits an Annex B elementary stream (a .264 file, an
// MPEG-TS PES payload sequence) into access units, using the first-VCL
// detection rules of 7.4.1.2.4: a new picture starts at an access unit
// delimiter, at an SPS/PPS/SEI/prefix NAL after a picture's slices, or at a
// slice whose header differs from the previous picture's in frame_num,
// pic_parameter_set_id, field flags, nal_ref_idc (zero or not), picture
// order count fields, IDR-ness or idr_pic_id. Each returned slice points
// into data. Parameter sets are tracked internally so slice headers can be
// read; NAL units that cannot be parsed start nothing new. At most maxAUs
// units are returned.
func SplitAccessUnits(data []byte, maxAUs int) [][]byte {
	nals, err := SplitNALs(nil, data, AnnexB, 1<<22, 64<<20)
	if err != nil && len(nals) == 0 {
		return nil
	}
	var sps [32]*SPS
	var pps [256]*PPS
	spsOf := func(id int) *SPS { return sps[id] }
	var out [][]byte
	start := -1    // byte offset of the current AU in data
	inPic := false // the current AU has slices
	var last SliceHeader
	offset := func(n NAL) int {
		// NAL data points into data; back up over the start code.
		off := cap(data) - cap(n.Data)
		if off >= 3 && data[off-1] == 1 && data[off-2] == 0 && data[off-3] == 0 {
			off -= 3
			for off > 0 && data[off-1] == 0 && (start < 0 || off > start) {
				off-- // leading_zero_8bits / four-byte start code
			}
		}
		return off
	}
	cut := func(at int) {
		if start >= 0 && at > start && len(out) < maxAUs {
			out = append(out, data[start:at])
		}
		start = at
		inPic = false
	}
	for _, n := range nals {
		off := offset(n)
		if start < 0 {
			start = off
		}
		switch n.Type {
		case NALAUD, NALSPS, NALPPS, NALSEI, NALPrefix, NALSubsetSPS, NALDPS, 17, 18:
			if inPic {
				cut(off)
			}
			switch n.Type {
			case NALSPS:
				if s, err := ParseSPS(n.Data, Limits{}); err == nil {
					sps[s.ID] = s
				}
			case NALPPS:
				if p, err := ParsePPS(n.Data, spsOf); err == nil {
					pps[p.ID] = p
				}
			}
		case NALSlice, NALSliceIDR:
			var h SliceHeader
			id, err := sx.SliceHeaderPPSID(n.Data)
			if err != nil || pps[id] == nil || sps[pps[id].SPSID] == nil {
				continue
			}
			p, s := pps[id], sps[pps[id].SPSID]
			if p.PPS.SPS != s.SPS {
				if p, err = ParsePPS(p.Raw, spsOf); err != nil {
					continue
				}
				pps[id] = p
			}
			if sx.ParseSliceHeader(&h, n.Data, p.PPS, s.SPS) != nil {
				continue
			}
			if inPic && newPicture(&last, &h) {
				cut(off)
			}
			last = h
			inPic = true
		}
	}
	if start >= 0 && len(out) < maxAUs {
		out = append(out, data[start:])
	}
	return out
}

func newPicture(a, b *SliceHeader) bool {
	return a.FrameNum != b.FrameNum || a.PPSID != b.PPSID || a.FieldPic != b.FieldPic ||
		a.BottomField != b.BottomField || (a.NALRefIdc == 0) != (b.NALRefIdc == 0) ||
		a.PicOrderCntLsb != b.PicOrderCntLsb || a.DeltaPicOrderCntBottom != b.DeltaPicOrderCntBottom ||
		a.DeltaPicOrderCnt != b.DeltaPicOrderCnt || a.IDR != b.IDR ||
		(a.IDR && b.IDR && a.IDRPicID != b.IDRPicID)
}
