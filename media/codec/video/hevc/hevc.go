// Package hevc parses the H.265/HEVC bitstream syntax needed to validate a
// stream before it reaches a hardware or OS decoder: NAL unit headers,
// the hvcC configuration record, VPS/SPS/PPS identities, the SPS fields
// that size and order pictures, and the start of slice segment headers.
// It decodes nothing.
//
// Owner: HWCODEC-API (videoconferencing design, seat 10). Contract as in
// package h264: no panics, no unbounded loops or allocations on any input.
package hevc

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// NAL unit types (Table 7-1).
const (
	NALTrailN    = 0
	NALRASLR     = 9
	NALBLAWLP    = 16
	NALIDRWRADL  = 19
	NALIDRNLP    = 20
	NALCRA       = 21
	NALIRAPRes23 = 23
	NALVPS       = 32
	NALSPS       = 33
	NALPPS       = 34
	NALAUD       = 35
	NALEOS       = 36
	NALEOB       = 37
	NALFD        = 38
	NALSEIPrefix = 39
	NALSEISuffix = 40
)

var (
	ErrInvalid     = errors.New("hevc: invalid bitstream")
	ErrUnsupported = errors.New("hevc: unsupported feature")
	ErrLimit       = errors.New("hevc: exceeds a limit")
)

func invalidf(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...))
}

// NALType returns nal_unit_type of a NAL unit (header included), or -1 if empty.
func NALType(nal []byte) int {
	if len(nal) < 1 {
		return -1
	}
	return int(nal[0]>>1) & 63
}

// LayerID returns nuh_layer_id, or -1 if nal is shorter than 2 bytes.
func LayerID(nal []byte) int {
	if len(nal) < 2 {
		return -1
	}
	return int(nal[0]&1)<<5 | int(nal[1]>>3)
}

// IsVCL reports a coded slice segment type.
func IsVCL(t int) bool { return t < 32 }

// IsIRAP reports an intra random access point type (BLA, IDR, CRA).
func IsIRAP(t int) bool { return t >= NALBLAWLP && t <= NALIRAPRes23 }

// SPS holds the fields of seq_parameter_set_rbsp() we validate and use.
type SPS struct {
	VPSID, ID           int
	MaxSubLayers        int
	ProfileSpace        int
	Tier                bool
	ProfileIDC          int
	LevelIDC            int
	ChromaFormatIDC     int
	SeparateColourPlane bool
	Width, Height       int    // pic_width/height_in_luma_samples
	ConfWin             [4]int // left, right, top, bottom offsets in chroma units
	BitDepthLuma        int
	BitDepthChroma      int
	Log2MaxPOCLsb       int
	MaxDecPicBuffering  int // highest sub-layer
	MaxNumReorder       int
	Raw                 []byte
}

// Size returns the visible size after the conformance window.
func (s *SPS) Size() (w, h int) {
	sw, sh := 1, 1
	switch s.ChromaFormatIDC {
	case 1:
		sw, sh = 2, 2
	case 2:
		sw = 2
	}
	if s.SeparateColourPlane {
		sw, sh = 1, 1
	}
	return s.Width - sw*(s.ConfWin[0]+s.ConfWin[1]), s.Height - sh*(s.ConfWin[2]+s.ConfWin[3])
}

func profileTierLevel(r *bitReader, s *SPS, maxSub int) {
	s.ProfileSpace = int(r.u(2))
	s.Tier = r.flag()
	s.ProfileIDC = int(r.u(5))
	r.u(32) // compatibility flags
	r.u(4)  // progressive, interlaced, non_packed, frame_only
	r.u(32)
	r.u(12) // 43 reserved/constraint bits + 1
	s.LevelIDC = int(r.u(8))
	var prof, lvl [8]bool
	for i := 0; i < maxSub; i++ {
		prof[i], lvl[i] = r.flag(), r.flag()
	}
	if maxSub > 0 {
		for i := maxSub; i < 8; i++ {
			r.u(2)
		}
	}
	for i := 0; i < maxSub; i++ {
		if prof[i] {
			r.u(32)
			r.u(32)
			r.u(24)
		}
		if lvl[i] {
			r.u(8)
		}
	}
}

// ParseSPS parses the leading part of an SPS NAL unit (escaped, 2-byte
// header included). maxW/maxH/maxPixels bound the picture size.
func ParseSPS(nal []byte, maxW, maxH, maxPixels int) (*SPS, error) {
	if len(nal) < 4 || nal[0]&0x80 != 0 || nal[1]&0x07 == 0 || NALType(nal) != NALSPS {
		return nil, invalidf("not an SPS")
	}
	if len(nal) > 64<<10 {
		return nil, fmt.Errorf("%w: SPS of %d bytes", ErrLimit, len(nal))
	}
	r := newBitReader(nal[2:])
	s := &SPS{}
	s.VPSID = int(r.u(4))
	s.MaxSubLayers = int(r.u(3)) + 1
	if s.MaxSubLayers > 7 {
		return nil, invalidf("sps_max_sub_layers_minus1")
	}
	r.u1()
	profileTierLevel(r, s, s.MaxSubLayers-1)
	id := r.ue()
	if id > 15 {
		return nil, invalidf("sps_seq_parameter_set_id %d", id)
	}
	s.ID = int(id)
	cf := r.ue()
	if cf > 3 {
		return nil, invalidf("chroma_format_idc %d", cf)
	}
	s.ChromaFormatIDC = int(cf)
	if cf == 3 {
		s.SeparateColourPlane = r.flag()
	}
	w, h := r.ue(), r.ue()
	if r.err != nil {
		return nil, r.err
	}
	if w == 0 || h == 0 || w > 16888 || h > 16888 {
		return nil, invalidf("picture size %dx%d", w, h)
	}
	s.Width, s.Height = int(w), int(h)
	if r.flag() {
		for i := range s.ConfWin {
			v := r.ue()
			if v > 16888 {
				return nil, invalidf("conformance window")
			}
			s.ConfWin[i] = int(v)
		}
	}
	bl, bc := r.ue(), r.ue()
	if bl > 8 || bc > 8 {
		return nil, invalidf("bit depth")
	}
	s.BitDepthLuma, s.BitDepthChroma = int(bl)+8, int(bc)+8
	lsb := r.ue()
	if lsb > 12 {
		return nil, invalidf("log2_max_pic_order_cnt_lsb_minus4")
	}
	s.Log2MaxPOCLsb = int(lsb) + 4
	present := r.flag()
	start := s.MaxSubLayers - 1
	if present {
		start = 0
	}
	for i := start; i < s.MaxSubLayers; i++ {
		dpb, reorder := r.ue(), r.ue()
		r.ue()
		if dpb > 15 || reorder > dpb {
			return nil, invalidf("sub-layer ordering info")
		}
		s.MaxDecPicBuffering, s.MaxNumReorder = int(dpb)+1, int(reorder)
	}
	if r.err != nil {
		return nil, r.err
	}
	vw, vh := s.Size()
	if vw <= 0 || vh <= 0 {
		return nil, invalidf("conformance window outside the picture")
	}
	if vw > maxW || vh > maxH || int64(vw)*int64(vh) > int64(maxPixels) {
		return nil, fmt.Errorf("%w: picture %dx%d", ErrLimit, vw, vh)
	}
	// Bound coded dimensions (allowing up to one 64x64 CTB of alignment
	// padding) so a huge coded picture cropped to a tiny window cannot
	// force oversized decoder surface allocations.
	maxCW := (maxW + 63) &^ 63
	maxCH := (maxH + 63) &^ 63
	maxCPix := int64(maxPixels) + int64(maxCW)*64 + int64(maxCH)*64
	if s.Width > maxCW || s.Height > maxCH || int64(s.Width)*int64(s.Height) > maxCPix {
		return nil, fmt.Errorf("%w: coded picture %dx%d", ErrLimit, s.Width, s.Height)
	}
	s.Raw = append([]byte(nil), nal...)
	return s, nil
}

// ParsePPSIDs returns pps_pic_parameter_set_id and pps_seq_parameter_set_id.
func ParsePPSIDs(nal []byte) (pps, sps int, err error) {
	if len(nal) < 3 || NALType(nal) != NALPPS {
		return 0, 0, invalidf("not a PPS")
	}
	if len(nal) > 64<<10 {
		return 0, 0, fmt.Errorf("%w: PPS of %d bytes", ErrLimit, len(nal))
	}
	r := newBitReader(nal[2:])
	p, s := r.ue(), r.ue()
	if r.err != nil || p > 63 || s > 15 {
		return 0, 0, invalidf("PPS ids")
	}
	return int(p), int(s), nil
}

// ParseVPSID returns vps_video_parameter_set_id.
func ParseVPSID(nal []byte) (int, error) {
	if len(nal) < 4 || NALType(nal) != NALVPS {
		return 0, invalidf("not a VPS")
	}
	if len(nal) > 64<<10 {
		return 0, fmt.Errorf("%w: VPS of %d bytes", ErrLimit, len(nal))
	}
	return int(nal[2] >> 4), nil
}

// SliceStart is the beginning of slice_segment_header().
type SliceStart struct {
	FirstSliceSegmentInPic bool
	NoOutputOfPriorPics    bool
	PPSID                  int
}

// ParseSliceStart reads the first fields of a slice segment header.
func ParseSliceStart(nal []byte) (SliceStart, error) {
	var s SliceStart
	if len(nal) < 3 || !IsVCL(NALType(nal)) {
		return s, invalidf("not a slice segment")
	}
	t := NALType(nal)
	if (t >= 10 && t <= 15) || (t >= 22 && t <= 31) {
		return s, invalidf("reserved VCL NAL type %d", t)
	}
	r := newBitReader(nal[2:])
	s.FirstSliceSegmentInPic = r.flag()
	if IsIRAP(t) {
		s.NoOutputOfPriorPics = r.flag()
	}
	p := r.ue()
	if r.err != nil || p > 63 {
		return s, invalidf("slice_pic_parameter_set_id")
	}
	s.PPSID = int(p)
	return s, nil
}

// Config is an HEVCDecoderConfigurationRecord (hvcC).
type Config struct {
	LengthSize int
	NALs       [][]byte // VPS, SPS, PPS (and SEI) units, pointing into the input
}

// ParseConfig parses hvcC (ISO/IEC 14496-15 8.3.3.1). At most 64 NAL
// units are accepted.
func ParseConfig(b []byte) (*Config, error) {
	if len(b) < 23 || b[0] != 1 {
		return nil, invalidf("hvcC header")
	}
	c := &Config{LengthSize: int(b[21]&3) + 1}
	if c.LengthSize == 3 {
		return nil, invalidf("hvcC length size 3")
	}
	n := int(b[22])
	p := b[23:]
	for i := 0; i < n; i++ {
		if len(p) < 3 {
			return nil, invalidf("truncated hvcC")
		}
		cnt := int(binary.BigEndian.Uint16(p[1:]))
		p = p[3:]
		for j := 0; j < cnt; j++ {
			if len(p) < 2 {
				return nil, invalidf("truncated hvcC")
			}
			l := int(binary.BigEndian.Uint16(p))
			p = p[2:]
			if l < 2 || l > len(p) {
				return nil, invalidf("hvcC NAL length")
			}
			if len(c.NALs) >= 64 {
				return nil, fmt.Errorf("%w: too many hvcC NAL units", ErrLimit)
			}
			c.NALs = append(c.NALs, p[:l])
			p = p[l:]
		}
	}
	return c, nil
}
