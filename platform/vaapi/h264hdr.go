package vaapi

// Minimal H.264 header writer for the encoder's packed headers (SPS,
// PPS and slice header of the IPPP, single-slice, frame-only streams
// this backend produces). ITU-T H.264 sections 7.3.2.1, 7.3.2.2, 7.3.3.
// TODO: switch to media/codec/video/h264syntax's writer once it lands
// (seat 9 sub-task) and drop this file.

type bitWriter struct {
	b    []byte
	cur  uint64
	nbit uint
	n    int // total bits
}

func (w *bitWriter) u(n uint, v uint32) {
	for n > 0 {
		k := n
		if k > 32 {
			k = 32
		}
		n -= k
		w.cur = w.cur<<k | uint64(v>>n)&(1<<k-1)
		w.nbit += k
		w.n += int(k)
		for w.nbit >= 8 {
			w.nbit -= 8
			w.b = append(w.b, byte(w.cur>>w.nbit))
		}
	}
}

func (w *bitWriter) flag(b bool) {
	if b {
		w.u(1, 1)
	} else {
		w.u(1, 0)
	}
}

func (w *bitWriter) ue(v uint32) {
	x := uint64(v) + 1
	n := uint(0)
	for t := x; t > 1; t >>= 1 {
		n++
	}
	w.u(n, 0)
	w.u(n+1, uint32(x))
}

func (w *bitWriter) se(v int32) {
	if v > 0 {
		w.ue(uint32(2*v - 1))
	} else {
		w.ue(uint32(-2 * v))
	}
}

// trailing writes rbsp_trailing_bits.
func (w *bitWriter) trailing() {
	w.u(1, 1)
	for w.nbit != 0 {
		w.u(1, 0)
	}
}

// bytes flushes a partial byte (zero padded) and returns the RBSP and
// the exact bit count.
func (w *bitWriter) bytes() ([]byte, int) {
	b := w.b
	if w.nbit > 0 {
		b = append(b, byte(w.cur<<(8-w.nbit)))
	}
	return b, w.n
}

// annexB prepends a 4-byte start code and the NAL header to rbsp and
// inserts emulation-prevention bytes. bits is the RBSP bit count; the
// returned bit length counts the whole escaped NAL with start code (the
// final partial byte included only up to bits).
func annexB(nalRefIdc, nalType int, rbsp []byte, bits int) ([]byte, int) {
	out := []byte{0, 0, 0, 1, byte(nalRefIdc<<5 | nalType)}
	zeros := 0
	added := 0
	for _, c := range rbsp {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			added++
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out, 40 + bits + 8*added
}

// h264SeqHeader holds what the encoder writes into its SPS and PPS.
type h264SeqHeader struct {
	profileIdc      uint8
	constraintFlags uint8 // constraint_set0..5 flags in the high bits
	levelIdc        uint8
	mbW, mbH        int
	cropRight       int // in luma pixels (even)
	cropBottom      int
	log2MaxFrameNum int
	log2MaxPOCLsb   int
	numUnitsInTick  uint32
	timeScale       uint32
	cabac           bool
	transform8x8    bool
	maxNumRefFrames int
}

func (h *h264SeqHeader) high() bool { return h.profileIdc >= 100 }

// sps returns the escaped SPS NAL and its bit length.
func (h *h264SeqHeader) sps() ([]byte, int) {
	var w bitWriter
	w.u(8, uint32(h.profileIdc))
	w.u(8, uint32(h.constraintFlags))
	w.u(8, uint32(h.levelIdc))
	w.ue(0) // seq_parameter_set_id
	if h.high() {
		w.ue(1)       // chroma_format_idc 4:2:0
		w.ue(0)       // bit_depth_luma_minus8
		w.ue(0)       // bit_depth_chroma_minus8
		w.flag(false) // qpprime_y_zero_transform_bypass_flag
		w.flag(false) // seq_scaling_matrix_present_flag
	}
	w.ue(uint32(h.log2MaxFrameNum - 4))
	w.ue(0) // pic_order_cnt_type
	w.ue(uint32(h.log2MaxPOCLsb - 4))
	w.ue(uint32(h.maxNumRefFrames))
	w.flag(false) // gaps_in_frame_num_value_allowed_flag
	w.ue(uint32(h.mbW - 1))
	w.ue(uint32(h.mbH - 1))
	w.flag(true) // frame_mbs_only_flag
	w.flag(true) // direct_8x8_inference_flag
	crop := h.cropRight > 0 || h.cropBottom > 0
	w.flag(crop)
	if crop {
		w.ue(0)
		w.ue(uint32(h.cropRight / 2))
		w.ue(0)
		w.ue(uint32(h.cropBottom / 2))
	}
	w.flag(true)  // vui_parameters_present_flag
	w.flag(false) // aspect_ratio_info_present_flag
	w.flag(false) // overscan_info_present_flag
	w.flag(true)  // video_signal_type_present_flag
	w.u(3, 5)     // video_format: unspecified
	w.flag(false) // video_full_range_flag
	w.flag(true)  // colour_description_present_flag
	w.u(8, 6)     // colour_primaries: BT.601 (SMPTE 170M)
	w.u(8, 6)     // transfer_characteristics
	w.u(8, 6)     // matrix_coefficients
	w.flag(false) // chroma_loc_info_present_flag
	timing := h.numUnitsInTick > 0 && h.timeScale > 0
	w.flag(timing)
	if timing {
		w.u(32, h.numUnitsInTick)
		w.u(32, h.timeScale)
		w.flag(false) // fixed_frame_rate_flag
	}
	w.flag(false)                   // nal_hrd_parameters_present_flag
	w.flag(false)                   // vcl_hrd_parameters_present_flag
	w.flag(false)                   // pic_struct_present_flag
	w.flag(true)                    // bitstream_restriction_flag
	w.flag(true)                    // motion_vectors_over_pic_boundaries_flag
	w.ue(0)                         // max_bytes_per_pic_denom
	w.ue(0)                         // max_bits_per_mb_denom
	w.ue(16)                        // log2_max_mv_length_horizontal
	w.ue(16)                        // log2_max_mv_length_vertical
	w.ue(0)                         // max_num_reorder_frames: no reordering, output at once
	w.ue(uint32(h.maxNumRefFrames)) // max_dec_frame_buffering
	w.trailing()
	b, n := w.bytes()
	return annexB(3, 7, b, n)
}

// pps returns the escaped PPS NAL and its bit length.
func (h *h264SeqHeader) pps() ([]byte, int) {
	var w bitWriter
	w.ue(0) // pic_parameter_set_id
	w.ue(0) // seq_parameter_set_id
	w.flag(h.cabac)
	w.flag(false) // bottom_field_pic_order_in_frame_present_flag
	w.ue(0)       // num_slice_groups_minus1
	w.ue(0)       // num_ref_idx_l0_default_active_minus1
	w.ue(0)       // num_ref_idx_l1_default_active_minus1
	w.flag(false) // weighted_pred_flag
	w.u(2, 0)     // weighted_bipred_idc
	w.se(0)       // pic_init_qp_minus26
	w.se(0)       // pic_init_qs_minus26
	w.se(0)       // chroma_qp_index_offset
	w.flag(true)  // deblocking_filter_control_present_flag
	w.flag(false) // constrained_intra_pred_flag
	w.flag(false) // redundant_pic_cnt_present_flag
	if h.high() {
		w.flag(h.transform8x8)
		w.flag(false) // pic_scaling_matrix_present_flag
		w.se(0)       // second_chroma_qp_index_offset
	}
	w.trailing()
	b, n := w.bytes()
	return annexB(3, 8, b, n)
}

// h264SliceHeader is what varies per picture.
type h264SliceHeader struct {
	idr       bool
	ref       bool // nal_ref_idc != 0
	sliceType int  // 0 P, 2 I
	frameNum  uint32
	idrPicID  uint32
	pocLsb    uint32
	qpDelta   int32
}

// slice returns the escaped slice NAL header + slice_header() (not byte
// aligned) and its exact bit length.
func (h *h264SeqHeader) slice(s h264SliceHeader) ([]byte, int) {
	var w bitWriter
	w.ue(0) // first_mb_in_slice
	w.ue(uint32(s.sliceType))
	w.ue(0) // pic_parameter_set_id
	w.u(uint(h.log2MaxFrameNum), s.frameNum)
	if s.idr {
		w.ue(s.idrPicID)
	}
	w.u(uint(h.log2MaxPOCLsb), s.pocLsb)
	if s.sliceType == 0 {
		w.flag(true)  // num_ref_idx_active_override_flag
		w.ue(0)       // num_ref_idx_l0_active_minus1
		w.flag(false) // ref_pic_list_modification_flag_l0
	}
	if s.ref {
		if s.idr {
			w.flag(false) // no_output_of_prior_pics_flag
			w.flag(false) // long_term_reference_flag
		} else {
			w.flag(false) // adaptive_ref_pic_marking_mode_flag
		}
	}
	if h.cabac && s.sliceType != 2 {
		w.ue(0) // cabac_init_idc
	}
	w.se(s.qpDelta)
	w.ue(0) // disable_deblocking_filter_idc
	w.se(0) // slice_alpha_c0_offset_div2
	w.se(0) // slice_beta_offset_div2
	b, n := w.bytes()
	nalType, refIdc := 1, 0
	if s.idr {
		nalType = 5
	}
	if s.ref {
		refIdc = 2
		if s.idr {
			refIdc = 3
		}
	}
	return annexB(refIdc, nalType, b, n)
}
