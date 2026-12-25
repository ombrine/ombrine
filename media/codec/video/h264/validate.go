package h264

import (
	"bytes"
	"errors"
	"fmt"

	sx "browser/media/codec/video/h264syntax"
)

// AccessUnit is one validated access unit (one coded picture plus the
// parameter sets and end-of-sequence units that travel with it). It is
// valid until the next Validator.Parse call.
type AccessUnit struct {
	// NALs are the units forwarded to a decoder, in stream order: SPS,
	// PPS, coded slices of the primary picture, end of sequence/stream.
	// SEI, AUD, filler, redundant slices, SVC/MVC extensions and reserved
	// types are dropped.
	NALs []NAL
	// Slices holds the parsed header of each coded slice, in order;
	// SliceNAL[i] is the index in NALs of slice i.
	Slices   []SliceHeader
	SliceNAL []int

	SPS *SPS // active parameter sets of the picture (nil when no slice)
	PPS *PPS

	IDR       bool // an IDR picture (random access point)
	AllIntra  bool // every slice is I or SI
	Reference bool // nal_ref_idc != 0
	// POCReset: IDR or memory_management_control_operation 5; frames
	// decoded before it are output before frames after it.
	POCReset bool
	// NewSequence: the active SPS changed at this (IDR) picture, e.g. a
	// resolution change; backends that bind a session to the format
	// re-create it.
	NewSequence    bool
	HasSPS, HasPPS bool // parameter sets were present in band
	EndOfSequence  bool
}

// HasPicture reports whether the access unit contains a coded picture.
func (au *AccessUnit) HasPicture() bool { return len(au.Slices) > 0 }

// Validator checks an H.264 elementary stream access unit by access unit
// and keeps the parameter set state. The zero value is not usable; use
// NewValidator. A Validator is used by one goroutine.
type Validator struct {
	lim      Limits
	sps      [32]*SPS
	pps      [256]*PPS
	active   *SPS
	au       AccessUnit
	nals     []NAL
	afterEOS bool
}

// NewValidator returns a validator with the given limits.
func NewValidator(lim Limits) *Validator { return &Validator{lim: lim.withDefaults()} }

// Limits returns the effective limits.
func (v *Validator) Limits() Limits { return v.lim }

// Reset forgets the picture state (after a seek or flush); parameter sets
// are kept, as decoders keep them.
func (v *Validator) Reset() {
	v.active = nil
}

// SPSByID returns a stored SPS or nil.
func (v *Validator) SPSByID(id int) *SPS {
	if id < 0 || id >= len(v.sps) {
		return nil
	}
	return v.sps[id]
}

// PPSByID returns a stored PPS or nil.
func (v *Validator) PPSByID(id int) *PPS {
	if id < 0 || id >= len(v.pps) {
		return nil
	}
	return v.pps[id]
}

// Active returns the SPS of the last picture (nil before the first).
func (v *Validator) Active() *SPS { return v.active }

// AddParameterSets feeds SPS/PPS NAL units from out-of-band configuration
// (avcC, SDP sprop-parameter-sets).
func (v *Validator) AddParameterSets(nals ...[]byte) error {
	for _, n := range nals {
		if len(n) == 0 {
			continue
		}
		switch n[0] & 31 {
		case NALSPS:
			s, err := ParseSPS(n, v.lim)
			if err != nil {
				return err
			}
			v.sps[s.ID] = s
		case NALPPS:
			p, err := ParsePPS(n, v.SPSByID)
			if err != nil {
				return err
			}
			v.pps[p.ID] = p
		default:
			return invalidf("NAL type %d in parameter set list", n[0]&31)
		}
	}
	return nil
}

// ErrNeedKeyFrame: a non-IDR picture arrived without an active sequence
// (after creation or Reset), or a parameter set it depends on changed.
var ErrNeedKeyFrame = errors.New("h264: waiting for an IDR picture")

// Parse splits and validates one access unit. On error the access unit
// must not be passed to a decoder; parameter sets parsed before the error
// are kept. The returned value is reused by the next call.
func (v *Validator) Parse(data []byte, f Format) (*AccessUnit, error) {
	au := &v.au
	*au = AccessUnit{NALs: au.NALs[:0], Slices: au.Slices[:0], SliceNAL: au.SliceNAL[:0]}
	if len(data) > v.lim.MaxAUSize {
		return nil, limitf("access unit of %d bytes", len(data))
	}
	var err error
	v.nals, err = SplitNALs(v.nals, data, f, v.lim.MaxNALs, v.lim.MaxNALSize)
	if err != nil {
		return nil, err
	}
	var first *SliceHeader
	fieldStart := 0 // index of the first slice of the second field, if any
	ppsReplaced := false
	for _, n := range v.nals {
		switch n.Type {
		case NALSPS:
			s, err := ParseSPS(n.Data, v.lim)
			if err != nil {
				return nil, err
			}
			if old := v.sps[s.ID]; old != nil && (old == v.active || old == au.SPS) && !old.Equal(s) && len(au.Slices) > 0 {
				return nil, invalidf("active SPS replaced inside a picture")
			}
			v.sps[s.ID] = s
			au.HasSPS = true
			au.NALs = append(au.NALs, n)
		case NALPPS:
			p, err := ParsePPS(n.Data, v.SPSByID)
			if err != nil {
				return nil, err
			}
			if old := v.pps[p.ID]; len(au.Slices) > 0 && p.ID == au.Slices[fieldStart].PPSID && (old == nil || !bytes.Equal(old.Raw, p.Raw)) {
				// Only legal between the two fields of a frame: checked
				// when the next slice arrives.
				ppsReplaced = true
			}
			v.pps[p.ID] = p
			au.HasPPS = true
			au.NALs = append(au.NALs, n)
		case NALSlice, NALSliceIDR:
			if len(au.Slices) >= v.lim.MaxSlices {
				return nil, limitf("more than %d slices", v.lim.MaxSlices)
			}
			au.Slices = append(au.Slices, SliceHeader{})
			h := &au.Slices[len(au.Slices)-1]
			p, s, err := v.parseSlice(h, n.Data)
			if err != nil {
				return nil, err
			}
			if h.RedundantPicCnt > 0 {
				au.Slices = au.Slices[:len(au.Slices)-1]
				continue
			}
			if first == nil {
				first = &au.Slices[0]
				au.SPS, au.PPS = s, p
				au.IDR = h.IDR
				au.AllIntra = true
				if err := v.checkSPS(s); err != nil {
					return nil, err
				}
				if p.NumSliceGroups > 1 && !v.lim.AllowFMO {
					return nil, fmt.Errorf("%w: flexible macroblock ordering (slice groups)", ErrUnsupported)
				}
			} else {
				f0 := &au.Slices[fieldStart]
				// All slices of a picture share these (7.4.1.2.4 / 7.4.3), and
				// a second slice cannot restart at macroblock 0.
				if h.FirstMbInSlice == 0 || h.PPSID != f0.PPSID || h.FrameNum != f0.FrameNum || h.IDR != f0.IDR ||
					h.FieldPic != f0.FieldPic || h.BottomField != f0.BottomField ||
					(h.IDR && h.IDRPicID != f0.IDRPicID) || h.PicOrderCntLsb != f0.PicOrderCntLsb ||
					h.DeltaPicOrderCntBottom != f0.DeltaPicOrderCntBottom || h.DeltaPicOrderCnt != f0.DeltaPicOrderCnt ||
					h.ColourPlaneID != f0.ColourPlaneID ||
					(h.NALRefIdc == 0) != (f0.NALRefIdc == 0) {
					// A container sample (MP4, Matroska) holds both fields
					// of a frame: accept one complementary second field, using
					// the same validated SPS and respecting FMO limits.
					if fieldStart != 0 || !h.FieldPic || !f0.FieldPic || h.BottomField == f0.BottomField ||
						h.FrameNum != f0.FrameNum || (h.IDR && !f0.IDR) || !s.Equal(au.SPS) {
						return nil, invalidf("slices of more than one picture in an access unit")
					}
					if err := v.checkSPS(s); err != nil {
						return nil, err
					}
					if p.NumSliceGroups > 1 && !v.lim.AllowFMO {
						return nil, fmt.Errorf("%w: flexible macroblock ordering (slice groups)", ErrUnsupported)
					}
					fieldStart = len(au.Slices) - 1
					au.SPS, au.PPS = s, p
					ppsReplaced = false
				}
			}
			if ppsReplaced {
				return nil, invalidf("active PPS replaced inside a picture")
			}
			if t := h.SliceType; t != SliceI && t != SliceSI {
				au.AllIntra = false
			}
			if h.NALRefIdc != 0 {
				au.Reference = true
			}
			au.SliceNAL = append(au.SliceNAL, len(au.NALs))
			au.NALs = append(au.NALs, n)
		case NALSliceDPA, NALSliceDPB, NALSliceDPC:
			return nil, fmt.Errorf("%w: data partitioning (Extended profile)", ErrUnsupported)
		case NALEndSeq, NALEndStream:
			au.EndOfSequence = true
			au.NALs = append(au.NALs, n)
		default:
			// SEI, AUD, filler, SPS extension, prefix/subset SPS/slice
			// extensions (SVC, MVC, 3D) and reserved types: not needed
			// to decode the base picture, so not forwarded.
		}
	}
	if ppsReplaced {
		return nil, invalidf("active PPS replaced inside a picture")
	}
	if first == nil {
		if au.EndOfSequence {
			v.afterEOS = true
		}
		return au, nil
	}
	first = &au.Slices[0] // the slice slice may have grown
	if au.PPS.NumSliceGroups > 1 && !v.lim.AllowFMO {
		return nil, fmt.Errorf("%w: flexible macroblock ordering (slice groups)", ErrUnsupported)
	}
	s := au.SPS
	if !au.IDR {
		if v.active == nil || v.afterEOS {
			if !au.AllIntra {
				return nil, ErrNeedKeyFrame
			}
			// Recovery-point style start on an intra picture: accepted as
			// a new sequence (decoders handle it like an IDR).
			au.NewSequence = v.active == nil || !v.active.Equal(s)
		} else if !v.active.Equal(s) {
			return nil, ErrNeedKeyFrame
		}
	} else if v.active == nil || !v.active.Equal(s) {
		au.NewSequence = true
	}
	v.active = s
	v.afterEOS = au.EndOfSequence
	au.POCReset = au.IDR || hasMMCO5(first) || (fieldStart > 0 && hasMMCO5(&au.Slices[fieldStart]))
	return au, nil
}

func hasMMCO5(h *SliceHeader) bool {
	for i := 0; i < h.NumMMCO && i < len(h.MMCO); i++ {
		if h.MMCO[i].Op == 5 {
			return true
		}
	}
	return false
}

// parseSlice parses a slice header with the stored parameter sets. A PPS
// interpreted with an older SPS of the same id is re-parsed first.
func (v *Validator) parseSlice(h *SliceHeader, nal []byte) (*PPS, *SPS, error) {
	id, err := sx.SliceHeaderPPSID(nal)
	if err != nil {
		return nil, nil, syntaxErr(err)
	}
	p := v.PPSByID(id)
	if p == nil {
		return nil, nil, invalidf("slice refers to missing PPS %d", id)
	}
	s := v.SPSByID(p.SPSID)
	if s == nil {
		return nil, nil, invalidf("PPS %d refers to missing SPS %d", id, p.SPSID)
	}
	if p.PPS.SPS != s.SPS {
		np, err := ParsePPS(p.Raw, v.SPSByID)
		if err != nil {
			return nil, nil, err
		}
		v.pps[id], p = np, np
	}
	if len(nal) > v.lim.MaxNALSize {
		return nil, nil, ErrNALTooLarge
	}
	if err := sx.ParseSliceHeader(h, nal, p.PPS, s.SPS); err != nil {
		return nil, nil, syntaxErr(err)
	}
	return p, s, nil
}

// checkSPS applies the backend capability limits (not validity).
func (v *Validator) checkSPS(s *SPS) error {
	if s.BitDepthLuma > v.lim.MaxBitDepth || s.BitDepthChroma > v.lim.MaxBitDepth {
		return fmt.Errorf("%w: %d-bit video", ErrUnsupported, s.BitDepthLuma)
	}
	if v.lim.AllowedChroma&(1<<uint(s.ChromaFormatIdc)) == 0 {
		return fmt.Errorf("%w: chroma_format_idc %d", ErrUnsupported, s.ChromaFormatIdc)
	}
	if !s.FrameMbsOnly && !v.lim.AllowInterlaced {
		return fmt.Errorf("%w: interlaced coding", ErrUnsupported)
	}
	if s.SeparateColourPlane {
		return fmt.Errorf("%w: separate colour planes", ErrUnsupported)
	}
	return nil
}

// AppendAnnexB appends the access unit with four-byte start codes. With
// withParams, the active SPS and PPS are inserted before the first slice
// of an IDR (or new-sequence) picture when the access unit does not carry
// them, so a decoder that only reads in-band parameter sets can start
// there.
func (au *AccessUnit) AppendAnnexB(dst []byte, withParams bool) []byte {
	inserted := false
	for i, n := range au.NALs {
		if withParams && !inserted && len(au.SliceNAL) > 0 && i == au.SliceNAL[0] && (au.IDR || au.NewSequence) {
			inserted = true
			if !au.HasSPS && au.SPS != nil {
				dst = AppendAnnexB(dst, au.SPS.Raw)
			}
			if !au.HasPPS && au.PPS != nil {
				dst = AppendAnnexB(dst, au.PPS.Raw)
			}
		}
		dst = AppendAnnexB(dst, n.Data)
	}
	return dst
}

// AppendAVCC appends the access unit with length prefixes of ls bytes.
// Parameter sets are left out unless withParams (formats that carry them
// in a format description, like VideoToolbox, want them out of band).
func (au *AccessUnit) AppendAVCC(dst []byte, ls int, withParams bool) ([]byte, error) {
	for _, n := range au.NALs {
		if !withParams && (n.Type == NALSPS || n.Type == NALPPS) {
			continue
		}
		var ok bool
		dst, ok = AppendLengthPrefixed(dst, n.Data, ls)
		if !ok {
			return dst, ErrNALTooLarge
		}
	}
	return dst, nil
}
