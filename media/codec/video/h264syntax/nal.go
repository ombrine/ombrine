package h264syntax

import "encoding/binary"

// NAL unit types (Table 7-1).
const (
	NALSlice         = 1  // coded slice of a non-IDR picture
	NALSliceDPA      = 2  // data partition A
	NALSliceDPB      = 3  // data partition B
	NALSliceDPC      = 4  // data partition C
	NALSliceIDR      = 5  // coded slice of an IDR picture
	NALSEI           = 6  // supplemental enhancement information
	NALSPS           = 7  // sequence parameter set
	NALPPS           = 8  // picture parameter set
	NALAUD           = 9  // access unit delimiter
	NALEndOfSeq      = 10 // end of sequence
	NALEndOfStream   = 11 // end of stream
	NALFiller        = 12 // filler data
	NALSPSExt        = 13 // sequence parameter set extension
	NALPrefix        = 14 // prefix NAL unit (SVC/MVC)
	NALSubsetSPS     = 15 // subset sequence parameter set
	NALDPS           = 16 // depth parameter set (3D-AVC)
	NALAuxSlice      = 19 // coded slice of an auxiliary picture
	NALSliceExt      = 20 // coded slice extension (SVC/MVC)
	NALSliceExtDepth = 21 // coded slice extension for depth views (3D-AVC)
)

// NALHeader is the parsed nal_unit_header (7.3.1).
type NALHeader struct {
	RefIdc int // nal_ref_idc, 0..3
	Type   int // nal_unit_type, 0..31
	// Size is the header length in bytes: 1, or 4 for types 14, 20 and
	// 21 (the 3-byte SVC/MVC/3D-AVC extension, which is not interpreted).
	Size int
}

// ParseNALHeader parses the NAL unit header at the start of nal (no start
// code). forbidden_zero_bit must be 0.
func ParseNALHeader(nal []byte) (NALHeader, error) {
	if len(nal) == 0 {
		return NALHeader{}, corruptf("empty NAL unit")
	}
	b := nal[0]
	if b&0x80 != 0 {
		return NALHeader{}, corruptf("forbidden_zero_bit set")
	}
	h := NALHeader{RefIdc: int(b>>5) & 3, Type: int(b & 31), Size: 1}
	if h.Type == NALPrefix || h.Type == NALSliceExt || h.Type == NALSliceExtDepth {
		if len(nal) < 4 {
			return NALHeader{}, corruptf("truncated NAL header extension")
		}
		h.Size = 4
	}
	return h, nil
}

// NextAnnexB returns the first NAL unit of an Annex B byte stream and the
// remaining bytes. Leading zero bytes and data before the first start code
// are skipped; trailing zero bytes (trailing_zero_8bits and the first byte
// of a 4-byte start code) are not part of the NAL unit. ok is false when b
// holds no further NAL unit. NextAnnexB does not allocate and has no size
// limit; use SplitAnnexB for bounded splitting.
func NextAnnexB(b []byte) (nal, rest []byte, ok bool) {
	for {
		i := findStartCode(b)
		if i < 0 {
			return nil, nil, false
		}
		b = b[i+3:]
		j := findStartCode(b)
		var n []byte
		if j < 0 {
			n, rest = b, nil
		} else {
			n, rest = b[:j], b[j:]
		}
		for len(n) > 0 && n[len(n)-1] == 0 {
			n = n[:len(n)-1]
		}
		if len(n) > 0 {
			return n, rest, true
		}
		if rest == nil {
			return nil, nil, false
		}
		b = rest
	}
}

// findStartCode returns the index of the first 00 00 01 in b, or -1.
func findStartCode(b []byte) int {
	for i := 0; i+2 < len(b); {
		if b[i+2] > 1 {
			i += 3
			continue
		}
		if b[i+2] == 1 && b[i] == 0 && b[i+1] == 0 {
			return i
		}
		i++
	}
	return -1
}

// SplitAnnexB splits an Annex B byte stream (typically one access unit)
// into NAL units, appending sub-slices of b to dst. It enforces
// l.MaxNALSize and l.MaxNALsPerAU.
func SplitAnnexB(dst [][]byte, b []byte, l Limits) (out [][]byte, err error) {
	defer recoverErr(&err)
	l = l.withDefaults()
	n0 := len(dst)
	for {
		nal, rest, ok := NextAnnexB(b)
		if !ok {
			return dst, nil
		}
		if len(nal) > l.MaxNALSize {
			return dst, unsupportedf("NAL unit of %d bytes exceeds limit %d", len(nal), l.MaxNALSize)
		}
		if len(dst)-n0 >= l.MaxNALsPerAU {
			return dst, unsupportedf("more than %d NAL units", l.MaxNALsPerAU)
		}
		dst = append(dst, nal)
		b = rest
	}
}

// SplitAVCC splits a length-prefixed sample (ISO/IEC 14496-15) into NAL
// units, appending sub-slices of b to dst. lengthSize is 1, 2 or 4.
// Zero-length NAL units are skipped.
func SplitAVCC(dst [][]byte, b []byte, lengthSize int, l Limits) (out [][]byte, err error) {
	defer recoverErr(&err)
	l = l.withDefaults()
	if lengthSize != 1 && lengthSize != 2 && lengthSize != 4 {
		return dst, corruptf("AVCC length size %d", lengthSize)
	}
	n0 := len(dst)
	for len(b) > 0 {
		if len(b) < lengthSize {
			return dst, corruptf("truncated AVCC length")
		}
		var n uint64
		for i := 0; i < lengthSize; i++ {
			n = n<<8 | uint64(b[i])
		}
		b = b[lengthSize:]
		if n > uint64(len(b)) {
			return dst, corruptf("AVCC NAL length %d exceeds sample (%d bytes left)", n, len(b))
		}
		if n > uint64(l.MaxNALSize) {
			return dst, unsupportedf("NAL unit of %d bytes exceeds limit %d", n, l.MaxNALSize)
		}
		if n == 0 {
			continue
		}
		if len(dst)-n0 >= l.MaxNALsPerAU {
			return dst, unsupportedf("more than %d NAL units", l.MaxNALsPerAU)
		}
		dst = append(dst, b[:n])
		b = b[n:]
	}
	return dst, nil
}

// AVCConfig is a parsed AVCDecoderConfigurationRecord (avcC box,
// ISO/IEC 14496-15 5.3.3.1). The parameter set slices point into the
// parsed buffer.
type AVCConfig struct {
	Version       int
	Profile       int
	Compatibility int
	Level         int
	LengthSize    int // lengthSizeMinusOne + 1: 1, 2 or 4
	SPS           [][]byte
	PPS           [][]byte
	// High profile extension (present only for profiles other than 66,
	// 77, 88, and only if the record carries it).
	HasExt         bool
	ChromaFormat   int
	BitDepthLuma   int
	BitDepthChroma int
	SPSExt         [][]byte
}

// ParseAVCConfig parses an avcC record. Parameter sets larger than
// l.MaxParamSetSize are rejected.
func ParseAVCConfig(b []byte, l Limits) (c *AVCConfig, err error) {
	defer recoverErr(&err)
	l = l.withDefaults()
	if len(b) < 7 {
		return nil, corruptf("avcC too short")
	}
	c = &AVCConfig{Version: int(b[0]), Profile: int(b[1]), Compatibility: int(b[2]), Level: int(b[3])}
	if c.Version != 1 {
		return nil, unsupportedf("avcC version %d", c.Version)
	}
	c.LengthSize = int(b[4]&3) + 1
	if c.LengthSize == 3 {
		return nil, corruptf("avcC lengthSizeMinusOne = 2")
	}
	p := 5
	readSets := func(count int) ([][]byte, error) {
		var sets [][]byte
		for i := 0; i < count; i++ {
			if p+2 > len(b) {
				return nil, corruptf("avcC truncated")
			}
			n := int(binary.BigEndian.Uint16(b[p:]))
			p += 2
			if p+n > len(b) {
				return nil, corruptf("avcC parameter set truncated")
			}
			if n > l.MaxParamSetSize {
				return nil, unsupportedf("avcC parameter set of %d bytes", n)
			}
			if n > 0 {
				sets = append(sets, b[p:p+n])
			}
			p += n
		}
		return sets, nil
	}
	nsps := int(b[p] & 31)
	p++
	if c.SPS, err = readSets(nsps); err != nil {
		return nil, err
	}
	if p >= len(b) {
		return nil, corruptf("avcC truncated before PPS count")
	}
	npps := int(b[p])
	p++
	if c.PPS, err = readSets(npps); err != nil {
		return nil, err
	}
	// Optional extension; many muxers omit it even for High profiles, so
	// a short record is accepted.
	if c.Profile != 66 && c.Profile != 77 && c.Profile != 88 && p+4 <= len(b) {
		c.HasExt = true
		c.ChromaFormat = int(b[p] & 3)
		c.BitDepthLuma = int(b[p+1]&7) + 8
		c.BitDepthChroma = int(b[p+2]&7) + 8
		next := int(b[p+3])
		p += 4
		if c.SPSExt, err = readSets(next); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// AnnexBParamSets appends the record's SPS and PPS NAL units to dst in
// Annex B form (4-byte start codes).
func (c *AVCConfig) AnnexBParamSets(dst []byte) []byte {
	for _, s := range c.SPS {
		dst = append(dst, 0, 0, 0, 1)
		dst = append(dst, s...)
	}
	for _, s := range c.PPS {
		dst = append(dst, 0, 0, 0, 1)
		dst = append(dst, s...)
	}
	return dst
}

// AVCCToAnnexB converts a length-prefixed sample to Annex B (4-byte start
// codes), appending to dst.
func AVCCToAnnexB(dst, sample []byte, lengthSize int, l Limits) (out []byte, err error) {
	defer recoverErr(&err)
	var nals [][]byte
	nals, err = SplitAVCC(nals, sample, lengthSize, l)
	if err != nil {
		return dst, err
	}
	return AppendAnnexB(dst, nals...), nil
}

// AppendAnnexB appends the NAL units (escaped, without start codes) to dst
// with 4-byte start codes.
func AppendAnnexB(dst []byte, nals ...[]byte) []byte {
	for _, n := range nals {
		dst = append(dst, 0, 0, 0, 1)
		dst = append(dst, n...)
	}
	return dst
}

// Unescape removes emulation prevention bytes (the 0x03 of every
// 00 00 03 sequence) from an escaped NAL unit, appending the RBSP to dst.
// It returns the extended slice and the number of bytes removed.
func Unescape(dst, nal []byte) ([]byte, int) {
	zeros, removed := 0, 0
	start := 0
	for i := 0; i < len(nal); i++ {
		b := nal[i]
		if zeros >= 2 && b == 3 {
			dst = append(dst, nal[start:i]...)
			start = i + 1
			removed++
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return append(dst, nal[start:]...), removed
}

// Escape inserts emulation prevention bytes into an RBSP (including the
// NAL header byte(s)), appending the NAL unit payload to dst: a 0x03 is
// inserted after every two zero bytes that are followed by a byte <= 3,
// and appended when the RBSP ends in 0x00 (7.4.1).
func Escape(dst, rbsp []byte) []byte {
	zeros := 0
	for _, b := range rbsp {
		if zeros >= 2 && b <= 3 {
			dst = append(dst, 3)
			zeros = 0
		}
		dst = append(dst, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	if len(rbsp) > 0 && rbsp[len(rbsp)-1] == 0 {
		dst = append(dst, 3)
	}
	return dst
}
