package av1

import (
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

type msBitWriter struct {
	buf   []byte
	cur   byte
	nbits uint
}

func (w *msBitWriter) f(v, n int) {
	for i := n - 1; i >= 0; i-- {
		w.cur = (w.cur << 1) | byte((v>>uint(i))&1)
		w.nbits++
		if w.nbits == 8 {
			w.buf = append(w.buf, w.cur)
			w.cur, w.nbits = 0, 0
		}
	}
}

func (w *msBitWriter) flag(b bool) {
	if b {
		w.f(1, 1)
	} else {
		w.f(0, 1)
	}
}

func (w *msBitWriter) trailing() []byte {
	w.flag(true)
	for w.nbits != 0 {
		w.flag(false)
	}
	return w.buf
}

func (w *msBitWriter) byteAlign() {
	for w.nbits != 0 {
		w.flag(false)
	}
}

func secWrapOBU(obuType int, payload []byte) []byte {
	hdr := byte((obuType << 3) | 2) // obu_has_size_field = 1
	out := []byte{hdr}
	sz := len(payload)
	for {
		b := byte(sz & 0x7f)
		sz >>= 7
		if sz != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if sz == 0 {
			break
		}
	}
	return append(out, payload...)
}

// buildSeqHeaderOBU builds a minimal full (non-reduced) AV1 sequence header.
func buildSeqHeaderOBU(maxW, maxH int, widthBits, heightBits int, filmGrain bool) []byte {
	var w msBitWriter
	w.f(0, 3)     // seq_profile = 0
	w.flag(false) // still_picture = 0
	w.flag(false) // reduced_still_picture_header = 0
	w.flag(false) // timing_info_present_flag = 0
	w.flag(false) // initial_display_delay_present_flag = 0
	w.f(0, 5)     // operating_points_cnt_minus_1 = 0
	w.f(0, 12)    // operating_point_idc[0] = 0
	w.f(0, 5)     // seq_level_idx[0] = 0
	w.f(widthBits-1, 4)
	w.f(heightBits-1, 4)
	w.f(maxW-1, widthBits)
	w.f(maxH-1, heightBits)
	w.flag(false) // frame_id_numbers_present_flag
	w.flag(false) // use_128x128_superblock
	w.flag(false) // enable_filter_intra
	w.flag(false) // enable_intra_edge_filter
	w.flag(false) // enable_interintra_compound
	w.flag(false) // enable_masked_compound
	w.flag(false) // enable_warped_motion
	w.flag(false) // enable_dual_filter
	w.flag(false) // enable_order_hint
	w.flag(false) // seq_choose_screen_content_tools = 0
	w.flag(false) // seq_force_screen_content_tools = 0
	w.flag(false) // enable_superres = 0
	w.flag(false) // enable_cdef = 0
	w.flag(false) // enable_restoration = 0
	// color_config():
	w.flag(false) // high_bitdepth = 0 (8-bit)
	w.flag(false) // mono_chrome = 0
	w.flag(false) // color_description_present_flag = 0
	w.flag(false) // color_range = 0
	w.f(0, 2)     // chroma_sample_position = 0
	w.flag(false) // separate_uv_delta_q = 0
	w.flag(filmGrain)
	return secWrapOBU(OBU_SEQUENCE_HEADER, w.trailing())
}

// buildKeyFrameOBU builds an OBU_FRAME key frame with optional frame_size_override
// and optional custom film_grain_params payload writer.
func buildKeyFrameOBU(widthBits, heightBits int, overrideW, overrideH int, writeGrain func(w *msBitWriter)) []byte {
	var w msBitWriter
	w.flag(false) // show_existing_frame = 0
	w.f(0, 2)     // frame_type = KEY_FRAME
	w.flag(true)  // show_frame = 1
	w.flag(false) // disable_cdf_update = 0
	if overrideW > 0 {
		w.flag(true) // frame_size_override_flag = 1
		w.f(overrideW-1, widthBits)
		w.f(overrideH-1, heightBits)
	} else {
		w.flag(false) // frame_size_override_flag = 0
	}
	w.flag(false) // render_and_frame_size_different = 0
	w.flag(false) // disable_frame_end_update_cdf = 0
	// tile_info(): uniform_tile_spacing_flag = 1 (1x1 tiles for <= 64x64; loop while < max)
	w.flag(true) // uniform_tile_spacing_flag = 1
	// For max 64x64 (1 SB x 1 SB), tile_cols_log2 = 0, tile_rows_log2 = 0, no extra bits.
	// For > 64x64, terminate increment loops with 0 flags.
	if overrideW > 64 {
		w.flag(false) // increment_tile_cols_log2 = 0
	}
	if overrideH > 64 {
		w.flag(false) // increment_tile_rows_log2 = 0
	}
	// quantization_params():
	w.f(10, 8)    // base_q_idx = 10
	w.flag(false) // DeltaQYDc = 0
	w.flag(false) // DeltaQUDc = 0
	w.flag(false) // DeltaQUAc = 0
	w.flag(false) // using_qmatrix = 0
	// segmentation_params():
	w.flag(false) // segmentation_enabled = 0
	// delta_q_params():
	w.flag(false) // delta_q_present = 0
	// loop_filter_params():
	w.f(0, 6)     // loop_filter_level[0]
	w.f(0, 6)     // loop_filter_level[1]
	w.f(0, 3)     // loop_filter_sharpness
	w.flag(false) // loop_filter_delta_enabled = 0
	// tx_mode():
	w.flag(false) // tx_mode_select = 0
	// reduced_tx_set:
	w.flag(false)
	// global_motion_params: intra -> none
	if writeGrain != nil {
		writeGrain(&w)
	}
	w.byteAlign()
	// Minimal dummy tile payload
	w.f(0xaa, 8)
	w.f(0x55, 8)
	if overrideW > 64 {
		for i := 0; i < 8; i++ {
			w.f(0x00, 8)
		}
	}
	return secWrapOBU(OBU_FRAME, w.buf)
}

// buildSwitchFrameOBU builds a minimal OBU_FRAME SWITCH_FRAME referencing slot 0
// with apply_grain=1, update_grain=0, film_grain_params_ref_idx=0.
func buildSwitchFrameOBU(widthBits, heightBits, fw, fh int) []byte {
	var w msBitWriter
	w.flag(false) // show_existing_frame = 0
	w.f(3, 2)     // frame_type = SWITCH_FRAME
	w.flag(true)  // show_frame = 1
	// error_resilient_mode implied true; frame_size_override_flag implied true; refresh_frame_flags = 0xff
	w.flag(false) // disable_cdf_update = 0
	// primary_ref_frame = PRIMARY_REF_NONE (error_resilient)
	// ref_frame_idx[0..6] = 0
	for i := 0; i < 7; i++ {
		w.f(0, 3)
	}
	// frame_size (since error_resilient_mode=1):
	w.f(fw-1, widthBits)
	w.f(fh-1, heightBits)
	w.flag(false) // render_and_frame_size_different = 0
	// inter header flags:
	w.flag(false) // allow_high_precision_mv = 0
	w.flag(true)  // is_filter_switchable = 1
	w.flag(false) // is_motion_mode_switchable = 0
	// disable_frame_end_update_cdf = 0 (already false since disable_cdf_update=0 -> read 1 bit)
	w.flag(false)
	// tile_info():
	w.flag(true) // uniform_tile_spacing_flag = 1
	// quantization_params():
	w.f(10, 8)
	w.flag(false)
	w.flag(false)
	w.flag(false)
	w.flag(false)
	// segmentation_params():
	w.flag(false)
	// delta_q_params():
	w.flag(false)
	// loop_filter_params():
	w.f(0, 6)
	w.f(0, 6)
	w.f(0, 3)
	w.flag(false)
	// tx_mode():
	w.flag(false)
	// reference_select:
	w.flag(false)
	// reduced_tx_set:
	w.flag(false)
	// global_motion_params(): 7 refs, each is_global = 0
	for i := 0; i < 7; i++ {
		w.flag(false)
	}
	// film_grain_params() for SWITCH_FRAME (spec 5.9.30):
	w.flag(true)    // apply_grain = 1
	w.f(0x1234, 16) // grain_seed
	w.flag(false)   // update_grain = 0 (MUST be read for SWITCH_FRAME!)
	w.f(0, 3)       // film_grain_params_ref_idx = 0
	w.byteAlign()
	// 2-byte dummy tile payload
	w.f(0x11, 8)
	w.f(0x22, 8)
	return secWrapOBU(OBU_FRAME, w.buf)
}

// TestSecHeaderParserRejectsInvalidFilmGrain verifies HeaderParser validates
// film_grain_params (NumYPoints <= 14 and strictly increasing PointYValue)
// before exporting them to hardware decoders.
func TestSecHeaderParserRejectsInvalidFilmGrain(t *testing.T) {
	seq := buildSeqHeaderOBU(64, 64, 8, 8, true)

	// Case 1: NumYPoints = 15 (> 14).
	kf1 := buildKeyFrameOBU(8, 8, 0, 0, func(w *msBitWriter) {
		w.flag(true) // apply_grain
		w.f(1, 16)   // grain_seed
		w.f(15, 4)   // NumYPoints = 15 (invalid per spec 6.8.20!)
		for i := 0; i < 15; i++ {
			w.f(i*10, 8)
			w.f(10, 8)
		}
		w.flag(false) // chroma_scaling_from_luma
		w.f(0, 4)     // NumCbPoints
		w.f(0, 4)     // NumCrPoints
		w.f(0, 2)     // grain_scaling_minus_8
		w.f(0, 2)     // ar_coeff_lag = 0 (0 luma coeffs)
		w.f(0, 2)     // ar_coeff_shift_minus_6
		w.f(0, 2)     // grain_scale_shift
		w.flag(false) // overlap_flag
		w.flag(false) // clip_to_restricted_range
	})
	p := NewHeaderParser(Options{})
	tu, err := p.Parse(append(append([]byte(nil), seq...), kf1...))
	if err == nil && len(tu.Frames) > 0 && tu.Frames[0].Header.FilmGrain.ApplyGrain && tu.Frames[0].Header.FilmGrain.NumYPoints > 14 {
		t.Fatalf("HeaderParser exported invalid NumYPoints=%d (> 14)", tu.Frames[0].Header.FilmGrain.NumYPoints)
	}
	if err == nil {
		t.Fatalf("HeaderParser accepted NumYPoints=15 without error")
	}

	// Case 2: Non-monotonic PointYValue = [50, 50].
	kf2 := buildKeyFrameOBU(8, 8, 0, 0, func(w *msBitWriter) {
		w.flag(true)
		w.f(1, 16)
		w.f(2, 4)  // NumYPoints = 2
		w.f(50, 8) // PointYValue[0] = 50
		w.f(10, 8) // PointYScaling[0]
		w.f(50, 8) // PointYValue[1] = 50 (not strictly increasing!)
		w.f(10, 8) // PointYScaling[1]
		w.flag(false)
		w.f(0, 4)
		w.f(0, 4)
		w.f(0, 2)
		w.f(0, 2)
		w.f(0, 2)
		w.f(0, 2)
		w.flag(false)
		w.flag(false)
	})
	p2 := NewHeaderParser(Options{})
	if tu2, err := p2.Parse(append(append([]byte(nil), seq...), kf2...)); err == nil {
		t.Fatalf("HeaderParser accepted non-monotonic PointYValue %v", tu2.Frames[0].Header.FilmGrain.PointYValue[:2])
	}
}

// TestSecSwitchFrameFilmGrainParse verifies that SWITCH_FRAME parses
// update_grain in film_grain_params() and keeps tile offsets aligned.
func TestSecSwitchFrameFilmGrainParse(t *testing.T) {
	seq := buildSeqHeaderOBU(64, 64, 8, 8, true)
	kf := buildKeyFrameOBU(8, 8, 0, 0, func(w *msBitWriter) {
		w.flag(true) // apply_grain = 1
		w.f(0x0042, 16)
		w.f(2, 4) // NumYPoints = 2
		w.f(10, 8)
		w.f(20, 8)
		w.f(200, 8)
		w.f(30, 8)
		w.flag(false) // chroma_scaling_from_luma
		w.f(0, 4)     // NumCbPoints
		w.f(0, 4)     // NumCrPoints
		w.f(0, 2)
		w.f(0, 2)
		w.f(0, 2)
		w.f(0, 2)
		w.flag(false)
		w.flag(false)
	})
	p := NewHeaderParser(Options{})
	if _, err := p.Parse(append(append([]byte(nil), seq...), kf...)); err != nil {
		t.Fatalf("keyframe parse failed: %v", err)
	}
	sf := buildSwitchFrameOBU(8, 8, 64, 64)
	tu, err := p.Parse(sf)
	if err != nil {
		t.Fatalf("SWITCH_FRAME with update_grain=0 failed: %v", err)
	}
	if len(tu.Frames) != 1 || len(tu.Frames[0].Tiles) != 1 {
		t.Fatalf("unexpected frames/tiles: %+v", tu.Frames)
	}
	fg := tu.Frames[0].Header.FilmGrain
	if !fg.ApplyGrain || fg.GrainSeed != 0x1234 || fg.NumYPoints != 2 {
		t.Fatalf("SWITCH_FRAME film grain corrupted: apply=%v seed=%#x numY=%d", fg.ApplyGrain, fg.GrainSeed, fg.NumYPoints)
	}
	tl := tu.Frames[0].Tiles[0]
	if tl.Size != 2 || sf[tl.Offset] != 0x11 || sf[tl.Offset+1] != 0x22 {
		t.Fatalf("SWITCH_FRAME tile offset misaligned: tile=%+v bytes=%x", tl, sf[tl.Offset:tl.Offset+tl.Size])
	}
}

// TestSecFrameSizeExceedsSequenceMax verifies that frame_size_override_flag
// cannot exceed the sequence header's max_frame_width/max_frame_height.
func TestSecFrameSizeExceedsSequenceMax(t *testing.T) {
	seq := buildSeqHeaderOBU(64, 64, 16, 16, false)
	kf := buildKeyFrameOBU(16, 16, 256, 256, nil)
	p := NewHeaderParser(Options{})
	tu, err := p.Parse(append(append([]byte(nil), seq...), kf...))
	t.Logf("Parse(256x256 under max 64x64): err=%v", err)
	if err == nil {
		t.Fatalf("HeaderParser accepted frame %dx%d exceeding sequence max 64x64",
			tu.Frames[0].Header.FrameWidth, tu.Frames[0].Header.FrameHeight)
	}
}

// TestSecVideoDecoderResetClearsPipeState verifies Reset drops pipeline row buffers.
func TestSecVideoDecoderResetClearsPipeState(t *testing.T) {
	v := NewVideoDecoder(VideoOptions{Threads: 2})
	defer v.Close()
	// Seed pipe state as if a large frame had been decoded.
	v.d.pipe = &pipeState{rows: []*sbRow{{blocks: make([]blockRec, 1024)}}}
	v.Reset()
	if v.d.pipe != nil {
		t.Fatal("VideoDecoder.Reset retained d.pipe row buffers")
	}
}
