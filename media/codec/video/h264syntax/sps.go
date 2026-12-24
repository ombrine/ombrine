package h264syntax

// SPS is a parsed sequence parameter set (7.3.2.1.1). Field names follow
// the syntax elements; "Minus1"/"Minus4"/"Minus8" elements are stored
// with the offset applied (e.g. BitDepthLuma is bit_depth_luma_minus8+8).
type SPS struct {
	ProfileIdc      int
	ConstraintFlags uint8 // constraint_set0_flag in bit 7 ... set5 in bit 2
	LevelIdc        int
	ID              int // seq_parameter_set_id, 0..31

	ChromaFormatIdc         int // 0..3 (1 when absent)
	SeparateColourPlane     bool
	BitDepthLuma            int // 8..14
	BitDepthChroma          int // 8..14
	QpprimeYZeroTransBypass bool

	SeqScalingMatrixPresent bool
	// Scaling lists in scan (bitstream) order, after the fall-back rules
	// of Table 7-2 (Flat_16 when SeqScalingMatrixPresent is false).
	// ScalingList8x8 holds Y intra, Y inter, Cb intra, Cb inter, Cr intra,
	// Cr inter; entries 2..5 are only coded for 4:4:4.
	ScalingList4x4 [6][16]uint8
	ScalingList8x8 [6][64]uint8

	Log2MaxFrameNum int // 4..16

	PicOrderCntType           int   // 0..2
	Log2MaxPOCLsb             int   // 4..16 (type 0)
	DeltaPicOrderAlwaysZero   bool  // type 1
	OffsetForNonRefPic        int32 // type 1
	OffsetForTopToBottomField int32 // type 1
	NumRefFramesInPOCCycle    int   // type 1, 0..255
	OffsetForRefFrame         [255]int32
	// ExpectedDeltaPerPOCCycle is the sum of OffsetForRefFrame (type 1).
	ExpectedDeltaPerPOCCycle int64

	MaxNumRefFrames       int // 0..16
	GapsInFrameNumAllowed bool
	PicWidthInMbs         int
	PicHeightInMapUnits   int
	FrameMbsOnly          bool
	MbAdaptiveFrameField  bool
	Direct8x8Inference    bool

	FrameCropping                            bool
	CropLeft, CropRight, CropTop, CropBottom int // in crop units (syntax values)

	VUIPresent bool
	VUI        VUI

	// Raw is the RBSP (NAL header excluded) the SPS was parsed from,
	// used to detect identical re-sends.
	Raw []byte
}

// VUI holds vui_parameters() (E.1.1).
type VUI struct {
	AspectRatioInfoPresent bool
	AspectRatioIdc         int
	SarWidth, SarHeight    int

	OverscanInfoPresent bool
	OverscanAppropriate bool

	VideoSignalTypePresent   bool
	VideoFormat              int
	VideoFullRange           bool
	ColourDescriptionPresent bool
	ColourPrimaries          int
	TransferCharacteristics  int
	MatrixCoefficients       int

	ChromaLocInfoPresent  bool
	ChromaSampleLocTop    int
	ChromaSampleLocBottom int

	TimingInfoPresent bool
	NumUnitsInTick    uint32
	TimeScale         uint32
	FixedFrameRate    bool

	NALHRDPresent    bool
	NALHRD           HRD
	VCLHRDPresent    bool
	VCLHRD           HRD
	LowDelayHRD      bool
	PicStructPresent bool

	BitstreamRestriction           bool
	MotionVectorsOverPicBoundaries bool
	MaxBytesPerPicDenom            int
	MaxBitsPerMbDenom              int
	Log2MaxMvLengthHorizontal      int
	Log2MaxMvLengthVertical        int
	MaxNumReorderFrames            int
	MaxDecFrameBuffering           int

	// Truncated is set when the VUI ended early. The fields up to that
	// point are kept; later ones are absent. Many encoders in the wild
	// emit such VUIs, so it is not an error.
	Truncated bool
}

// HRD holds hrd_parameters() (E.1.2), without the per-CPB values.
type HRD struct {
	CpbCnt                       int // cpb_cnt_minus1+1, 1..32
	BitRateScale, CpbSizeScale   int
	InitialCpbRemovalDelayLength int
	CpbRemovalDelayLength        int
	DpbOutputDelayLength         int
	TimeOffsetLength             int
}

// ChromaArrayType is chroma_format_idc, or 0 with separate colour planes.
func (s *SPS) ChromaArrayType() int {
	if s.SeparateColourPlane {
		return 0
	}
	return s.ChromaFormatIdc
}

// FrameHeightInMbs is (2 - frame_mbs_only_flag) * PicHeightInMapUnits.
func (s *SPS) FrameHeightInMbs() int {
	if s.FrameMbsOnly {
		return s.PicHeightInMapUnits
	}
	return 2 * s.PicHeightInMapUnits
}

// PicSizeInMapUnits is PicWidthInMbs * PicHeightInMapUnits.
func (s *SPS) PicSizeInMapUnits() int { return s.PicWidthInMbs * s.PicHeightInMapUnits }

// MaxFrameNum is 2^log2_max_frame_num.
func (s *SPS) MaxFrameNum() int { return 1 << uint(s.Log2MaxFrameNum) }

// Width and Height return the coded size in luma samples.
func (s *SPS) Width() int  { return s.PicWidthInMbs * 16 }
func (s *SPS) Height() int { return s.FrameHeightInMbs() * 16 }

func (s *SPS) cropUnits() (x, y int) {
	x, y = 1, 1
	switch s.ChromaArrayType() {
	case 1:
		x, y = 2, 2
	case 2:
		x, y = 2, 1
	}
	if !s.FrameMbsOnly {
		y *= 2
	}
	return
}

// CropRect returns the visible rectangle in luma samples: left, top and
// the cropped width and height.
func (s *SPS) CropRect() (left, top, width, height int) {
	cx, cy := s.cropUnits()
	left, top = cx*s.CropLeft, cy*s.CropTop
	width = s.Width() - cx*(s.CropLeft+s.CropRight)
	height = s.Height() - cy*(s.CropTop+s.CropBottom)
	return
}

// MaxDpbFrames is the DPB size of the level (A.3.1 item h, Table A-1),
// at least MaxNumRefFrames, at most 16. An unknown level gives 16.
func (s *SPS) MaxDpbFrames() int {
	mbs := maxDpbMbs(s.ProfileIdc, s.LevelIdc, s.ConstraintFlags&0x10 != 0)
	n := 16
	if mbs > 0 {
		n = mbs / (s.PicWidthInMbs * s.FrameHeightInMbs())
		if n > 16 {
			n = 16
		}
	}
	if n < s.MaxNumRefFrames {
		n = s.MaxNumRefFrames
	}
	return n
}

// DPBSize is the number of frame buffers the output process uses (not
// counting the current picture): VUI max_dec_frame_buffering when
// present, else MaxDpbFrames. It is never below MaxNumRefFrames (streams
// that signal less are clamped) and never above 16.
func (s *SPS) DPBSize() int {
	if s.VUIPresent && s.VUI.BitstreamRestriction {
		n := s.VUI.MaxDecFrameBuffering
		if n < s.MaxNumRefFrames {
			n = s.MaxNumRefFrames
		}
		return n
	}
	return s.MaxDpbFrames()
}

// NumReorderFrames is VUI max_num_reorder_frames when present, else -1.
func (s *SPS) NumReorderFrames() int {
	if s.VUIPresent && s.VUI.BitstreamRestriction {
		return s.VUI.MaxNumReorderFrames
	}
	return -1
}

// RealTimeReorder is the number of pictures a real-time (low-latency)
// decoder holds back for output reordering: max_num_reorder_frames when
// the VUI signals it, else 0 when the stream cannot reorder in practice
// (POC type 2, where output order is decode order; Baseline or a stream
// declaring Baseline conformance with constraint_set0, which has no B
// slices: Chromium's and libwebrtc's assumption for WebRTC, whose
// encoders rarely write bitstream_restriction), else -1 (unknown: wait
// for the DPB).
func (s *SPS) RealTimeReorder() int {
	if n := s.NumReorderFrames(); n >= 0 {
		return n
	}
	if s.PicOrderCntType == 2 || s.ProfileIdc == 66 || s.ConstraintFlags&0x80 != 0 {
		return 0
	}
	return -1
}

func profileHasChromaInfo(p int) bool {
	switch p {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		return true
	}
	return false
}

// ParseSPS parses an SPS NAL unit (escaped, starting with the NAL header
// byte, no start code).
func ParseSPS(nal []byte, l Limits) (sps *SPS, err error) {
	defer recoverErr(&err)
	l = l.withDefaults()
	if len(nal) > l.MaxParamSetSize {
		return nil, unsupportedf("SPS of %d bytes", len(nal))
	}
	h, err := ParseNALHeader(nal)
	if err != nil {
		return nil, err
	}
	if h.Type != NALSPS {
		return nil, corruptf("NAL type %d is not an SPS", h.Type)
	}
	rbsp, _ := Unescape(nil, nal[1:])
	return parseSPSRBSP(rbsp, l)
}

func parseSPSRBSP(rbsp []byte, l Limits) (*SPS, error) {
	r := NewBitReader(rbsp)
	s := &SPS{Raw: trimTrailingZeros(rbsp)}
	s.ProfileIdc = int(r.U(8))
	s.ConstraintFlags = uint8(r.U(8)) & 0xFC
	s.LevelIdc = int(r.U(8))
	s.ID = r.ueMax(31, "seq_parameter_set_id")
	s.ChromaFormatIdc = 1
	s.BitDepthLuma, s.BitDepthChroma = 8, 8
	if profileHasChromaInfo(s.ProfileIdc) {
		s.ChromaFormatIdc = r.ueMax(3, "chroma_format_idc")
		if s.ChromaFormatIdc == 3 {
			s.SeparateColourPlane = r.Flag()
		}
		s.BitDepthLuma = 8 + r.ueMax(6, "bit_depth_luma_minus8")
		s.BitDepthChroma = 8 + r.ueMax(6, "bit_depth_chroma_minus8")
		s.QpprimeYZeroTransBypass = r.Flag()
		s.SeqScalingMatrixPresent = r.Flag()
		if s.SeqScalingMatrixPresent {
			n := 8
			if s.ChromaFormatIdc == 3 {
				n = 12
			}
			parseScalingLists(r, n, &s.ScalingList4x4, &s.ScalingList8x8, nil)
		}
	}
	if !s.SeqScalingMatrixPresent {
		setFlat(&s.ScalingList4x4, &s.ScalingList8x8)
	}
	s.Log2MaxFrameNum = 4 + r.ueMax(12, "log2_max_frame_num_minus4")
	s.PicOrderCntType = r.ueMax(2, "pic_order_cnt_type")
	switch s.PicOrderCntType {
	case 0:
		s.Log2MaxPOCLsb = 4 + r.ueMax(12, "log2_max_pic_order_cnt_lsb_minus4")
	case 1:
		s.DeltaPicOrderAlwaysZero = r.Flag()
		s.OffsetForNonRefPic = int32(r.seRange(-(1<<31 - 1), 1<<31-1, "offset_for_non_ref_pic"))
		s.OffsetForTopToBottomField = int32(r.seRange(-(1<<31 - 1), 1<<31-1, "offset_for_top_to_bottom_field"))
		s.NumRefFramesInPOCCycle = r.ueMax(255, "num_ref_frames_in_pic_order_cnt_cycle")
		for i := 0; i < s.NumRefFramesInPOCCycle && r.Err() == nil; i++ {
			s.OffsetForRefFrame[i] = int32(r.seRange(-(1<<31 - 1), 1<<31-1, "offset_for_ref_frame"))
			s.ExpectedDeltaPerPOCCycle += int64(s.OffsetForRefFrame[i])
		}
	}
	s.MaxNumRefFrames = r.ueMax(16, "max_num_ref_frames")
	s.GapsInFrameNumAllowed = r.Flag()
	s.PicWidthInMbs = 1 + r.ueMax(uint32(l.MaxDimensionMBs-1), "pic_width_in_mbs_minus1")
	s.PicHeightInMapUnits = 1 + r.ueMax(uint32(l.MaxDimensionMBs-1), "pic_height_in_map_units_minus1")
	s.FrameMbsOnly = r.Flag()
	if !s.FrameMbsOnly {
		s.MbAdaptiveFrameField = r.Flag()
	}
	s.Direct8x8Inference = r.Flag()
	s.FrameCropping = r.Flag()
	if s.FrameCropping {
		s.CropLeft = r.ueMax(1<<16, "frame_crop_left_offset")
		s.CropRight = r.ueMax(1<<16, "frame_crop_right_offset")
		s.CropTop = r.ueMax(1<<16, "frame_crop_top_offset")
		s.CropBottom = r.ueMax(1<<16, "frame_crop_bottom_offset")
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	if s.FrameHeightInMbs() > l.MaxDimensionMBs {
		return nil, unsupportedf("frame height of %d macroblocks", s.FrameHeightInMbs())
	}
	if s.PicWidthInMbs*s.FrameHeightInMbs() > l.MaxFrameMBs {
		return nil, unsupportedf("frame of %d macroblocks exceeds limit %d", s.PicWidthInMbs*s.FrameHeightInMbs(), l.MaxFrameMBs)
	}
	if !s.FrameMbsOnly && !s.Direct8x8Inference {
		return nil, corruptf("direct_8x8_inference_flag must be 1 when frame_mbs_only_flag is 0")
	}
	cx, cy := s.cropUnits()
	if cx*(s.CropLeft+s.CropRight) >= s.Width() || cy*(s.CropTop+s.CropBottom) >= s.Height() {
		return nil, corruptf("frame cropping exceeds the picture")
	}
	s.VUIPresent = r.Flag()
	if err := r.Err(); err != nil {
		return nil, err
	}
	if s.VUIPresent {
		if err := parseVUI(r, &s.VUI); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func trimTrailingZeros(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

func setFlat(l4 *[6][16]uint8, l8 *[6][64]uint8) {
	for i := range l4 {
		for j := range l4[i] {
			l4[i][j] = 16
		}
	}
	for i := range l8 {
		for j := range l8[i] {
			l8[i][j] = 16
		}
	}
}

// parseScalingLists reads n scaling_list() entries (6 4x4 lists, then n-6
// 8x8 lists) and applies the fall-back rules of Table 7-2. With seq nil
// rule A is used; with seq set (the SPS lists), rule B.
func parseScalingLists(r *BitReader, n int, l4 *[6][16]uint8, l8 *[6][64]uint8, seq *SPS) {
	for i := 0; i < 12; i++ {
		present := false
		if i < n {
			present = r.Flag()
		}
		useDefault := false
		if present {
			if i < 6 {
				useDefault = readScalingList(r, l4[i][:])
			} else {
				useDefault = readScalingList(r, l8[i-6][:])
			}
		}
		if r.Err() != nil {
			return
		}
		switch {
		case present && !useDefault:
			// Explicit list, already stored.
		case present && useDefault:
			if i < 6 {
				l4[i] = defaultScaling4x4[i/3]
			} else {
				l8[i-6] = defaultScaling8x8[(i-6)%2]
			}
		default: // not present: fall-back
			switch {
			case i == 0 || i == 3:
				if seq != nil {
					l4[i] = seq.ScalingList4x4[i]
				} else {
					l4[i] = defaultScaling4x4[i/3]
				}
			case i < 6:
				l4[i] = l4[i-1]
			case i == 6 || i == 7:
				if seq != nil {
					l8[i-6] = seq.ScalingList8x8[i-6]
				} else {
					l8[i-6] = defaultScaling8x8[i-6]
				}
			default:
				l8[i-6] = l8[i-8]
			}
		}
	}
}

// readScalingList reads one scaling_list() into list and reports
// useDefaultScalingMatrixFlag.
func readScalingList(r *BitReader, list []uint8) bool {
	last, next := 8, 8
	for j := range list {
		if next != 0 {
			d := r.seRange(-128, 127, "delta_scale")
			if r.Err() != nil {
				return false
			}
			next = (last + d + 256) % 256
			if j == 0 && next == 0 {
				return true
			}
		}
		if next != 0 {
			list[j] = uint8(next)
		} else {
			list[j] = uint8(last)
		}
		last = int(list[j])
	}
	return false
}

func parseVUI(r *BitReader, v *VUI) (err error) {
	// A VUI that runs out of bits is tolerated (Truncated); range errors
	// are not.
	defer func() {
		if r.err == errTruncated {
			v.Truncated = true
			r.err = nil
			err = nil
		}
	}()
	if v.AspectRatioInfoPresent = r.Flag(); v.AspectRatioInfoPresent {
		v.AspectRatioIdc = int(r.U(8))
		if v.AspectRatioIdc == 255 {
			v.SarWidth = int(r.U(16))
			v.SarHeight = int(r.U(16))
		}
	}
	if v.OverscanInfoPresent = r.Flag(); v.OverscanInfoPresent {
		v.OverscanAppropriate = r.Flag()
	}
	if v.VideoSignalTypePresent = r.Flag(); v.VideoSignalTypePresent {
		v.VideoFormat = int(r.U(3))
		v.VideoFullRange = r.Flag()
		if v.ColourDescriptionPresent = r.Flag(); v.ColourDescriptionPresent {
			v.ColourPrimaries = int(r.U(8))
			v.TransferCharacteristics = int(r.U(8))
			v.MatrixCoefficients = int(r.U(8))
		}
	}
	if v.ChromaLocInfoPresent = r.Flag(); v.ChromaLocInfoPresent {
		v.ChromaSampleLocTop = r.ueMax(5, "chroma_sample_loc_type_top_field")
		v.ChromaSampleLocBottom = r.ueMax(5, "chroma_sample_loc_type_bottom_field")
	}
	if v.TimingInfoPresent = r.Flag(); v.TimingInfoPresent {
		v.NumUnitsInTick = r.U(32)
		v.TimeScale = r.U(32)
		v.FixedFrameRate = r.Flag()
	}
	if v.NALHRDPresent = r.Flag(); v.NALHRDPresent {
		parseHRD(r, &v.NALHRD)
	}
	if v.VCLHRDPresent = r.Flag(); v.VCLHRDPresent {
		parseHRD(r, &v.VCLHRD)
	}
	if v.NALHRDPresent || v.VCLHRDPresent {
		v.LowDelayHRD = r.Flag()
	}
	v.PicStructPresent = r.Flag()
	if r.err != nil {
		return r.err
	}
	if r.Flag() {
		var b VUI
		b.MotionVectorsOverPicBoundaries = r.Flag()
		b.MaxBytesPerPicDenom = r.ueMax(16, "max_bytes_per_pic_denom")
		b.MaxBitsPerMbDenom = r.ueMax(16, "max_bits_per_mb_denom")
		b.Log2MaxMvLengthHorizontal = r.ueMax(16, "log2_max_mv_length_horizontal")
		b.Log2MaxMvLengthVertical = r.ueMax(16, "log2_max_mv_length_vertical")
		b.MaxNumReorderFrames = r.ueMax(16, "max_num_reorder_frames")
		b.MaxDecFrameBuffering = r.ueMax(16, "max_dec_frame_buffering")
		if r.err != nil {
			return r.err
		}
		if b.MaxNumReorderFrames > b.MaxDecFrameBuffering {
			return corruptf("max_num_reorder_frames %d > max_dec_frame_buffering %d", b.MaxNumReorderFrames, b.MaxDecFrameBuffering)
		}
		v.BitstreamRestriction = true
		v.MotionVectorsOverPicBoundaries = b.MotionVectorsOverPicBoundaries
		v.MaxBytesPerPicDenom = b.MaxBytesPerPicDenom
		v.MaxBitsPerMbDenom = b.MaxBitsPerMbDenom
		v.Log2MaxMvLengthHorizontal = b.Log2MaxMvLengthHorizontal
		v.Log2MaxMvLengthVertical = b.Log2MaxMvLengthVertical
		v.MaxNumReorderFrames = b.MaxNumReorderFrames
		v.MaxDecFrameBuffering = b.MaxDecFrameBuffering
	}
	return r.err
}

func parseHRD(r *BitReader, h *HRD) {
	h.CpbCnt = 1 + r.ueMax(31, "cpb_cnt_minus1")
	h.BitRateScale = int(r.U(4))
	h.CpbSizeScale = int(r.U(4))
	for i := 0; i < h.CpbCnt && r.err == nil; i++ {
		r.ueMax(1<<32-2, "bit_rate_value_minus1")
		r.ueMax(1<<32-2, "cpb_size_value_minus1")
		r.Flag() // cbr_flag
	}
	h.InitialCpbRemovalDelayLength = 1 + int(r.U(5))
	h.CpbRemovalDelayLength = 1 + int(r.U(5))
	h.DpbOutputDelayLength = 1 + int(r.U(5))
	h.TimeOffsetLength = int(r.U(5))
}
