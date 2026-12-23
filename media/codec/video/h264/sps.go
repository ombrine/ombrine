package h264

import (
	"errors"
	"fmt"
)

// Profile numbers (profile_idc).
const (
	ProfileBaseline  = 66
	ProfileMain      = 77
	ProfileExtended  = 88
	ProfileHigh      = 100
	ProfileHigh10    = 110
	ProfileHigh422   = 122
	ProfileHigh444   = 244
	ProfileCAVLC444  = 44
	ProfileScalableB = 83
	ProfileScalableH = 86
	ProfileMVCHigh   = 118
	ProfileStereo    = 128
)

// hasChromaInfo reports whether the SPS of this profile carries
// chroma_format_idc, bit depths and scaling matrices (7.3.2.1.1).
func hasChromaInfo(p int) bool {
	switch p {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		return true
	}
	return false
}

// SPS is a sequence parameter set (7.3.2.1.1) with its VUI.
type SPS struct {
	ProfileIDC      int
	ConstraintFlags uint8 // constraint_set0_flag in bit 7 ... constraint_set5_flag in bit 2
	LevelIDC        int
	ID              int

	ChromaFormatIDC             int // 0 monochrome, 1 4:2:0, 2 4:2:2, 3 4:4:4
	SeparateColourPlane         bool
	BitDepthLuma                int // 8..14
	BitDepthChroma              int
	QpprimeYZeroTransformBypass bool
	ScalingMatrixPresent        bool
	// Scaling lists after the fall-back rules of Table 7-2, in the order
	// they are transmitted (zig-zag scan). Flat (16) when not present.
	ScalingList4x4 [6][16]uint8
	ScalingList8x8 [6][64]uint8

	Log2MaxFrameNum           int // 4..16
	PicOrderCntType           int // 0..2
	Log2MaxPicOrderCntLsb     int // 4..16 (type 0)
	DeltaPicOrderAlwaysZero   bool
	OffsetForNonRefPic        int32
	OffsetForTopToBottomField int32
	OffsetForRefFrame         []int32 // at most 255 entries (type 1)

	MaxNumRefFrames                          int // 0..16
	GapsInFrameNumAllowed                    bool
	PicWidthInMbs                            int
	PicHeightInMapUnits                      int
	FrameMbsOnly                             bool
	MbAdaptiveFrameField                     bool
	Direct8x8Inference                       bool
	FrameCropping                            bool
	CropLeft, CropRight, CropTop, CropBottom int // frame_crop_*_offset (in crop units)

	VUI *VUI // nil when vui_parameters_present_flag is 0 or the VUI was unreadable

	// Raw is a copy of the escaped NAL unit (header byte included), for
	// re-emitting parameter sets in band or into a format description.
	Raw []byte
}

// VUI holds the video usability information fields backends and the
// pipeline use (E.1.1). HRD parameters are parsed for their length only.
type VUI struct {
	AspectRatioIDC                int
	SARWidth, SARHeight           int
	VideoFormat                   int
	FullRange                     bool
	ColourDescription             bool
	ColourPrimaries               int
	TransferCharacteristics       int
	MatrixCoefficients            int
	ChromaLocTop, ChromaLocBottom int
	TimingInfo                    bool
	NumUnitsInTick, TimeScale     uint32
	FixedFrameRate                bool
	NALHRD, VCLHRD                bool
	LowDelayHRD                   bool
	PicStructPresent              bool
	BitstreamRestriction          bool
	MaxNumReorderFrames           int // valid when BitstreamRestriction
	MaxDecFrameBuffering          int
}

// FrameHeightInMbs is (2 - frame_mbs_only_flag) * PicHeightInMapUnits.
func (s *SPS) FrameHeightInMbs() int {
	if s.FrameMbsOnly {
		return s.PicHeightInMapUnits
	}
	return 2 * s.PicHeightInMapUnits
}

// CodedSize is the decoded picture size before cropping.
func (s *SPS) CodedSize() (w, h int) { return s.PicWidthInMbs * 16, s.FrameHeightInMbs() * 16 }

func (s *SPS) cropUnits() (x, y int) {
	cx, cy := 1, 2
	if s.FrameMbsOnly {
		cy = 1
	}
	if s.ChromaFormatIDC != 0 && !s.SeparateColourPlane {
		subW, subH := 2, 2
		switch s.ChromaFormatIDC {
		case 2:
			subH = 1
		case 3:
			subW, subH = 1, 1
		}
		cx, cy = subW, subH
		if !s.FrameMbsOnly {
			cy *= 2
		}
	}
	return cx, cy
}

// Size is the visible (cropped) picture size.
func (s *SPS) Size() (w, h int) {
	w, h = s.CodedSize()
	if s.FrameCropping {
		cx, cy := s.cropUnits()
		w -= cx * (s.CropLeft + s.CropRight)
		h -= cy * (s.CropTop + s.CropBottom)
	}
	return w, h
}

// CropRect returns the visible rectangle inside the coded picture.
func (s *SPS) CropRect() (x0, y0, x1, y1 int) {
	w, h := s.CodedSize()
	if !s.FrameCropping {
		return 0, 0, w, h
	}
	cx, cy := s.cropUnits()
	return cx * s.CropLeft, cy * s.CropTop, w - cx*s.CropRight, h - cy*s.CropBottom
}

// Constraint reports constraint_set<n>_flag (n in 0..5).
func (s *SPS) Constraint(n int) bool { return s.ConstraintFlags&(0x80>>uint(n)) != 0 }

// ConstrainedBaseline reports profile 66 with constraint_set1 (or Main
// with constraint_set0/1 meaning baseline-compatible), the profile WebRTC
// negotiates as 42e0xx / 42c0xx.
func (s *SPS) ConstrainedBaseline() bool {
	return s.ProfileIDC == ProfileBaseline && s.Constraint(1)
}

// Level returns the level number times ten (level 1b as 9).
func (s *SPS) Level() int {
	if s.LevelIDC == 11 && s.Constraint(3) && (s.ProfileIDC == 66 || s.ProfileIDC == 77 || s.ProfileIDC == 88) {
		return 9
	}
	return s.LevelIDC
}

// Equal reports whether two SPSs have the same content.
func (s *SPS) Equal(o *SPS) bool {
	if s == nil || o == nil {
		return s == o
	}
	return string(s.Raw) == string(o.Raw)
}

// levelLimits is Table A-1: MaxFS (frame size in macroblocks) and MaxDpbMbs.
type levelLimit struct{ level, maxFS, maxDpbMbs int }

var levelLimits = []levelLimit{
	{9, 99, 396}, {10, 99, 396}, {11, 396, 900}, {12, 396, 2376}, {13, 396, 2376},
	{20, 396, 2376}, {21, 792, 4752}, {22, 1620, 8100}, {30, 1620, 8100}, {31, 3600, 18000},
	{32, 5120, 20480}, {40, 8192, 32768}, {41, 8192, 32768}, {42, 8704, 34816},
	{50, 22080, 110400}, {51, 36864, 184320}, {52, 36864, 184320},
	{60, 139264, 696320}, {61, 139264, 696320}, {62, 139264, 696320},
}

// LevelLimits returns MaxFS and MaxDpbMbs of a level (Level() value); ok is
// false for undefined levels.
func LevelLimits(level int) (maxFS, maxDpbMbs int, ok bool) {
	for _, l := range levelLimits {
		if l.level == level {
			return l.maxFS, l.maxDpbMbs, true
		}
	}
	return 0, 0, false
}

// MaxDpbFrames is the DPB size of A.3.1 item h (at most 16).
func (s *SPS) MaxDpbFrames() int {
	_, dpbMbs, ok := LevelLimits(s.Level())
	n := 16
	if ok {
		mbs := s.PicWidthInMbs * s.FrameHeightInMbs()
		if mbs > 0 {
			n = dpbMbs / mbs
		}
	}
	if s.VUI != nil && s.VUI.BitstreamRestriction && s.VUI.MaxDecFrameBuffering > n {
		n = s.VUI.MaxDecFrameBuffering
	}
	if n < s.MaxNumRefFrames {
		n = s.MaxNumRefFrames
	}
	if n > 16 {
		n = 16
	}
	if n < 1 {
		n = 1
	}
	return n
}

// ReorderDepth is how many decoded frames may precede a frame in output
// order: max_num_reorder_frames when the VUI says so, 0 for streams that
// cannot reorder (POC type 2, intra profiles), else the DPB size. Baseline
// streams with POC type 0 or 1 can reorder too (JVT MR4/MR5); real-time
// callers may assume they do not.
func (s *SPS) ReorderDepth() int {
	if s.VUI != nil && s.VUI.BitstreamRestriction {
		n := s.VUI.MaxNumReorderFrames
		if n > 16 {
			n = 16
		}
		return n
	}
	if s.PicOrderCntType == 2 {
		return 0
	}
	if s.Constraint(3) {
		switch s.ProfileIDC {
		case 44, 86, 100, 110, 122, 244:
			return 0 // intra-only profiles
		}
	}
	return s.MaxDpbFrames()
}

// Errors.
var (
	ErrInvalid     = errors.New("h264: invalid bitstream")
	ErrUnsupported = errors.New("h264: unsupported feature")
	ErrLimit       = errors.New("h264: exceeds a limit")
)

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

func limitf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrLimit, fmt.Sprintf(format, a...))
}

// Zig-zag scans (raster index of each transmitted coefficient).
var zigzag4x4 = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

var zigzag8x8 = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}

// Default scaling lists in transmission (zig-zag) order.
var defaultList4x4, defaultList8x8 = func() (l4 [2][16]uint8, l8 [2][64]uint8) {
	for k := 0; k < 2; k++ {
		for i := 0; i < 16; i++ {
			l4[k][i] = defaultScaling4x4[k][zigzag4x4[i]]
		}
		for i := 0; i < 64; i++ {
			l8[k][i] = defaultScaling8x8[k][zigzag8x8[i]]
		}
	}
	return
}()

// scalingList parses scaling_list() (7.3.2.1.1.1). It returns
// useDefault when the list signals the default matrix.
func scalingList(r *bitReader, list []uint8) (useDefault bool) {
	last, next := int32(8), int32(8)
	for j := range list {
		if next != 0 {
			delta := r.se()
			if delta < -128 || delta > 127 {
				r.err = invalidf("delta_scale %d", delta)
				return false
			}
			next = (last + delta + 256) % 256
			if j == 0 && next == 0 {
				return true
			}
		}
		if next != 0 {
			last = next
		}
		list[j] = uint8(last)
	}
	return false
}

// parseScalingMatrix reads n scaling lists (6 4x4 then n-6 8x8) with the
// fall-back rule A (fallback == nil, SPS) or B (fallback = the SPS lists).
func parseScalingMatrix(r *bitReader, n int, l4 *[6][16]uint8, l8 *[6][64]uint8, fb4 *[6][16]uint8, fb8 *[6][64]uint8) {
	for i := 0; i < n; i++ {
		present := r.flag()
		if i < 6 {
			if present {
				if scalingList(r, l4[i][:]) {
					l4[i] = defaultList4x4[i/3]
				}
			} else if i == 0 || i == 3 {
				if fb4 != nil {
					l4[i] = fb4[i]
				} else {
					l4[i] = defaultList4x4[i/3]
				}
			} else {
				l4[i] = l4[i-1]
			}
		} else {
			k := i - 6
			if present {
				if scalingList(r, l8[k][:]) {
					l8[k] = defaultList8x8[k%2]
				}
			} else if k < 2 {
				if fb8 != nil {
					l8[k] = fb8[k]
				} else {
					l8[k] = defaultList8x8[k]
				}
			} else {
				l8[k] = l8[k-2]
			}
		}
		if r.err != nil {
			return
		}
	}
}

func flatLists(l4 *[6][16]uint8, l8 *[6][64]uint8) {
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

// ParseSPS parses a sequence parameter set NAL unit (header byte
// included, escaped). It enforces the value ranges of 7.4.2.1.1 and lim.
func ParseSPS(nal []byte, lim Limits) (*SPS, error) {
	lim = lim.withDefaults()
	if len(nal) < 4 || nal[0]&31 != NALSPS {
		return nil, invalidf("not an SPS")
	}
	if len(nal) > maxParamSetSize {
		return nil, limitf("SPS of %d bytes", len(nal))
	}
	r := newBitReader(nal[1:])
	s := &SPS{}
	s.ProfileIDC = int(r.u(8))
	s.ConstraintFlags = uint8(r.u(8)) & 0xfc
	s.LevelIDC = int(r.u(8))
	id := r.ue()
	if id > 31 {
		return nil, invalidf("seq_parameter_set_id %d", id)
	}
	s.ID = int(id)
	s.ChromaFormatIDC = 1
	s.BitDepthLuma, s.BitDepthChroma = 8, 8
	flatLists(&s.ScalingList4x4, &s.ScalingList8x8)
	if hasChromaInfo(s.ProfileIDC) {
		cf := r.ue()
		if cf > 3 {
			return nil, invalidf("chroma_format_idc %d", cf)
		}
		s.ChromaFormatIDC = int(cf)
		if cf == 3 {
			s.SeparateColourPlane = r.flag()
		}
		bl, bc := r.ue(), r.ue()
		if bl > 6 || bc > 6 {
			return nil, invalidf("bit depth")
		}
		s.BitDepthLuma, s.BitDepthChroma = int(bl)+8, int(bc)+8
		s.QpprimeYZeroTransformBypass = r.flag()
		s.ScalingMatrixPresent = r.flag()
		if s.ScalingMatrixPresent {
			n := 8
			if cf == 3 {
				n = 12
			}
			parseScalingMatrix(r, n, &s.ScalingList4x4, &s.ScalingList8x8, nil, nil)
		}
	}
	v := r.ue()
	if v > 12 {
		return nil, invalidf("log2_max_frame_num_minus4 %d", v)
	}
	s.Log2MaxFrameNum = int(v) + 4
	v = r.ue()
	if v > 2 {
		return nil, invalidf("pic_order_cnt_type %d", v)
	}
	s.PicOrderCntType = int(v)
	switch s.PicOrderCntType {
	case 0:
		v = r.ue()
		if v > 12 {
			return nil, invalidf("log2_max_pic_order_cnt_lsb_minus4 %d", v)
		}
		s.Log2MaxPicOrderCntLsb = int(v) + 4
	case 1:
		s.DeltaPicOrderAlwaysZero = r.flag()
		s.OffsetForNonRefPic = r.se()
		s.OffsetForTopToBottomField = r.se()
		n := r.ue()
		if n > 255 {
			return nil, invalidf("num_ref_frames_in_pic_order_cnt_cycle %d", n)
		}
		s.OffsetForRefFrame = make([]int32, n)
		for i := range s.OffsetForRefFrame {
			s.OffsetForRefFrame[i] = r.se()
			if r.err != nil {
				break
			}
		}
	}
	v = r.ue()
	if v > 16 || int(v) > lim.MaxRefFrames {
		return nil, limitf("max_num_ref_frames %d", v)
	}
	s.MaxNumRefFrames = int(v)
	s.GapsInFrameNumAllowed = r.flag()
	w, h := r.ue(), r.ue()
	if r.err != nil {
		return nil, r.err
	}
	if w >= 1024 || h >= 1024 { // 16384 pixels: far beyond any level
		return nil, limitf("picture size in macroblocks %dx%d", w+1, h+1)
	}
	s.PicWidthInMbs, s.PicHeightInMapUnits = int(w)+1, int(h)+1
	s.FrameMbsOnly = r.flag()
	if !s.FrameMbsOnly {
		s.MbAdaptiveFrameField = r.flag()
	}
	s.Direct8x8Inference = r.flag()
	s.FrameCropping = r.flag()
	if s.FrameCropping {
		vals := [4]uint32{r.ue(), r.ue(), r.ue(), r.ue()}
		for _, c := range vals {
			if c > 8192 {
				return nil, invalidf("frame cropping offset %d", c)
			}
		}
		s.CropLeft, s.CropRight, s.CropTop, s.CropBottom = int(vals[0]), int(vals[1]), int(vals[2]), int(vals[3])
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.flag() {
		// A VUI that cannot be read is dropped rather than failing the
		// SPS (encoders in the wild write truncated VUIs; FFmpeg and
		// Chromium accept them too).
		vr := *r
		vui, err := parseVUI(&vr)
		if err == nil {
			s.VUI = vui
		}
	}
	if err := s.validate(lim); err != nil {
		return nil, err
	}
	s.Raw = append([]byte(nil), nal...)
	return s, nil
}

func (s *SPS) validate(lim Limits) error {
	if _, _, ok := LevelLimits(s.Level()); !ok {
		return invalidf("level_idc %d", s.LevelIDC)
	}
	if !knownProfile(s.ProfileIDC) {
		return fmt.Errorf("%w: profile_idc %d", ErrUnsupported, s.ProfileIDC)
	}
	cw, ch := s.CodedSize()
	if s.FrameCropping {
		x0, y0, x1, y1 := s.CropRect()
		if x0 < 0 || y0 < 0 || x1 <= x0 || y1 <= y0 || x1 > cw || y1 > ch {
			return invalidf("cropping window outside the picture")
		}
	}
	w, h := s.Size()
	if w > lim.MaxWidth || h > lim.MaxHeight || w*h > lim.MaxPixels {
		return limitf("picture %dx%d", w, h)
	}
	if s.PicWidthInMbs*s.FrameHeightInMbs() > 139264 {
		return limitf("%d macroblocks per frame", s.PicWidthInMbs*s.FrameHeightInMbs())
	}
	return nil
}

func knownProfile(p int) bool {
	switch p {
	case 44, 66, 77, 88, 100, 110, 122, 244, 83, 86, 118, 128, 138, 139, 134, 135:
		return true
	}
	return false
}

func parseHRD(r *bitReader) error {
	cnt := r.ue()
	if cnt > 31 {
		return invalidf("cpb_cnt_minus1 %d", cnt)
	}
	r.u(4) // bit_rate_scale
	r.u(4) // cpb_size_scale
	for i := uint32(0); i <= cnt && r.err == nil; i++ {
		r.ue() // bit_rate_value_minus1
		r.ue() // cpb_size_value_minus1
		r.u1() // cbr_flag
	}
	r.u(5) // initial_cpb_removal_delay_length_minus1
	r.u(5) // cpb_removal_delay_length_minus1
	r.u(5) // dpb_output_delay_length_minus1
	r.u(5) // time_offset_length
	return r.err
}

func parseVUI(r *bitReader) (*VUI, error) {
	v := &VUI{}
	if r.flag() {
		v.AspectRatioIDC = int(r.u(8))
		if v.AspectRatioIDC == 255 {
			v.SARWidth, v.SARHeight = int(r.u(16)), int(r.u(16))
		}
	}
	if r.flag() { // overscan_info_present_flag
		r.u1()
	}
	v.VideoFormat = 5
	v.ColourPrimaries, v.TransferCharacteristics, v.MatrixCoefficients = 2, 2, 2
	if r.flag() {
		v.VideoFormat = int(r.u(3))
		v.FullRange = r.flag()
		if r.flag() {
			v.ColourDescription = true
			v.ColourPrimaries = int(r.u(8))
			v.TransferCharacteristics = int(r.u(8))
			v.MatrixCoefficients = int(r.u(8))
		}
	}
	if r.flag() {
		a, b := r.ue(), r.ue()
		if a > 5 || b > 5 {
			return nil, invalidf("chroma_sample_loc_type")
		}
		v.ChromaLocTop, v.ChromaLocBottom = int(a), int(b)
	}
	if r.flag() {
		v.TimingInfo = true
		v.NumUnitsInTick = r.u(32)
		v.TimeScale = r.u(32)
		v.FixedFrameRate = r.flag()
	}
	if r.flag() {
		v.NALHRD = true
		if err := parseHRD(r); err != nil {
			return nil, err
		}
	}
	if r.flag() {
		v.VCLHRD = true
		if err := parseHRD(r); err != nil {
			return nil, err
		}
	}
	if v.NALHRD || v.VCLHRD {
		v.LowDelayHRD = r.flag()
	}
	v.PicStructPresent = r.flag()
	if r.flag() {
		v.BitstreamRestriction = true
		r.u1() // motion_vectors_over_pic_boundaries_flag
		r.ue() // max_bytes_per_pic_denom
		r.ue() // max_bits_per_mb_denom
		r.ue() // log2_max_mv_length_horizontal
		r.ue() // log2_max_mv_length_vertical
		a, b := r.ue(), r.ue()
		if a > 16 || b > 16 {
			return nil, invalidf("max_num_reorder_frames/max_dec_frame_buffering")
		}
		v.MaxNumReorderFrames, v.MaxDecFrameBuffering = int(a), int(b)
		if v.MaxNumReorderFrames > v.MaxDecFrameBuffering {
			return nil, invalidf("max_num_reorder_frames > max_dec_frame_buffering")
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	return v, nil
}
