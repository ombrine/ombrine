package av1

import (
	"browser/imagecodec/internal/avif/av1/grain"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// frameHeader holds the uncompressed_header() values (5.9) of an intra
// frame; names follow the spec.
type frameHeader struct {
	show_existing_frame        bool
	frame_to_show_map_idx      int
	frame_type                 int
	FrameIsIntra               bool
	show_frame                 bool
	showable_frame             bool
	error_resilient_mode       bool
	disable_cdf_update         bool
	allow_screen_content_tools bool
	force_integer_mv           bool
	frame_size_override_flag   bool
	refresh_frame_flags        int
	allow_intrabc              bool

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

// decodeError carries a decoding failure out of deeply nested syntax
// functions; it is raised with panic and recovered in Decode only.
type decodeError struct{ err error }

func (d *decoder) fail(err error) {
	panic(decodeError{err})
}

// decoder holds the whole decoding state of one frame (the spec's global
// variables).
type decoder struct {
	opt Options
	seq *sequenceHeader
	fh  frameHeader

	// OBU extension of the current OBU.
	temporal_id, spatial_id int

	frame *frameState
	tile  tileState
	mvs   mvStack
	// interBuf is the intermediate array of intra block copy prediction.
	interBuf []int32
}

// parseFrameHeader implements uncompressed_header() (5.9.2) for intra
// frames. Inter frames are rejected with ErrUnsupported.
func (d *decoder) parseFrameHeader(b *bitReader) error {
	s := d.seq
	f := &d.fh
	*f = frameHeader{}
	idLen := 0
	if s.frame_id_numbers_present_flag {
		idLen = s.additional_frame_id_length_m1 + s.delta_frame_id_length_minus_2 + 3
	}
	const allFrames = (1 << NUM_REF_FRAMES) - 1
	if s.reduced_still_picture_header {
		f.frame_type = KEY_FRAME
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
				b.f(idLen)
			}
			return nil
		}
		f.frame_type = b.f(2)
		if f.frame_type != KEY_FRAME && f.frame_type != INTRA_ONLY_FRAME {
			return errUnsupported("inter frames are not supported")
		}
		f.FrameIsIntra = true
		f.show_frame = b.flag()
		if f.show_frame && s.decoder_model_info_present && !s.equal_picture_interval {
			b.f(s.frame_presentation_length)
		}
		if f.show_frame {
			f.showable_frame = f.frame_type != KEY_FRAME
		} else {
			f.showable_frame = b.flag()
		}
		if f.frame_type == KEY_FRAME && f.show_frame {
			f.error_resilient_mode = true
		} else {
			f.error_resilient_mode = b.flag()
		}
	}
	f.disable_cdf_update = b.flag()
	if s.seq_force_screen_content_tools == SELECT_SCREEN_CONTENT_TOOLS {
		f.allow_screen_content_tools = b.flag()
	} else {
		f.allow_screen_content_tools = s.seq_force_screen_content_tools != 0
	}
	if f.allow_screen_content_tools && s.seq_force_integer_mv == SELECT_INTEGER_MV {
		b.f(1) // force_integer_mv (ignored: FrameIsIntra forces 1)
	}
	f.force_integer_mv = true
	if s.frame_id_numbers_present_flag {
		b.f(idLen) // current_frame_id
	}
	if !s.reduced_still_picture_header {
		f.frame_size_override_flag = b.flag()
	}
	b.f(s.OrderHintBits) // order_hint
	// FrameIsIntra: primary_ref_frame = PRIMARY_REF_NONE.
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
	if f.frame_type == KEY_FRAME && f.show_frame {
		f.refresh_frame_flags = allFrames
	} else {
		f.refresh_frame_flags = b.f(8)
	}
	if f.refresh_frame_flags != allFrames && f.error_resilient_mode && s.enable_order_hint {
		for i := 0; i < NUM_REF_FRAMES; i++ {
			b.f(s.OrderHintBits) // ref_order_hint[i]
		}
	}
	// frame_size()
	if f.frame_size_override_flag {
		f.FrameWidth = b.f(s.frame_width_bits_minus_1+1) + 1
		f.FrameHeight = b.f(s.frame_height_bits_minus_1+1) + 1
	} else {
		f.FrameWidth = s.max_frame_width_minus_1 + 1
		f.FrameHeight = s.max_frame_height_minus_1 + 1
	}
	// superres_params()
	if s.enable_superres {
		f.use_superres = b.flag()
	}
	f.SuperresDenom = SUPERRES_NUM
	if f.use_superres {
		f.SuperresDenom = b.f(SUPERRES_DENOM_BITS) + SUPERRES_DENOM_MIN
	}
	f.UpscaledWidth = f.FrameWidth
	f.FrameWidth = (f.UpscaledWidth*SUPERRES_NUM + f.SuperresDenom/2) / f.SuperresDenom
	// compute_image_size()
	f.MiCols = 2 * ((f.FrameWidth + 7) >> 3)
	f.MiRows = 2 * ((f.FrameHeight + 7) >> 3)
	// render_size()
	if b.flag() {
		f.RenderWidth = b.f(16) + 1
		f.RenderHeight = b.f(16) + 1
	} else {
		f.RenderWidth = f.UpscaledWidth
		f.RenderHeight = f.FrameHeight
	}
	if f.allow_screen_content_tools && f.UpscaledWidth == f.FrameWidth {
		f.allow_intrabc = b.flag()
	}
	// disable_frame_end_update_cdf: irrelevant for a single frame.
	if !(s.reduced_still_picture_header || f.disable_cdf_update) {
		b.f(1)
	}
	// init_non_coeff_cdfs / setup_past_independence
	f.loop_filter_delta_enabled = true
	f.loop_filter_ref_deltas = [TOTAL_REFS_PER_FRAME]int{1, 0, 0, 0, -1, 0, -1, -1}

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
	// segmentation_params() with primary_ref_frame == PRIMARY_REF_NONE.
	f.segmentation_enabled = b.flag()
	if f.segmentation_enabled {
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
		f.loop_filter_ref_deltas = [TOTAL_REFS_PER_FRAME]int{1, 0, 0, 0, -1, 0, -1, -1}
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
	// frame_reference_mode(), skip_mode_params(): nothing for intra.
	// allow_warped_motion = 0 for intra.
	f.reduced_tx_set = b.flag()
	// global_motion_params(): nothing for intra.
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
	}
	return nil
}

// parseFilmGrainParams implements film_grain_params() (5.9.30) for intra
// frames (update_grain is always 1).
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
	// update_grain = 1 for intra frames.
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
