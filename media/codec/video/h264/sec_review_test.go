package h264

import (
	"testing"

	sx "browser/media/codec/video/h264syntax"
)

func makeBasicSPS(id, wMB, hMB int) *sx.SPS {
	return &sx.SPS{
		ProfileIdc: 77, ConstraintFlags: 0x40, LevelIdc: 31, ID: id,
		ChromaFormatIdc: 1, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxFrameNum: 4, PicOrderCntType: 0, Log2MaxPOCLsb: 4,
		MaxNumRefFrames: 1, PicWidthInMbs: wMB, PicHeightInMapUnits: hMB,
		FrameMbsOnly: true, Direct8x8Inference: true,
	}
}

func makeSliceNAL(h *sx.SliceHeader, sps *sx.SPS, pps *sx.PPS) []byte {
	var w sx.BitWriter
	if err := sx.WriteSliceHeader(&w, h, sps, pps); err != nil {
		panic(err)
	}
	w.UE(0)
	w.TrailingBits()
	return sx.Escape(nil, w.Bytes())
}

// TestSecH264CodedDimensionCropBypass verifies an SPS whose coded macroblock
// grid vastly exceeds Limits (e.g. 5120x5120 = 26.2 MP) cannot bypass
// validation by setting a tiny cropping window (16x16).
func TestSecH264CodedDimensionCropBypass(t *testing.T) {
	sps := makeBasicSPS(0, 320, 320) // 5120x5120 coded
	sps.LevelIdc = 52
	sps.FrameCropping = true
	// Crop right & bottom down to 16x16 (crop unit = 2 for 4:2:0 frame_mbs_only)
	sps.CropRight = (5120 - 16) / 2
	sps.CropBottom = (5120 - 16) / 2
	nal, err := sx.WriteSPS(sps)
	if err != nil {
		t.Fatalf("WriteSPS: %v", err)
	}
	lim := Limits{MaxWidth: 1280, MaxHeight: 720, MaxPixels: 1280 * 720}
	if _, err := ParseSPS(nal, lim); err == nil {
		t.Fatalf("ParseSPS accepted 5120x5120 coded SPS cropped to 16x16 under 1280x720 limit")
	}
}

// TestSecH264MidAUSPSReplacementFirstAU verifies replacing the active SPS
// mid-picture inside the very first IDR AU (when v.active is still nil) is
// rejected instead of forwarding an unvalidated/incompatible SPS to the decoder.
func TestSecH264MidAUSPSReplacementFirstAU(t *testing.T) {
	spsOK := makeBasicSPS(0, 2, 2)
	spsBad := makeBasicSPS(0, 2, 2)
	spsBad.ProfileIdc = 244 // High 4:4:4 Predictive (unsupported chroma/bitdepth)
	spsBad.ChromaFormatIdc = 3
	spsBad.BitDepthLuma = 10
	spsBad.BitDepthChroma = 10
	pps := &sx.PPS{ID: 0, SPSID: 0, NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}

	nalSPSOK, err := sx.WriteSPS(spsOK)
	if err != nil {
		t.Fatal(err)
	}
	nalSPSBad, err := sx.WriteSPS(spsBad)
	if err != nil {
		t.Fatal(err)
	}
	nalPPS, err := sx.WritePPS(pps, spsOK)
	if err != nil {
		t.Fatal(err)
	}
	nalSlice := makeSliceNAL(&sx.SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: SliceI,
	}, spsOK, pps)

	auBytes := sx.AppendAnnexB(nil, nalSPSOK, nalPPS, nalSlice, nalSPSBad)
	v := NewValidator(Limits{})
	if _, err := v.Parse(auBytes, AnnexB); err == nil {
		t.Fatalf("Validator accepted mid-AU SPS replacement on first AU (v.active==nil)")
	}
}

// TestSecH264SecondFieldBypassesCheckSPSAndFMO verifies that with
// AllowInterlaced=true and AllowFMO=false, a complementary second field cannot
// bypass checkSPS (e.g. switching to 10-bit/4:4:4 SPS) or hide FMO on field 1.
func TestSecH264SecondFieldBypassesCheckSPSAndFMO(t *testing.T) {
	sps0 := makeBasicSPS(0, 2, 1) // 32x32 interlaced (height = 2*1*16)
	sps0.FrameMbsOnly = false
	sps1 := makeBasicSPS(1, 2, 1)
	sps1.FrameMbsOnly = false
	sps1.ProfileIdc = 244
	sps1.ChromaFormatIdc = 3
	sps1.BitDepthLuma = 10
	sps1.BitDepthChroma = 10

	ppsFMO := &sx.PPS{
		ID: 0, SPSID: 0, NumSliceGroups: 2, SliceGroupMapType: 0,
		RunLengthMinus1:          [8]int{0, 0},
		NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26,
	}
	pps1 := &sx.PPS{
		ID: 1, SPSID: 1, NumSliceGroups: 1,
		NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26,
	}

	nalSPS0, err := sx.WriteSPS(sps0)
	if err != nil {
		t.Fatal(err)
	}
	nalSPS1, err := sx.WriteSPS(sps1)
	if err != nil {
		t.Fatal(err)
	}
	// Write PPS0 with num_slice_groups_minus1=1 (FMO) manually since WritePPS
	// refuses slice groups:
	var pw sx.BitWriter
	pw.U(8, 0x68) // NAL header: ref_idc=3, type=8 (PPS)
	pw.UE(0)      // pps_id=0
	pw.UE(0)      // sps_id=0
	pw.U(1, 0)    // entropy_coding_mode_flag=0
	pw.U(1, 0)    // bottom_field_pic_order_in_frame_present_flag=0
	pw.UE(1)      // num_slice_groups_minus1=1 (2 groups -> FMO)
	pw.UE(0)      // slice_group_map_type=0
	pw.UE(0)      // run_length_minus1[0]=0
	pw.UE(0)      // run_length_minus1[1]=0
	pw.UE(0)      // num_ref_idx_l0_default_active_minus1=0
	pw.UE(0)      // num_ref_idx_l1_default_active_minus1=0
	pw.U(1, 0)    // weighted_pred_flag
	pw.U(2, 0)    // weighted_bipred_idc
	pw.SE(0)      // pic_init_qp_minus26
	pw.SE(0)      // pic_init_qs_minus26
	pw.SE(0)      // chroma_qp_index_offset
	pw.U(1, 0)    // deblocking_filter_control_present_flag
	pw.U(1, 0)    // constrained_intra_pred_flag
	pw.U(1, 0)    // redundant_pic_cnt_present_flag
	pw.TrailingBits()
	nalPPS0 := sx.Escape(nil, pw.Bytes())
	nalPPS1, err := sx.WritePPS(pps1, sps1)
	if err != nil {
		t.Fatal(err)
	}
	// Field 1 (top, FMO PPS0, SPS0). For slice_group_map_type=0, slice_header
	// carries no slice_group_change_cycle, so writing with NumSliceGroups=1
	// emits the exact same valid slice header bytes referencing PPS0.
	ppsFMOHeader := *ppsFMO
	ppsFMOHeader.NumSliceGroups = 1
	f1 := makeSliceNAL(&sx.SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: SliceI,
		PPSID: 0, FieldPic: true, BottomField: false,
	}, sps0, &ppsFMOHeader)
	// Field 2 (bottom, non-FMO PPS1, 10-bit 4:4:4 SPS1)
	f2 := makeSliceNAL(&sx.SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: SliceI,
		PPSID: 1, FieldPic: true, BottomField: true,
	}, sps1, pps1)

	auBytes := sx.AppendAnnexB(nil, nalSPS0, nalSPS1, nalPPS0, nalPPS1, f1, f2)
	v := NewValidator(Limits{AllowInterlaced: true, AllowFMO: false})
	if _, err := v.Parse(auBytes, AnnexB); err == nil {
		t.Fatalf("Validator accepted interlaced AU whose field 1 used FMO and field 2 switched to 10-bit 4:4:4 SPS1")
	}
}

// TestSecH264DuplicateFirstMbInSliceRejected verifies two slices both claiming
// first_mb_in_slice=0 in the same picture are rejected as multi-picture AU.
func TestSecH264DuplicateFirstMbInSliceRejected(t *testing.T) {
	sps := makeBasicSPS(0, 2, 2)
	pps := &sx.PPS{ID: 0, SPSID: 0, NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}
	nalSPS, err := sx.WriteSPS(sps)
	if err != nil {
		t.Fatal(err)
	}
	nalPPS, err := sx.WritePPS(pps, sps)
	if err != nil {
		t.Fatal(err)
	}
	s0 := makeSliceNAL(&sx.SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, FirstMbInSlice: 0, SliceTypeRaw: 7, SliceType: SliceI,
	}, sps, pps)
	s1 := makeSliceNAL(&sx.SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, FirstMbInSlice: 0, SliceTypeRaw: 7, SliceType: SliceI,
	}, sps, pps)
	auBytes := sx.AppendAnnexB(nil, nalSPS, nalPPS, s0, s1)
	v := NewValidator(Limits{})
	if _, err := v.Parse(auBytes, AnnexB); err == nil {
		t.Fatalf("Validator accepted two slices both with first_mb_in_slice=0 in one AU")
	}
}
