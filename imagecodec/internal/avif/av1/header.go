package av1

import (
	"browser/imagecodec/internal/avif/av1/grain"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// NONE is the spec's "no reference" value of RefFrame (03.symbols: -1).
const NONE = -1

// frameHeader holds the uncompressed_header() values (5.9); names follow
// the spec.
type frameHeader struct {
	show_existing_frame        bool
	frame_to_show_map_idx      int
	frame_type                 int
	frameTypeKnown             bool // frame_type has been read (or implied)
	FrameIsIntra               bool
	show_frame                 bool
	showable_frame             bool
	error_resilient_mode       bool
	disable_cdf_update         bool
	allow_screen_content_tools bool
	force_integer_mv           bool
	current_frame_id           int
	frame_size_override_flag   bool
	OrderHint                  int
	primary_ref_frame          int
	refresh_frame_flags        int
	allow_intrabc              bool

	// Inter frame header values.
	ref_frame_idx                [REFS_PER_FRAME]int
	OrderHints                   [TOTAL_REFS_PER_FRAME]int
	RefFrameSignBias             [TOTAL_REFS_PER_FRAME]bool
	allow_high_precision_mv      bool
	interpolation_filter         int
	is_motion_mode_switchable    bool
	use_ref_frame_mvs            bool
	disable_frame_end_update_cdf bool
	reference_select             bool
	skip_mode_present            bool
	SkipModeFrame                [2]int
	allow_warped_motion          bool
	GmType                       [TOTAL_REFS_PER_FRAME]int
	gm_params                    [TOTAL_REFS_PER_FRAME][6]int
	PrevGmParams                 [TOTAL_REFS_PER_FRAME][6]int

	FrameWidth, FrameHeight   int
	UpscaledWidth             int
	RenderWidth, RenderHeight int
	use_superres              bool
	SuperresDenom             int
	MiCols, MiRows            int

	// tile_info
	TileCols, TileRows         int
	TileColsLog2, TileRowsLog2 int
	MiColStarts, MiRowStarts   [MAX_TILE_COLS + 1]int
	context_update_tile_id     int
	TileSizeBytes              int

	// quantization_params
	base_q_idx                                            int
	DeltaQYDc, DeltaQUDc, DeltaQUAc, DeltaQVDc, DeltaQVAc int
	using_qmatrix                                         bool
	qm_y, qm_u, qm_v                                      int
	segmentation_enabled                                  bool
	segmentation_update_map                               bool
	segmentation_temporal_update                          bool
	segmentation_update_data                              bool
	FeatureEnabled                                        [MAX_SEGMENTS][SEG_LVL_MAX]bool
	FeatureData                                           [MAX_SEGMENTS][SEG_LVL_MAX]int
	SegIdPreSkip                                          bool
	LastActiveSegId                                       int
	delta_q_present                                       bool
	delta_q_res                                           int
	delta_lf_present                                      bool
	delta_lf_res                                          int
	delta_lf_multi                                        bool
	CodedLossless, AllLossless                            bool
	LosslessArray                                         [MAX_SEGMENTS]bool
	SegQMLevel                                            [3][MAX_SEGMENTS]int
	loop_filter_level                                     [4]int
	loop_filter_sharpness                                 int
	loop_filter_delta_enabled                             bool
	loop_filter_ref_deltas                                [TOTAL_REFS_PER_FRAME]int
	loop_filter_mode_deltas                               [2]int
	CdefDamping                                           int
	cdef_bits                                             int
	cdef_y_pri_strength, cdef_y_sec_strength              [8]int
	cdef_uv_pri_strength, cdef_uv_sec_strength            [8]int
	FrameRestorationType                                  [3]int
	LoopRestorationSize                                   [3]int
	UsesLr                                                bool
	TxMode                                                int
	reduced_tx_set                                        bool
	grainParams                                           grain.Params
}

var defaultLFRefDeltas = [TOTAL_REFS_PER_FRAME]int{1, 0, 0, 0, -1, 0, -1, -1}

// getRelativeDist implements get_relative_dist (5.9.3).
func (d *decoder) getRelativeDist(a, b int) int {
	s := d.seq
	if !s.enable_order_hint {
		return 0
	}
	diff := a - b
	m := 1 << uint(s.OrderHintBits-1)
	return (diff & (m - 1)) - (diff & m)
}

// parseFrameHeader implements uncompressed_header() (5.9.2). Without
// video state (the AVIF still-image decoder) inter frames are rejected with
// ErrUnsupported; with it (VideoDecoder) the reference state in d.vs is
// read and the load processes of the header are run.
func (d *decoder) parseFrameHeader(b *bitReader) error {
	s := d.seq
	f := &d.fh
	vs := d.vs
	*f = frameHeader{}
	idLen := 0
	if s.frame_id_numbers_present_flag {
		idLen = s.additional_frame_id_length_m1 + s.delta_frame_id_length_minus_2 + 3
	}
	const allFrames = (1 << NUM_REF_FRAMES) - 1
	if s.reduced_still_picture_header {
		f.frame_type = KEY_FRAME
		f.frameTypeKnown = true
		f.FrameIsIntra = true
		f.show_frame = true
	} else {
		f.show_existing_frame = b.flag()
		if f.show_existing_frame {
			f.frame_to_show_map_idx = b.f(3)
			if s.decoder_model_info_present && !s.equal_picture_interval {
				b.f(s.frame_presentation_length)
			}
			if s.frame_id_numbers_present_flag {
				b.f(idLen) // display_frame_id
			}
			if vs != nil {
				ref := &vs.refs[f.frame_to_show_map_idx]
				if !ref.valid {
					return errFormat("show_existing_frame of an empty slot")
				}
				f.frame_type = ref.frameType
				if f.frame_type == KEY_FRAME {
					f.refresh_frame_flags = allFrames
				}
				if s.film_grain_params_present {
					f.grainParams = ref.grain
				}
			}
			if b.overrun {
				return errFormat("truncated frame header")
			}
			return nil
		}
		f.frame_type = b.f(2)
		f.frameTypeKnown = !b.overrun
		f.FrameIsIntra = f.frame_type == INTRA_ONLY_FRAME || f.frame_type == KEY_FRAME
		if !f.FrameIsIntra && vs == nil {
			return errUnsupported("inter frames are not supported")
		}
		f.show_frame = b.flag()
		if f.show_frame && s.decoder_model_info_present && !s.equal_picture_interval {
			b.f(s.frame_presentation_length)
		}
		if f.show_frame {
			f.showable_frame = f.frame_type != KEY_FRAME
		} else {
			f.showable_frame = b.flag()
		}
		if f.frame_type == SWITCH_FRAME || (f.frame_type == KEY_FRAME && f.show_frame) {
			f.error_resilient_mode = true
		} else {
			f.error_resilient_mode = b.flag()
		}
	}
	if vs != nil && f.frame_type == KEY_FRAME && f.show_frame {
		for i := 0; i < NUM_REF_FRAMES; i++ {
			vs.refs[i].valid = false
			vs.refs[i].orderHint = 0
		}
		for i := 0; i < REFS_PER_FRAME; i++ {
			f.OrderHints[LAST_FRAME+i] = 0
		}
	}
	f.disable_cdf_update = b.flag()
	if s.seq_force_screen_content_tools == SELECT_SCREEN_CONTENT_TOOLS {
		f.allow_screen_content_tools = b.flag()
	} else {
		f.allow_screen_content_tools = s.seq_force_screen_content_tools != 0
	}
	if f.allow_screen_content_tools {
		if s.seq_force_integer_mv == SELECT_INTEGER_MV {
			f.force_integer_mv = b.flag()
		} else {
			f.force_integer_mv = s.seq_force_integer_mv != 0
		}
	}
	if f.FrameIsIntra {
		f.force_integer_mv = true
	}
	if s.frame_id_numbers_present_flag {
		f.current_frame_id = b.f(idLen)
		if vs != nil {
			// mark_ref_frames(idLen)
			diffLen := s.delta_frame_id_length_minus_2 + 2
			for i := 0; i < NUM_REF_FRAMES; i++ {
				id := vs.refs[i].frameID
				if f.current_frame_id > 1<<uint(diffLen) {
					if id > f.current_frame_id || id < f.current_frame_id-(1<<uint(diffLen)) {
						vs.refs[i].valid = false
					}
				} else if id > f.current_frame_id && id < (1<<uint(idLen))+f.current_frame_id-(1<<uint(diffLen)) {
					vs.refs[i].valid = false
				}
			}
		}
	}
	if f.frame_type == SWITCH_FRAME {
		f.frame_size_override_flag = true
	} else if !s.reduced_still_picture_header {
		f.frame_size_override_flag = b.flag()
	}
	f.OrderHint = b.f(s.OrderHintBits)
	if f.FrameIsIntra || f.error_resilient_mode {
		f.primary_ref_frame = PRIMARY_REF_NONE
	} else {
		f.primary_ref_frame = b.f(3)
	}
	if s.decoder_model_info_present {
		if b.flag() { // buffer_removal_time_present_flag
			for opNum := 0; opNum <= s.operating_points_cnt_minus_1; opNum++ {
				if s.decoder_model_present_for_op[opNum] {
					opPtIdc := s.operating_point_idc[opNum]
					inTemporalLayer := (opPtIdc>>uint(d.temporal_id))&1 != 0
					inSpatialLayer := (opPtIdc>>uint(d.spatial_id+8))&1 != 0
					if opPtIdc == 0 || (inTemporalLayer && inSpatialLayer) {
						b.f(s.buffer_removal_time_length)
					}
				}
			}
		}
	}
	if f.frame_type == SWITCH_FRAME || (f.frame_type == KEY_FRAME && f.show_frame) {
		f.refresh_frame_flags = allFrames
	} else {
		f.refresh_frame_flags = b.f(8)
	}
	if !f.FrameIsIntra || f.refresh_frame_flags != allFrames {
		if f.error_resilient_mode && s.enable_order_hint {
			for i := 0; i < NUM_REF_FRAMES; i++ {
				h := b.f(s.OrderHintBits) // ref_order_hint[i]
				if vs != nil && h != vs.refs[i].orderHint {
					vs.refs[i].valid = false
					// As libaom and dav1d: the slot now stands for a
					// missing frame with that order hint.
					vs.refs[i].orderHint = h
				}
			}
		}
	}
	if f.FrameIsIntra {
		if err := d.frameSize(b); err != nil {
			return err
		}
		d.renderSize(b)
		if f.allow_screen_content_tools && f.UpscaledWidth == f.FrameWidth {
			f.allow_intrabc = b.flag()
		}
	} else {
		frameRefsShortSignaling := false
		if s.enable_order_hint {
			frameRefsShortSignaling = b.flag()
			if frameRefsShortSignaling {
				lastFrameIdx := b.f(3)
				goldFrameIdx := b.f(3)
				d.setFrameRefs(lastFrameIdx, goldFrameIdx)
			}
		}
		for i := 0; i < REFS_PER_FRAME; i++ {
			if !frameRefsShortSignaling {
				f.ref_frame_idx[i] = b.f(3)
			}
			if s.frame_id_numbers_present_flag {
				b.f(s.delta_frame_id_length_minus_2 + 2) // delta_frame_id_minus_1
			}
		}
		// Every reference must hold a decoded frame compatible with the
		// sequence (conformance requirement; checked here so the rest of
		// the decoder can rely on it).
		for i := 0; i < REFS_PER_FRAME; i++ {
			r := &vs.refs[f.ref_frame_idx[i]]
			if !r.valid || r.buf == nil {
				return errFormat("reference frame %d missing", f.ref_frame_idx[i])
			}
			if r.bitDepth != s.BitDepth || r.subX != s.subsampling_x || r.subY != s.subsampling_y ||
				r.numPlanes != s.NumPlanes {
				return errFormat("reference frame format differs")
			}
		}
		if f.frame_size_override_flag && !f.error_resilient_mode {
			// frame_size_with_refs()
			found := false
			for i := 0; i < REFS_PER_FRAME; i++ {
				if b.flag() { // found_ref
					r := &vs.refs[f.ref_frame_idx[i]]
					f.UpscaledWidth = r.upscaledWidth
					f.FrameWidth = f.UpscaledWidth
					f.FrameHeight = r.frameHeight
					f.RenderWidth = r.renderWidth
					f.RenderHeight = r.renderHeight
					found = true
					break
				}
			}
			if !found {
				if err := d.frameSize(b); err != nil {
					return err
				}
				d.renderSize(b)
			} else {
				d.superresParams(b)
				d.computeImageSize()
			}
		} else {
			if err := d.frameSize(b); err != nil {
				return err
			}
			d.renderSize(b)
		}
		if f.force_integer_mv {
			f.allow_high_precision_mv = false
		} else {
			f.allow_high_precision_mv = b.flag()
		}
		// read_interpolation_filter()
		if b.flag() { // is_filter_switchable
			f.interpolation_filter = SWITCHABLE
		} else {
			f.interpolation_filter = b.f(2)
		}
		f.is_motion_mode_switchable = b.flag()
		if f.error_resilient_mode || !s.enable_ref_frame_mvs {
			f.use_ref_frame_mvs = false
		} else {
			f.use_ref_frame_mvs = b.flag()
		}
		for i := 0; i < REFS_PER_FRAME; i++ {
			refFrame := LAST_FRAME + i
			hint := vs.refs[f.ref_frame_idx[i]].orderHint
			f.OrderHints[refFrame] = hint
			if s.enable_order_hint {
				f.RefFrameSignBias[refFrame] = d.getRelativeDist(hint, f.OrderHint) > 0
			}
		}
		// Reference scaling limits (conformance, 7.11.3.3); refusing
		// other ratios keeps the scaled prediction arithmetic bounded.
		for i := 0; i < REFS_PER_FRAME; i++ {
			r := &vs.refs[f.ref_frame_idx[i]]
			if 2*f.FrameWidth < r.upscaledWidth || 2*f.FrameHeight < r.frameHeight ||
				f.FrameWidth > 16*r.upscaledWidth || f.FrameHeight > 16*r.frameHeight {
				return errFormat("reference frame scale out of range")
			}
		}
	}
	if s.reduced_still_picture_header || f.disable_cdf_update {
		f.disable_frame_end_update_cdf = true
	} else {
		f.disable_frame_end_update_cdf = b.flag()
	}
	if f.primary_ref_frame == PRIMARY_REF_NONE {
		// init_non_coeff_cdfs() happens when the tile CDFs are set up;
		// setup_past_independence():
		f.loop_filter_delta_enabled = true
		f.loop_filter_ref_deltas = defaultLFRefDeltas
		for ref := LAST_FRAME; ref <= ALTREF_FRAME; ref++ {
			for i := 0; i < 6; i++ {
				if i%3 == 2 {
					f.PrevGmParams[ref][i] = 1 << WARPEDMODEL_PREC_BITS
				}
			}
		}
	} else {
		// load_cdfs() happens with the tile CDFs; load_previous():
		r := &vs.refs[f.ref_frame_idx[f.primary_ref_frame]]
		f.PrevGmParams = r.gmParams
		f.loop_filter_ref_deltas = r.lfRefDeltas
		f.loop_filter_mode_deltas = r.lfModeDeltas
		f.FeatureEnabled = r.featureEnabled
		f.FeatureData = r.featureData
	}
	// use_ref_frame_mvs: motion_field_estimation() runs once the frame
	// state is allocated (startFrame).

	if err := d.parseTileInfo(b); err != nil {
		return err
	}
	// quantization_params()
	f.base_q_idx = b.f(8)
	f.DeltaQYDc = readDeltaQ(b)
	if s.NumPlanes > 1 {
		diffUVDelta := false
		if s.separate_uv_delta_q {
			diffUVDelta = b.flag()
		}
		f.DeltaQUDc = readDeltaQ(b)
		f.DeltaQUAc = readDeltaQ(b)
		if diffUVDelta {
			f.DeltaQVDc = readDeltaQ(b)
			f.DeltaQVAc = readDeltaQ(b)
		} else {
			f.DeltaQVDc = f.DeltaQUDc
			f.DeltaQVAc = f.DeltaQUAc
		}
	}
	f.using_qmatrix = b.flag()
	if f.using_qmatrix {
		f.qm_y = b.f(4)
		f.qm_u = b.f(4)
		if !s.separate_uv_delta_q {
			f.qm_v = f.qm_u
		} else {
			f.qm_v = b.f(4)
		}
	}
	// segmentation_params()
	f.segmentation_enabled = b.flag()
	if f.segmentation_enabled {
		if f.primary_ref_frame == PRIMARY_REF_NONE {
			f.segmentation_update_map = true
			f.segmentation_temporal_update = false
			f.segmentation_update_data = true
		} else {
			f.segmentation_update_map = b.flag()
			if f.segmentation_update_map {
				f.segmentation_temporal_update = b.flag()
			}
			f.segmentation_update_data = b.flag()
		}
		if f.segmentation_update_data {
			for i := 0; i < MAX_SEGMENTS; i++ {
				for j := 0; j < SEG_LVL_MAX; j++ {
					enabled := b.flag()
					f.FeatureEnabled[i][j] = enabled
					v := 0
					if enabled {
						bitsToRead := Segmentation_Feature_Bits[j]
						limit := Segmentation_Feature_Max[j]
						if Segmentation_Feature_Signed[j] == 1 {
							v = clip3(-limit, limit, b.su(1+bitsToRead))
						} else {
							v = clip3(0, limit, b.f(bitsToRead))
						}
					}
					f.FeatureData[i][j] = v
				}
			}
		}
	} else {
		f.FeatureEnabled = [MAX_SEGMENTS][SEG_LVL_MAX]bool{}
		f.FeatureData = [MAX_SEGMENTS][SEG_LVL_MAX]int{}
	}
	f.SegIdPreSkip = false
	f.LastActiveSegId = 0
	for i := 0; i < MAX_SEGMENTS; i++ {
		for j := 0; j < SEG_LVL_MAX; j++ {
			if f.FeatureEnabled[i][j] {
				f.LastActiveSegId = i
				if j >= SEG_LVL_REF_FRAME {
					f.SegIdPreSkip = true
				}
			}
		}
	}
	// delta_q_params()
	if f.base_q_idx > 0 {
		f.delta_q_present = b.flag()
	}
	if f.delta_q_present {
		f.delta_q_res = b.f(2)
	}
	// delta_lf_params()
	if f.delta_q_present {
		if !f.allow_intrabc {
			f.delta_lf_present = b.flag()
		}
		if f.delta_lf_present {
			f.delta_lf_res = b.f(2)
			f.delta_lf_multi = b.flag()
		}
	}
	// init_coeff_cdfs() / load_previous_segment_ids(): see startFrame.
	f.CodedLossless = true
	for segmentId := 0; segmentId < MAX_SEGMENTS; segmentId++ {
		qindex := d.getQIndex(true, segmentId, 0)
		f.LosslessArray[segmentId] = qindex == 0 && f.DeltaQYDc == 0 && f.DeltaQUAc == 0 &&
			f.DeltaQUDc == 0 && f.DeltaQVAc == 0 && f.DeltaQVDc == 0
		if !f.LosslessArray[segmentId] {
			f.CodedLossless = false
		}
		if f.using_qmatrix {
			if f.LosslessArray[segmentId] {
				f.SegQMLevel[0][segmentId] = 15
				f.SegQMLevel[1][segmentId] = 15
				f.SegQMLevel[2][segmentId] = 15
			} else {
				f.SegQMLevel[0][segmentId] = f.qm_y
				f.SegQMLevel[1][segmentId] = f.qm_u
				f.SegQMLevel[2][segmentId] = f.qm_v
			}
		}
	}
	f.AllLossless = f.CodedLossless && f.FrameWidth == f.UpscaledWidth
	// loop_filter_params()
	if f.CodedLossless || f.allow_intrabc {
		f.loop_filter_level[0], f.loop_filter_level[1] = 0, 0
		f.loop_filter_ref_deltas = defaultLFRefDeltas
		f.loop_filter_mode_deltas = [2]int{}
	} else {
		f.loop_filter_level[0] = b.f(6)
		f.loop_filter_level[1] = b.f(6)
		if s.NumPlanes > 1 && (f.loop_filter_level[0] != 0 || f.loop_filter_level[1] != 0) {
			f.loop_filter_level[2] = b.f(6)
			f.loop_filter_level[3] = b.f(6)
		}
		f.loop_filter_sharpness = b.f(3)
		f.loop_filter_delta_enabled = b.flag()
		if f.loop_filter_delta_enabled {
			if b.flag() { // loop_filter_delta_update
				for i := 0; i < TOTAL_REFS_PER_FRAME; i++ {
					if b.flag() {
						f.loop_filter_ref_deltas[i] = b.su(1 + 6)
					}
				}
				for i := 0; i < 2; i++ {
					if b.flag() {
						f.loop_filter_mode_deltas[i] = b.su(1 + 6)
					}
				}
			}
		}
	}
	// cdef_params()
	if f.CodedLossless || f.allow_intrabc || !s.enable_cdef {
		f.cdef_bits = 0
		f.CdefDamping = 3
	} else {
		f.CdefDamping = b.f(2) + 3
		f.cdef_bits = b.f(2)
		for i := 0; i < 1<<uint(f.cdef_bits); i++ {
			f.cdef_y_pri_strength[i] = b.f(4)
			f.cdef_y_sec_strength[i] = b.f(2)
			if f.cdef_y_sec_strength[i] == 3 {
				f.cdef_y_sec_strength[i]++
			}
			if s.NumPlanes > 1 {
				f.cdef_uv_pri_strength[i] = b.f(4)
				f.cdef_uv_sec_strength[i] = b.f(2)
				if f.cdef_uv_sec_strength[i] == 3 {
					f.cdef_uv_sec_strength[i]++
				}
			}
		}
	}
	// lr_params()
	if !(f.AllLossless || f.allow_intrabc || !s.enable_restoration) {
		usesChromaLr := false
		for i := 0; i < s.NumPlanes; i++ {
			f.FrameRestorationType[i] = Remap_Lr_Type[b.f(2)]
			if f.FrameRestorationType[i] != RESTORE_NONE {
				f.UsesLr = true
				if i > 0 {
					usesChromaLr = true
				}
			}
		}
		if f.UsesLr {
			lrUnitShift := 0
			if s.use_128x128_superblock {
				lrUnitShift = b.f(1) + 1
			} else {
				lrUnitShift = b.f(1)
				if lrUnitShift != 0 {
					lrUnitShift += b.f(1)
				}
			}
			f.LoopRestorationSize[0] = RESTORATION_TILESIZE_MAX >> uint(2-lrUnitShift)
			lrUVShift := 0
			if s.subsampling_x != 0 && s.subsampling_y != 0 && usesChromaLr {
				lrUVShift = b.f(1)
			}
			f.LoopRestorationSize[1] = f.LoopRestorationSize[0] >> uint(lrUVShift)
			f.LoopRestorationSize[2] = f.LoopRestorationSize[0] >> uint(lrUVShift)
		}
	}
	// read_tx_mode()
	if f.CodedLossless {
		f.TxMode = ONLY_4X4
	} else if b.flag() {
		f.TxMode = TX_MODE_SELECT
	} else {
		f.TxMode = TX_MODE_LARGEST
	}
	// frame_reference_mode()
	if !f.FrameIsIntra {
		f.reference_select = b.flag()
	}
	d.skipModeParams(b)
	if f.FrameIsIntra || f.error_resilient_mode || !s.enable_warped_motion {
		f.allow_warped_motion = false
	} else {
		f.allow_warped_motion = b.flag()
	}
	f.reduced_tx_set = b.flag()
	d.globalMotionParams(b)
	d.parseFilmGrainParams(b)
	if b.overrun {
		return errFormat("truncated frame header")
	}
	return nil
}

func readDeltaQ(b *bitReader) int {
	if b.flag() {
		return b.su(1 + 6)
	}
	return 0
}

// frameSize implements frame_size() (5.9.5).
func (d *decoder) frameSize(b *bitReader) error {
	s := d.seq
	f := &d.fh
	if f.frame_size_override_flag {
		f.FrameWidth = b.f(s.frame_width_bits_minus_1+1) + 1
		f.FrameHeight = b.f(s.frame_height_bits_minus_1+1) + 1
		// Real encoders (e.g. SVT-AV1 with superres) may round frame_size up
		// to an 8-pixel multiple of max_frame_width/height.
		maxW := (s.max_frame_width_minus_1 + 1 + 7) &^ 7
		maxH := (s.max_frame_height_minus_1 + 1 + 7) &^ 7
		if f.FrameWidth > maxW || f.FrameHeight > maxH {
			return errFormat("frame size %dx%d exceeds sequence maximum %dx%d",
				f.FrameWidth, f.FrameHeight, s.max_frame_width_minus_1+1, s.max_frame_height_minus_1+1)
		}
	} else {
		f.FrameWidth = s.max_frame_width_minus_1 + 1
		f.FrameHeight = s.max_frame_height_minus_1 + 1
	}
	d.superresParams(b)
	d.computeImageSize()
	return nil
}

// superresParams implements superres_params() (5.9.8).
func (d *decoder) superresParams(b *bitReader) {
	f := &d.fh
	f.use_superres = false
	if d.seq.enable_superres {
		f.use_superres = b.flag()
	}
	f.SuperresDenom = SUPERRES_NUM
	if f.use_superres {
		f.SuperresDenom = b.f(SUPERRES_DENOM_BITS) + SUPERRES_DENOM_MIN
	}
	f.UpscaledWidth = f.FrameWidth
	f.FrameWidth = (f.UpscaledWidth*SUPERRES_NUM + f.SuperresDenom/2) / f.SuperresDenom
}

func (d *decoder) computeImageSize() {
	f := &d.fh
	f.MiCols = 2 * ((f.FrameWidth + 7) >> 3)
	f.MiRows = 2 * ((f.FrameHeight + 7) >> 3)
}

// renderSize implements render_size() (5.9.6).
func (d *decoder) renderSize(b *bitReader) {
	f := &d.fh
	if b.flag() {
		f.RenderWidth = b.f(16) + 1
		f.RenderHeight = b.f(16) + 1
	} else {
		f.RenderWidth = f.UpscaledWidth
		f.RenderHeight = f.FrameHeight
	}
}

// setFrameRefs implements the set frame refs process (7.8).
func (d *decoder) setFrameRefs(lastFrameIdx, goldFrameIdx int) {
	f := &d.fh
	vs := d.vs
	for i := range f.ref_frame_idx {
		f.ref_frame_idx[i] = -1
	}
	f.ref_frame_idx[LAST_FRAME-LAST_FRAME] = lastFrameIdx
	f.ref_frame_idx[GOLDEN_FRAME-LAST_FRAME] = goldFrameIdx
	var usedFrame [NUM_REF_FRAMES]bool
	usedFrame[lastFrameIdx] = true
	usedFrame[goldFrameIdx] = true
	curFrameHint := 1 << uint(d.seq.OrderHintBits-1)
	var shiftedOrderHints [NUM_REF_FRAMES]int
	for i := 0; i < NUM_REF_FRAMES; i++ {
		shiftedOrderHints[i] = curFrameHint + d.getRelativeDist(vs.refs[i].orderHint, f.OrderHint)
	}
	findLatestBackward := func() int {
		ref, latest := -1, 0
		for i := 0; i < NUM_REF_FRAMES; i++ {
			hint := shiftedOrderHints[i]
			if !usedFrame[i] && hint >= curFrameHint && (ref < 0 || hint >= latest) {
				ref, latest = i, hint
			}
		}
		return ref
	}
	findEarliestBackward := func() int {
		ref, earliest := -1, 0
		for i := 0; i < NUM_REF_FRAMES; i++ {
			hint := shiftedOrderHints[i]
			if !usedFrame[i] && hint >= curFrameHint && (ref < 0 || hint < earliest) {
				ref, earliest = i, hint
			}
		}
		return ref
	}
	findLatestForward := func() int {
		ref, latest := -1, 0
		for i := 0; i < NUM_REF_FRAMES; i++ {
			hint := shiftedOrderHints[i]
			if !usedFrame[i] && hint < curFrameHint && (ref < 0 || hint >= latest) {
				ref, latest = i, hint
			}
		}
		return ref
	}
	if ref := findLatestBackward(); ref >= 0 {
		f.ref_frame_idx[ALTREF_FRAME-LAST_FRAME] = ref
		usedFrame[ref] = true
	}
	if ref := findEarliestBackward(); ref >= 0 {
		f.ref_frame_idx[BWDREF_FRAME-LAST_FRAME] = ref
		usedFrame[ref] = true
	}
	if ref := findEarliestBackward(); ref >= 0 {
		f.ref_frame_idx[ALTREF2_FRAME-LAST_FRAME] = ref
		usedFrame[ref] = true
	}
	for i := 0; i < REFS_PER_FRAME-2; i++ {
		refFrame := Ref_Frame_List[i]
		if f.ref_frame_idx[refFrame-LAST_FRAME] < 0 {
			if ref := findLatestForward(); ref >= 0 {
				f.ref_frame_idx[refFrame-LAST_FRAME] = ref
				usedFrame[ref] = true
			}
		}
	}
	ref, earliest := -1, 0
	for i := 0; i < NUM_REF_FRAMES; i++ {
		hint := shiftedOrderHints[i]
		if ref < 0 || hint < earliest {
			ref, earliest = i, hint
		}
	}
	for i := 0; i < REFS_PER_FRAME; i++ {
		if f.ref_frame_idx[i] < 0 {
			f.ref_frame_idx[i] = ref
		}
	}
}

// skipModeParams implements skip_mode_params() (5.9.22).
func (d *decoder) skipModeParams(b *bitReader) {
	f := &d.fh
	s := d.seq
	skipModeAllowed := false
	if !(f.FrameIsIntra || !f.reference_select || !s.enable_order_hint) {
		forwardIdx, backwardIdx := -1, -1
		forwardHint, backwardHint := 0, 0
		for i := 0; i < REFS_PER_FRAME; i++ {
			refHint := d.vs.refs[f.ref_frame_idx[i]].orderHint
			if d.getRelativeDist(refHint, f.OrderHint) < 0 {
				if forwardIdx < 0 || d.getRelativeDist(refHint, forwardHint) > 0 {
					forwardIdx, forwardHint = i, refHint
				}
			} else if d.getRelativeDist(refHint, f.OrderHint) > 0 {
				if backwardIdx < 0 || d.getRelativeDist(refHint, backwardHint) < 0 {
					backwardIdx, backwardHint = i, refHint
				}
			}
		}
		switch {
		case forwardIdx < 0:
		case backwardIdx >= 0:
			skipModeAllowed = true
			f.SkipModeFrame[0] = LAST_FRAME + min(forwardIdx, backwardIdx)
			f.SkipModeFrame[1] = LAST_FRAME + max(forwardIdx, backwardIdx)
		default:
			secondForwardIdx, secondForwardHint := -1, 0
			for i := 0; i < REFS_PER_FRAME; i++ {
				refHint := d.vs.refs[f.ref_frame_idx[i]].orderHint
				if d.getRelativeDist(refHint, forwardHint) < 0 {
					if secondForwardIdx < 0 || d.getRelativeDist(refHint, secondForwardHint) > 0 {
						secondForwardIdx, secondForwardHint = i, refHint
					}
				}
			}
			if secondForwardIdx >= 0 {
				skipModeAllowed = true
				f.SkipModeFrame[0] = LAST_FRAME + min(forwardIdx, secondForwardIdx)
				f.SkipModeFrame[1] = LAST_FRAME + max(forwardIdx, secondForwardIdx)
			}
		}
	}
	f.skip_mode_present = false
	if skipModeAllowed {
		f.skip_mode_present = b.flag()
	}
}

// globalMotionParams implements global_motion_params() (5.9.24).
func (d *decoder) globalMotionParams(b *bitReader) {
	f := &d.fh
	for ref := LAST_FRAME; ref <= ALTREF_FRAME; ref++ {
		f.GmType[ref] = IDENTITY
		for i := 0; i < 6; i++ {
			f.gm_params[ref][i] = 0
			if i%3 == 2 {
				f.gm_params[ref][i] = 1 << WARPEDMODEL_PREC_BITS
			}
		}
	}
	if f.FrameIsIntra {
		return
	}
	for ref := LAST_FRAME; ref <= ALTREF_FRAME; ref++ {
		typ := IDENTITY
		if b.flag() { // is_global
			if b.flag() { // is_rot_zoom
				typ = ROTZOOM
			} else if b.flag() { // is_translation
				typ = TRANSLATION
			} else {
				typ = AFFINE
			}
		}
		f.GmType[ref] = typ
		if typ >= ROTZOOM {
			d.readGlobalParam(b, typ, ref, 2)
			d.readGlobalParam(b, typ, ref, 3)
			if typ == AFFINE {
				d.readGlobalParam(b, typ, ref, 4)
				d.readGlobalParam(b, typ, ref, 5)
			} else {
				f.gm_params[ref][4] = -f.gm_params[ref][3]
				f.gm_params[ref][5] = f.gm_params[ref][2]
			}
		}
		if typ >= TRANSLATION {
			d.readGlobalParam(b, typ, ref, 0)
			d.readGlobalParam(b, typ, ref, 1)
		}
	}
}

// readGlobalParam implements read_global_param() (5.9.25).
func (d *decoder) readGlobalParam(b *bitReader, typ, ref, idx int) {
	f := &d.fh
	absBits := GM_ABS_ALPHA_BITS
	precBits := GM_ALPHA_PREC_BITS
	if idx < 2 {
		if typ == TRANSLATION {
			hp := b2i(!f.allow_high_precision_mv)
			absBits = GM_ABS_TRANS_ONLY_BITS - hp
			precBits = GM_TRANS_ONLY_PREC_BITS - hp
		} else {
			absBits = GM_ABS_TRANS_BITS
			precBits = GM_TRANS_PREC_BITS
		}
	}
	precDiff := uint(WARPEDMODEL_PREC_BITS - precBits)
	round, sub := 0, 0
	if idx%3 == 2 {
		round = 1 << WARPEDMODEL_PREC_BITS
		sub = 1 << uint(precBits)
	}
	mx := 1 << uint(absBits)
	r := (f.PrevGmParams[ref][idx] >> precDiff) - sub
	f.gm_params[ref][idx] = (decodeSignedSubexpWithRef(b, -mx, mx+1, r) << precDiff) + round
}

func decodeSignedSubexpWithRef(b *bitReader, low, high, r int) int {
	return decodeUnsignedSubexpWithRef(b, high-low, r-low) + low
}

func decodeUnsignedSubexpWithRef(b *bitReader, mx, r int) int {
	v := decodeSubexp(b, mx)
	if (r << 1) <= mx {
		return inverseRecenter(r, v)
	}
	return mx - 1 - inverseRecenter(mx-1-r, v)
}

func decodeSubexp(b *bitReader, numSyms int) int {
	i, mk, k := 0, 0, 3
	for {
		b2 := k
		if i != 0 {
			b2 = k + i - 1
		}
		a := 1 << uint(b2)
		if numSyms <= mk+3*a {
			return b.ns(numSyms-mk) + mk
		}
		if b.flag() {
			i++
			mk += a
			if b.overrun || i > 32 {
				return mk
			}
		} else {
			return b.f(b2) + mk
		}
	}
}

// tileLog2 returns the smallest k such that blkSize << k >= target.
func tileLog2(blkSize, target int) int {
	k := 0
	for (blkSize << uint(k)) < target {
		k++
	}
	return k
}

// parseTileInfo implements tile_info() (5.9.15).
func (d *decoder) parseTileInfo(b *bitReader) error {
	f := &d.fh
	sb128 := d.seq.use_128x128_superblock
	var sbCols, sbRows, sbShift int
	if sb128 {
		sbCols, sbRows, sbShift = (f.MiCols+31)>>5, (f.MiRows+31)>>5, 5
	} else {
		sbCols, sbRows, sbShift = (f.MiCols+15)>>4, (f.MiRows+15)>>4, 4
	}
	sbSize := sbShift + 2
	maxTileWidthSb := MAX_TILE_WIDTH >> uint(sbSize)
	maxTileAreaSb := MAX_TILE_AREA >> uint(2*sbSize)
	minLog2TileCols := tileLog2(maxTileWidthSb, sbCols)
	maxLog2TileCols := tileLog2(1, min(sbCols, MAX_TILE_COLS))
	maxLog2TileRows := tileLog2(1, min(sbRows, MAX_TILE_ROWS))
	minLog2Tiles := max(minLog2TileCols, tileLog2(maxTileAreaSb, sbRows*sbCols))
	if b.flag() { // uniform_tile_spacing_flag
		f.TileColsLog2 = minLog2TileCols
		for f.TileColsLog2 < maxLog2TileCols {
			if b.flag() {
				f.TileColsLog2++
			} else {
				break
			}
		}
		tileWidthSb := (sbCols + (1 << uint(f.TileColsLog2)) - 1) >> uint(f.TileColsLog2)
		i := 0
		for startSb := 0; startSb < sbCols; startSb += tileWidthSb {
			if i >= MAX_TILE_COLS {
				return errFormat("too many tile columns")
			}
			f.MiColStarts[i] = startSb << uint(sbShift)
			i++
		}
		f.MiColStarts[i] = f.MiCols
		f.TileCols = i

		minLog2TileRows := max(minLog2Tiles-f.TileColsLog2, 0)
		f.TileRowsLog2 = minLog2TileRows
		for f.TileRowsLog2 < maxLog2TileRows {
			if b.flag() {
				f.TileRowsLog2++
			} else {
				break
			}
		}
		tileHeightSb := (sbRows + (1 << uint(f.TileRowsLog2)) - 1) >> uint(f.TileRowsLog2)
		i = 0
		for startSb := 0; startSb < sbRows; startSb += tileHeightSb {
			if i >= MAX_TILE_ROWS {
				return errFormat("too many tile rows")
			}
			f.MiRowStarts[i] = startSb << uint(sbShift)
			i++
		}
		f.MiRowStarts[i] = f.MiRows
		f.TileRows = i
	} else {
		widestTileSb := 0
		startSb := 0
		i := 0
		for ; startSb < sbCols; i++ {
			if i >= MAX_TILE_COLS {
				return errFormat("too many tile columns")
			}
			f.MiColStarts[i] = startSb << uint(sbShift)
			maxWidth := min(sbCols-startSb, maxTileWidthSb)
			sizeSb := b.ns(maxWidth) + 1
			widestTileSb = max(sizeSb, widestTileSb)
			startSb += sizeSb
		}
		f.MiColStarts[i] = f.MiCols
		f.TileCols = i
		f.TileColsLog2 = tileLog2(1, f.TileCols)

		if minLog2Tiles > 0 {
			maxTileAreaSb = (sbRows * sbCols) >> uint(minLog2Tiles+1)
		} else {
			maxTileAreaSb = sbRows * sbCols
		}
		maxTileHeightSb := max(maxTileAreaSb/widestTileSb, 1)
		startSb = 0
		i = 0
		for ; startSb < sbRows; i++ {
			if i >= MAX_TILE_ROWS {
				return errFormat("too many tile rows")
			}
			f.MiRowStarts[i] = startSb << uint(sbShift)
			maxHeight := min(sbRows-startSb, maxTileHeightSb)
			sizeSb := b.ns(maxHeight) + 1
			startSb += sizeSb
		}
		f.MiRowStarts[i] = f.MiRows
		f.TileRows = i
		f.TileRowsLog2 = tileLog2(1, f.TileRows)
	}
	if f.TileColsLog2 > 0 || f.TileRowsLog2 > 0 {
		f.context_update_tile_id = b.f(f.TileRowsLog2 + f.TileColsLog2)
		f.TileSizeBytes = b.f(2) + 1
		if f.context_update_tile_id >= f.TileCols*f.TileRows {
			return errFormat("context_update_tile_id out of range")
		}
	}
	return nil
}

// parseFilmGrainParams implements film_grain_params() (5.9.30).
func (d *decoder) parseFilmGrainParams(b *bitReader) {
	s := d.seq
	f := &d.fh
	g := &f.grainParams
	*g = grain.Params{}
	if !s.film_grain_params_present || (!f.show_frame && !f.showable_frame) {
		return
	}
	g.ApplyGrain = b.flag()
	if !g.ApplyGrain {
		return
	}
	g.GrainSeed = b.f(16)
	updateGrain := true
	if f.frame_type == INTER_FRAME || f.frame_type == SWITCH_FRAME {
		updateGrain = b.flag()
	}
	if !updateGrain {
		idx := b.f(3) // film_grain_params_ref_idx
		seed := g.GrainSeed
		if d.vs != nil {
			*g = d.vs.refs[idx].grain
		}
		g.ApplyGrain = true
		g.GrainSeed = seed
		return
	}
	g.NumYPoints = b.f(4)
	for i := 0; i < g.NumYPoints && i < len(g.PointYValue); i++ {
		g.PointYValue[i] = b.f(8)
		g.PointYScaling[i] = b.f(8)
	}
	if !s.mono_chrome {
		g.ChromaScalingFromLuma = b.flag()
	}
	if s.mono_chrome || g.ChromaScalingFromLuma ||
		(s.subsampling_x == 1 && s.subsampling_y == 1 && g.NumYPoints == 0) {
		g.NumCbPoints, g.NumCrPoints = 0, 0
	} else {
		g.NumCbPoints = b.f(4)
		for i := 0; i < g.NumCbPoints && i < len(g.PointCbValue); i++ {
			g.PointCbValue[i] = b.f(8)
			g.PointCbScaling[i] = b.f(8)
		}
		g.NumCrPoints = b.f(4)
		for i := 0; i < g.NumCrPoints && i < len(g.PointCrValue); i++ {
			g.PointCrValue[i] = b.f(8)
			g.PointCrScaling[i] = b.f(8)
		}
	}
	g.GrainScalingMinus8 = b.f(2)
	g.ArCoeffLag = b.f(2)
	numPosLuma := 2 * g.ArCoeffLag * (g.ArCoeffLag + 1)
	numPosChroma := numPosLuma
	if g.NumYPoints != 0 {
		numPosChroma = numPosLuma + 1
		for i := 0; i < numPosLuma; i++ {
			g.ArCoeffsYPlus128[i] = b.f(8)
		}
	}
	if g.ChromaScalingFromLuma || g.NumCbPoints != 0 {
		for i := 0; i < numPosChroma; i++ {
			g.ArCoeffsCbPlus128[i] = b.f(8)
		}
	}
	if g.ChromaScalingFromLuma || g.NumCrPoints != 0 {
		for i := 0; i < numPosChroma; i++ {
			g.ArCoeffsCrPlus128[i] = b.f(8)
		}
	}
	g.ArCoeffShiftMinus6 = b.f(2)
	g.GrainScaleShift = b.f(2)
	if g.NumCbPoints != 0 {
		g.CbMult = b.f(8)
		g.CbLumaMult = b.f(8)
		g.CbOffset = b.f(9)
	}
	if g.NumCrPoints != 0 {
		g.CrMult = b.f(8)
		g.CrLumaMult = b.f(8)
		g.CrOffset = b.f(9)
	}
	g.OverlapFlag = b.flag()
	g.ClipToRestrictedRange = b.flag()
}

// getQIndex implements get_qindex(ignoreDeltaQ, segmentId) (7.12.2);
// currentQIndex is CurrentQIndex.
func (d *decoder) getQIndex(ignoreDeltaQ bool, segmentId, currentQIndex int) int {
	f := &d.fh
	if f.segmentation_enabled && f.FeatureEnabled[segmentId][SEG_LVL_ALT_Q] {
		data := f.FeatureData[segmentId][SEG_LVL_ALT_Q]
		qindex := f.base_q_idx + data
		if !ignoreDeltaQ && f.delta_q_present {
			qindex = currentQIndex + data
		}
		return clip3(0, 255, qindex)
	}
	if !ignoreDeltaQ && f.delta_q_present {
		return currentQIndex
	}
	return f.base_q_idx
}

func clip3(lo, hi, x int) int {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}
