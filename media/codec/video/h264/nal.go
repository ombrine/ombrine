package h264

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// NAL unit types (Table 7-1).
const (
	NALSlice         = 1  // coded slice of a non-IDR picture
	NALSliceDPA      = 2  // data partition A (Extended profile)
	NALSliceDPB      = 3  // data partition B
	NALSliceDPC      = 4  // data partition C
	NALSliceIDR      = 5  // coded slice of an IDR picture
	NALSEI           = 6  // supplemental enhancement information
	NALSPS           = 7  // sequence parameter set
	NALPPS           = 8  // picture parameter set
	NALAUD           = 9  // access unit delimiter
	NALEndSeq        = 10 // end of sequence
	NALEndStream     = 11 // end of stream
	NALFiller        = 12 // filler data
	NALSPSExt        = 13 // sequence parameter set extension
	NALPrefix        = 14 // prefix NAL unit (SVC/MVC)
	NALSubsetSPS     = 15 // subset sequence parameter set (SVC/MVC)
	NALDPS           = 16 // depth parameter set (3D-AVC)
	NALAuxSlice      = 19 // coded slice of an auxiliary picture
	NALSliceExt      = 20 // coded slice extension (SVC/MVC)
	NALSliceExtDepth = 21 // coded slice extension for depth views
)

// Format is the framing of a sample.
type Format int

const (
	// AnnexB: start-code prefixed (00 00 01 / 00 00 00 01), as from RTP
	// depacketizers, .h264 files and MPEG-TS.
	AnnexB Format = iota
	// AVCC1, AVCC2, AVCC4: big-endian NAL length prefixes of 1, 2 or 4
	// bytes (MP4/Matroska, avcC lengthSizeMinusOne + 1).
	AVCC1
	AVCC2
	AVCC4
)

// FormatForLengthSize returns the AVCC format for an avcC length size.
func FormatForLengthSize(n int) (Format, error) {
	switch n {
	case 1:
		return AVCC1, nil
	case 2:
		return AVCC2, nil
	case 4:
		return AVCC4, nil
	}
	return AnnexB, fmt.Errorf("h264: invalid NAL length size %d", n)
}

func (f Format) lengthSize() int {
	switch f {
	case AVCC1:
		return 1
	case AVCC2:
		return 2
	case AVCC4:
		return 4
	}
	return 0
}

// NAL is one NAL unit. Data is the escaped payload including the one-byte
// header (nal_unit_header) and points into the caller's sample buffer.
type NAL struct {
	Type   uint8
	RefIDC uint8
	Data   []byte
}

// IsVCL reports whether the NAL type carries a coded slice of the primary
// coded picture that a base-profile decoder consumes.
func (n NAL) IsVCL() bool { return n.Type >= NALSlice && n.Type <= NALSliceIDR }

var (
	ErrTooManyNALs = errors.New("h264: too many NAL units in one access unit")
	ErrNALTooLarge = errors.New("h264: NAL unit too large")
)

// SplitNALs splits a sample into NAL units, appending to dst (reused to
// avoid allocation). At most maxNALs units and maxNALSize bytes per unit
// are accepted. A forbidden_zero_bit of 1 is an error; empty units (stray
// start codes, zero lengths) are skipped.
func SplitNALs(dst []NAL, data []byte, f Format, maxNALs, maxNALSize int) ([]NAL, error) {
	dst = dst[:0]
	add := func(p []byte) error {
		// Trailing zero bytes belong to the next start code (Annex B
		// trailing_zero_8bits); strip them.
		if f == AnnexB {
			for len(p) > 0 && p[len(p)-1] == 0 {
				p = p[:len(p)-1]
			}
		}
		if len(p) == 0 {
			return nil
		}
		if len(p) > maxNALSize {
			return ErrNALTooLarge
		}
		if len(dst) >= maxNALs {
			return ErrTooManyNALs
		}
		if p[0]&0x80 != 0 {
			return errors.New("h264: forbidden_zero_bit set")
		}
		dst = append(dst, NAL{Type: p[0] & 31, RefIDC: (p[0] >> 5) & 3, Data: p})
		return nil
	}
	if ls := f.lengthSize(); ls > 0 {
		for len(data) > 0 {
			if len(data) < ls {
				return dst, errors.New("h264: truncated NAL length")
			}
			var n uint64
			switch ls {
			case 1:
				n = uint64(data[0])
			case 2:
				n = uint64(binary.BigEndian.Uint16(data))
			case 4:
				n = uint64(binary.BigEndian.Uint32(data))
			}
			data = data[ls:]
			if n > uint64(len(data)) {
				return dst, errors.New("h264: NAL length exceeds the sample")
			}
			if err := add(data[:n]); err != nil {
				return dst, err
			}
			data = data[n:]
		}
		return dst, nil
	}
	// Annex B: find start codes 00 00 01.
	start := -1
	i := 0
	for i+2 < len(data) {
		if data[i+2] > 1 {
			i += 3
			continue
		}
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			if start >= 0 {
				if err := add(data[start:i]); err != nil {
					return dst, err
				}
			}
			i += 3
			start = i
			continue
		}
		i++
	}
	if start < 0 {
		// No start code: treat the whole sample as one NAL unit only if
		// it plausibly is one; otherwise it is garbage.
		return dst, errors.New("h264: no start code in Annex B data")
	}
	if err := add(data[start:]); err != nil {
		return dst, err
	}
	return dst, nil
}

// LooksLikeAnnexB reports whether data starts with a start code prefix
// (00 00 01 or 00 00 00 01).
func LooksLikeAnnexB(data []byte) bool {
	if len(data) >= 3 && data[0] == 0 && data[1] == 0 && data[2] == 1 {
		return true
	}
	return len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1
}

// AppendAnnexB appends n with a four-byte start code.
func AppendAnnexB(dst []byte, n []byte) []byte {
	dst = append(dst, 0, 0, 0, 1)
	return append(dst, n...)
}

// AppendLengthPrefixed appends n with a big-endian length prefix of size
// ls (1, 2 or 4). It returns false (and dst unchanged) when n does not fit
// the prefix.
func AppendLengthPrefixed(dst []byte, n []byte, ls int) ([]byte, bool) {
	switch ls {
	case 1:
		if len(n) > 0xff {
			return dst, false
		}
		dst = append(dst, byte(len(n)))
	case 2:
		if len(n) > 0xffff {
			return dst, false
		}
		dst = append(dst, byte(len(n)>>8), byte(len(n)))
	case 4:
		if uint64(len(n)) > 0xffffffff {
			return dst, false
		}
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(n)))
	default:
		return dst, false
	}
	return append(dst, n...), true
}
