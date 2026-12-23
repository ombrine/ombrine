package av1

import (
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Constants from 03.symbols.md whose values are expressions (the table
// generator only picks up plain numbers).
const (
	MAX_TILE_AREA       = 4096 * 2304
	SUPERRES_SCALE_MASK = (1 << 14) - 1
)

// OBU types.
const (
	OBU_SEQUENCE_HEADER = 1
)

// sequenceHeader holds sequence_header_obu() (5.5) values used by the
// decoder; names follow the spec.
type sequenceHeader struct {
	seq_profile                  int
	still_picture                bool
	reduced_still_picture_header bool
	decoder_model_info_present   bool
	equal_picture_interval       bool
	buffer_removal_time_length   int
	frame_presentation_length    int
	operating_points_cnt_minus_1 int
	operating_point_idc          [32]int
	decoder_model_present_for_op [32]bool
	OperatingPointIdc            int

	frame_width_bits_minus_1       int
	frame_height_bits_minus_1      int
	max_frame_width_minus_1        int
	max_frame_height_minus_1       int
	frame_id_numbers_present_flag  bool
	delta_frame_id_length_minus_2  int
	additional_frame_id_length_m1  int
	use_128x128_superblock         bool
	enable_filter_intra            bool
	enable_intra_edge_filter       bool
	enable_order_hint              bool
	enable_ref_frame_mvs           bool
	enable_interintra_compound     bool
	enable_masked_compound         bool
	enable_dual_filter             bool
	enable_jnt_comp                bool
	enable_warped_motion           bool
	seq_force_screen_content_tools int
	seq_force_integer_mv           int
	OrderHintBits                  int
	enable_superres                bool
	enable_cdef                    bool
	enable_restoration             bool

	// color_config
	BitDepth                 int
	mono_chrome              bool
	NumPlanes                int
	color_primaries          int
	transfer_characteristics int
	matrix_coefficients      int
	color_range              bool
	subsampling_x            int
	subsampling_y            int
	chroma_sample_position   int
	separate_uv_delta_q      bool

	film_grain_params_present bool
}

func errFormat(format string, args ...any) error {
	return common.Errorf(common.ErrFormat, "av1: "+format, args...)
}

func errUnsupported(format string, args ...any) error {
	return common.Errorf(common.ErrUnsupported, "av1: "+format, args...)
}

// parseSequenceHeader implements sequence_header_obu() (5.5.1).
func parseSequenceHeader(b *bitReader) (*sequenceHeader, error) {
	s := &sequenceHeader{}
	s.seq_profile = b.f(3)
	if s.seq_profile > 2 {
		return nil, errUnsupported("seq_profile %d", s.seq_profile)
	}
	s.still_picture = b.flag()
	s.reduced_still_picture_header = b.flag()
	if s.reduced_still_picture_header {
		s.operating_point_idc[0] = 0
		b.f(5) // seq_level_idx[0]
	} else {
		timingInfoPresent := b.flag()
		bufferDelayLength := 0
		if timingInfoPresent {
			b.f(32) // num_units_in_display_tick
			b.f(32) // time_scale
			s.equal_picture_interval = b.flag()
			if s.equal_picture_interval {
				b.uvlc()
			}
			s.decoder_model_info_present = b.flag()
			if s.decoder_model_info_present {
				bufferDelayLength = b.f(5) + 1
				b.f(32) // num_units_in_decoding_tick
				s.buffer_removal_time_length = b.f(5) + 1
				s.frame_presentation_length = b.f(5) + 1
			}
		}
		initialDisplayDelayPresent := b.flag()
		s.operating_points_cnt_minus_1 = b.f(5)
		for i := 0; i <= s.operating_points_cnt_minus_1; i++ {
			s.operating_point_idc[i] = b.f(12)
			seqLevelIdx := b.f(5)
			if seqLevelIdx > 7 {
				b.f(1) // seq_tier
			}
			if s.decoder_model_info_present {
				s.decoder_model_present_for_op[i] = b.flag()
				if s.decoder_model_present_for_op[i] {
					b.f(bufferDelayLength) // decoder_buffer_delay
					b.f(bufferDelayLength) // encoder_buffer_delay
					b.f(1)                 // low_delay_mode_flag
				}
			}
			if initialDisplayDelayPresent {
				if b.flag() {
					b.f(4)
				}
			}
		}
	}
	// choose_operating_point(): 0 (the highest quality operating point).
	s.OperatingPointIdc = s.operating_point_idc[0]
	s.frame_width_bits_minus_1 = b.f(4)
	s.frame_height_bits_minus_1 = b.f(4)
	s.max_frame_width_minus_1 = b.f(s.frame_width_bits_minus_1 + 1)
	s.max_frame_height_minus_1 = b.f(s.frame_height_bits_minus_1 + 1)
	if !s.reduced_still_picture_header {
		s.frame_id_numbers_present_flag = b.flag()
	}
	if s.frame_id_numbers_present_flag {
		s.delta_frame_id_length_minus_2 = b.f(4)
		s.additional_frame_id_length_m1 = b.f(3)
	}
	s.use_128x128_superblock = b.flag()
	s.enable_filter_intra = b.flag()
	s.enable_intra_edge_filter = b.flag()
	if s.reduced_still_picture_header {
		s.seq_force_screen_content_tools = SELECT_SCREEN_CONTENT_TOOLS
		s.seq_force_integer_mv = SELECT_INTEGER_MV
	} else {
		s.enable_interintra_compound = b.flag()
		s.enable_masked_compound = b.flag()
		s.enable_warped_motion = b.flag()
		s.enable_dual_filter = b.flag()
		s.enable_order_hint = b.flag()
		if s.enable_order_hint {
			s.enable_jnt_comp = b.flag()
			s.enable_ref_frame_mvs = b.flag()
		}
		if b.flag() { // seq_choose_screen_content_tools
			s.seq_force_screen_content_tools = SELECT_SCREEN_CONTENT_TOOLS
		} else {
			s.seq_force_screen_content_tools = b.f(1)
		}
		if s.seq_force_screen_content_tools > 0 {
			if b.flag() { // seq_choose_integer_mv
				s.seq_force_integer_mv = SELECT_INTEGER_MV
			} else {
				s.seq_force_integer_mv = b.f(1)
			}
		} else {
			s.seq_force_integer_mv = SELECT_INTEGER_MV
		}
		if s.enable_order_hint {
			s.OrderHintBits = b.f(3) + 1
		}
	}
	s.enable_superres = b.flag()
	s.enable_cdef = b.flag()
	s.enable_restoration = b.flag()
	// color_config()
	highBitdepth := b.flag()
	if s.seq_profile == 2 && highBitdepth {
		if b.flag() {
			s.BitDepth = 12
		} else {
			s.BitDepth = 10
		}
	} else if highBitdepth {
		s.BitDepth = 10
	} else {
		s.BitDepth = 8
	}
	if s.seq_profile != 1 {
		s.mono_chrome = b.flag()
	}
	s.NumPlanes = 3
	if s.mono_chrome {
		s.NumPlanes = 1
	}
	s.color_primaries = CP_UNSPECIFIED
	s.transfer_characteristics = TC_UNSPECIFIED
	s.matrix_coefficients = MC_UNSPECIFIED
	if b.flag() { // color_description_present_flag
		s.color_primaries = b.f(8)
		s.transfer_characteristics = b.f(8)
		s.matrix_coefficients = b.f(8)
	}
	switch {
	case s.mono_chrome:
		s.color_range = b.flag()
		s.subsampling_x, s.subsampling_y = 1, 1
		s.chroma_sample_position = CSP_UNKNOWN
		s.separate_uv_delta_q = false
	case s.color_primaries == CP_BT_709 && s.transfer_characteristics == TC_SRGB &&
		s.matrix_coefficients == MC_IDENTITY:
		s.color_range = true
	default:
		s.color_range = b.flag()
		switch s.seq_profile {
		case 0:
			s.subsampling_x, s.subsampling_y = 1, 1
		case 1:
		default:
			if s.BitDepth == 12 {
				s.subsampling_x = b.f(1)
				if s.subsampling_x != 0 {
					s.subsampling_y = b.f(1)
				}
			} else {
				s.subsampling_x = 1
			}
		}
		if s.subsampling_x != 0 && s.subsampling_y != 0 {
			s.chroma_sample_position = b.f(2)
		}
	}
	if !s.mono_chrome {
		s.separate_uv_delta_q = b.flag()
	}
	s.film_grain_params_present = b.flag()
	if b.overrun {
		return nil, errFormat("truncated sequence header")
	}
	return s, nil
}
