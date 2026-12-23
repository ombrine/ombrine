package h264

import (
	"encoding/binary"
	"fmt"

	sx "browser/media/codec/video/h264syntax"
)

// NAL unit types (Table 7-1), as in h264syntax.
const (
	NALSlice     = sx.NALSlice
	NALSliceDPA  = sx.NALSliceDPA
	NALSliceDPB  = sx.NALSliceDPB
	NALSliceDPC  = sx.NALSliceDPC
	NALSliceIDR  = sx.NALSliceIDR
	NALSEI       = sx.NALSEI
	NALSPS       = sx.NALSPS
	NALPPS       = sx.NALPPS
	NALAUD       = sx.NALAUD
	NALEndSeq    = sx.NALEndOfSeq
	NALEndStream = sx.NALEndOfStream
	NALFiller    = sx.NALFiller
	NALPrefix    = sx.NALPrefix
	NALSubsetSPS = sx.NALSubsetSPS
	NALDPS       = sx.NALDPS
)

// Format is the framing of a sample.
type Format int

const (
	// AnnexB: start-code prefixed (RTP depacketizers, .h264 files, TS).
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

// NAL is one NAL unit. Data is the escaped unit including its header byte
// and points into the caller's sample buffer.
type NAL struct {
	Type   uint8
	RefIDC uint8
	Data   []byte
}

// IsVCL reports whether the unit is a coded slice of the primary picture.
func (n NAL) IsVCL() bool { return n.Type >= NALSlice && n.Type <= NALSliceIDR }

var (
	ErrTooManyNALs = fmt.Errorf("%w: too many NAL units in one access unit", ErrLimit)
	ErrNALTooLarge = fmt.Errorf("%w: NAL unit too large", ErrLimit)
)

// SplitNALs splits a sample into NAL units (h264syntax framing), appending
// to dst[:0]. At most maxNALs units of maxNALSize bytes are accepted; a
// forbidden_zero_bit of 1 is an error; empty units are skipped.
func SplitNALs(dst []NAL, data []byte, f Format, maxNALs, maxNALSize int) ([]NAL, error) {
	dst = dst[:0]
	add := func(p []byte) error {
		if len(p) == 0 {
			return nil
		}
		if len(p) > maxNALSize {
			return ErrNALTooLarge
		}
		if len(dst) >= maxNALs {
			return ErrTooManyNALs
		}
		h, err := sx.ParseNALHeader(p)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		dst = append(dst, NAL{Type: uint8(h.Type), RefIDC: uint8(h.RefIdc), Data: p})
		return nil
	}
	if ls := f.lengthSize(); ls > 0 {
		for len(data) > 0 {
			if len(data) < ls {
				return dst, invalidf("truncated NAL length")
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
				return dst, invalidf("NAL length exceeds the sample")
			}
			if err := add(data[:n]); err != nil {
				return dst, err
			}
			data = data[n:]
		}
		return dst, nil
	}
	if !hasStartCode(data) {
		return dst, invalidf("no start code in Annex B data")
	}
	for {
		nal, rest, ok := sx.NextAnnexB(data)
		if !ok {
			return dst, nil
		}
		if err := add(nal); err != nil {
			return dst, err
		}
		data = rest
	}
}

func hasStartCode(b []byte) bool {
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			return true
		}
	}
	return false
}

// LooksLikeAnnexB reports whether data starts with a start code prefix.
func LooksLikeAnnexB(data []byte) bool {
	if len(data) >= 3 && data[0] == 0 && data[1] == 0 && data[2] == 1 {
		return true
	}
	return len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1
}

// AppendAnnexB appends n with a four-byte start code.
func AppendAnnexB(dst []byte, n []byte) []byte { return sx.AppendAnnexB(dst, n) }

// AppendLengthPrefixed appends n with a big-endian length prefix of ls
// bytes (1, 2 or 4); false (dst unchanged) when n does not fit.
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
