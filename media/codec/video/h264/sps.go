package h264

import (
	"errors"
	"fmt"

	sx "browser/media/codec/video/h264syntax"
)

// Profile numbers (profile_idc).
const (
	ProfileBaseline = 66
	ProfileMain     = 77
	ProfileExtended = 88
	ProfileHigh     = 100
)

// Errors. h264syntax errors are mapped: ErrCorrupt to ErrInvalid,
// ErrUnsupported to ErrUnsupported.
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

// syntaxErr maps an h264syntax error.
func syntaxErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sx.ErrUnsupported):
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	return fmt.Errorf("%w: %v", ErrInvalid, err)
}

// SPS is a parsed sequence parameter set (h264syntax) plus the escaped
// NAL unit it came from.
type SPS struct {
	*sx.SPS
	// Raw is a copy of the escaped NAL unit (header byte included), for
	// re-emitting parameter sets in band or into a format description.
	Raw []byte
}

// PPS is a parsed picture parameter set plus its escaped NAL unit.
type PPS struct {
	*sx.PPS
	Raw []byte
}

// SliceHeader is h264syntax's parsed slice header.
type SliceHeader = sx.SliceHeader

// Slice types (slice_type % 5).
const (
	SliceP  = sx.SliceP
	SliceB  = sx.SliceB
	SliceI  = sx.SliceI
	SliceSP = sx.SliceSP
	SliceSI = sx.SliceSI
)

// ParseSPS parses an escaped SPS NAL unit and applies the limits.
func ParseSPS(nal []byte, lim Limits) (*SPS, error) {
	lim = lim.withDefaults()
	s, err := sx.ParseSPS(nal, lim.syntax())
	if err != nil {
		return nil, syntaxErr(err)
	}
	sps := &SPS{SPS: s, Raw: append([]byte(nil), nal...)}
	if err := sps.validate(lim); err != nil {
		return nil, err
	}
	return sps, nil
}

// ParsePPS parses an escaped PPS NAL unit with the SPS it refers to.
func ParsePPS(nal []byte, spsByID func(int) *SPS) (*PPS, error) {
	_, sid, err := sx.PPSRefSPSID(nal)
	if err != nil {
		return nil, syntaxErr(err)
	}
	s := spsByID(sid)
	if s == nil {
		return nil, invalidf("PPS refers to missing SPS %d", sid)
	}
	p, err := sx.ParsePPS(nal, s.SPS, sx.Limits{})
	if err != nil {
		return nil, syntaxErr(err)
	}
	return &PPS{PPS: p, Raw: append([]byte(nil), nal...)}, nil
}

// CodedSize is the decoded picture size before cropping.
func (s *SPS) CodedSize() (w, h int) { return s.Width(), s.Height() }

// Size is the visible (cropped) picture size.
func (s *SPS) Size() (w, h int) {
	_, _, w, h = s.SPS.CropRect()
	return w, h
}

// CropRect returns the visible rectangle inside the coded picture as
// corners (x0, y0) inclusive, (x1, y1) exclusive.
func (s *SPS) CropRect() (x0, y0, x1, y1 int) {
	l, t, w, h := s.SPS.CropRect()
	return l, t, l + w, t + h
}

// Constraint reports constraint_set<n>_flag (n in 0..5).
func (s *SPS) Constraint(n int) bool { return s.ConstraintFlags&(0x80>>uint(n)) != 0 }

// ConstrainedBaseline reports profile 66 with constraint_set1 (WebRTC's
// 42e0xx / 42c0xx).
func (s *SPS) ConstrainedBaseline() bool {
	return s.ProfileIdc == ProfileBaseline && s.Constraint(1)
}

// Level returns the level number times ten (level 1b as 9).
func (s *SPS) Level() int {
	if s.LevelIdc == 11 && s.Constraint(3) && (s.ProfileIdc == 66 || s.ProfileIdc == 77 || s.ProfileIdc == 88) {
		return 9
	}
	return s.LevelIdc
}

// Equal reports whether two SPSs have the same content.
func (s *SPS) Equal(o *SPS) bool {
	if s == nil || o == nil {
		return s == o
	}
	return string(s.Raw) == string(o.Raw)
}

// levelLimits is Table A-1: MaxFS (frame size in macroblocks).
type levelLimit struct{ level, maxFS int }

var levelLimits = []levelLimit{
	{9, 99}, {10, 99}, {11, 396}, {12, 396}, {13, 396}, {20, 396}, {21, 792}, {22, 1620},
	{30, 1620}, {31, 3600}, {32, 5120}, {40, 8192}, {41, 8192}, {42, 8704},
	{50, 22080}, {51, 36864}, {52, 36864}, {60, 139264}, {61, 139264}, {62, 139264},
}

// LevelMaxFS returns MaxFS of a level (Level() value); ok is false for
// undefined levels.
func LevelMaxFS(level int) (maxFS int, ok bool) {
	for _, l := range levelLimits {
		if l.level == level {
			return l.maxFS, true
		}
	}
	return 0, false
}

// ReorderDepth is how many decoded frames may precede a frame in output
// order: max_num_reorder_frames when the VUI says so, 0 for streams that
// cannot reorder (POC type 2, intra profiles), else the DPB size. Baseline
// streams with POC type 0 or 1 can reorder too (JVT MR4/MR5); real-time
// callers may assume they do not.
func (s *SPS) ReorderDepth() int {
	if n := s.NumReorderFrames(); n >= 0 {
		return min(n, 16)
	}
	if s.PicOrderCntType == 2 {
		return 0
	}
	if s.Constraint(3) {
		switch s.ProfileIdc {
		case 44, 86, 100, 110, 122, 244:
			return 0 // intra-only profiles
		}
	}
	return s.DPBSize()
}

func (s *SPS) validate(lim Limits) error {
	if _, ok := LevelMaxFS(s.Level()); !ok {
		return invalidf("level_idc %d", s.LevelIdc)
	}
	switch s.ProfileIdc {
	case 44, 66, 77, 88, 100, 110, 122, 244, 83, 86, 118, 128, 138, 139, 134, 135:
	default:
		return fmt.Errorf("%w: profile_idc %d", ErrUnsupported, s.ProfileIdc)
	}
	l, t, w, h := s.SPS.CropRect()
	cw, ch := s.Width(), s.Height()
	if l < 0 || t < 0 || w <= 0 || h <= 0 || l+w > cw || t+h > ch {
		return invalidf("cropping window outside the picture")
	}
	if w > lim.MaxWidth || h > lim.MaxHeight || int64(w)*int64(h) > int64(lim.MaxPixels) {
		return limitf("picture %dx%d", w, h)
	}
	// Bound coded dimensions (not only the cropped visible rectangle) so a
	// huge coded macroblock grid cannot bypass surface allocation limits.
	maxCW := (lim.MaxWidth + 15) &^ 15
	maxCH := (lim.MaxHeight + 31) &^ 31
	maxCPix := int64(lim.MaxPixels) + int64(maxCW)*32 + int64(maxCH)*16
	if cw > maxCW || ch > maxCH || int64(cw)*int64(ch) > maxCPix {
		return limitf("coded picture %dx%d", cw, ch)
	}
	if s.MaxNumRefFrames > lim.MaxRefFrames {
		return limitf("max_num_ref_frames %d", s.MaxNumRefFrames)
	}
	return nil
}
