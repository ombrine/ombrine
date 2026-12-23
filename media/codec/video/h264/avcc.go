package h264

import (
	"encoding/binary"
	"errors"
)

// AVCConfig is an AVCDecoderConfigurationRecord (ISO/IEC 14496-15 5.3.3.1,
// the MP4 avcC box payload / Matroska CodecPrivate of V_MPEG4/ISO/AVC).
type AVCConfig struct {
	Profile, Compat, Level int
	LengthSize             int      // 1, 2 or 4
	SPS, PPS               [][]byte // escaped NAL units (header byte included), pointing into the input
}

// ParseAVCConfig parses an avcC record. At most 32 SPS and 256 PPS are
// accepted; trailing extension fields (High profiles) are ignored.
func ParseAVCConfig(b []byte) (*AVCConfig, error) {
	if len(b) < 7 {
		return nil, errors.New("h264: avcC too short")
	}
	if b[0] != 1 {
		return nil, errors.New("h264: avcC version is not 1")
	}
	c := &AVCConfig{Profile: int(b[1]), Compat: int(b[2]), Level: int(b[3]), LengthSize: int(b[4]&3) + 1}
	if c.LengthSize == 3 {
		return nil, errors.New("h264: avcC length size 3")
	}
	n := int(b[5] & 31)
	p := b[6:]
	read := func() ([]byte, error) {
		if len(p) < 2 {
			return nil, errors.New("h264: truncated avcC")
		}
		l := int(binary.BigEndian.Uint16(p))
		p = p[2:]
		if l == 0 || l > len(p) {
			return nil, errors.New("h264: bad avcC parameter set length")
		}
		s := p[:l]
		p = p[l:]
		return s, nil
	}
	for i := 0; i < n; i++ {
		s, err := read()
		if err != nil {
			return nil, err
		}
		c.SPS = append(c.SPS, s)
	}
	if len(p) < 1 {
		// Some muxers write no PPS count when there is none (avc3).
		return c, nil
	}
	n = int(p[0])
	p = p[1:]
	for i := 0; i < n; i++ {
		s, err := read()
		if err != nil {
			return nil, err
		}
		c.PPS = append(c.PPS, s)
	}
	return c, nil
}

// AppendAVCConfig serialises an avcC record for one SPS and its PPSs
// (length size 4), as format descriptions and MP4 muxers want it.
func AppendAVCConfig(dst []byte, sps []byte, pps [][]byte) ([]byte, error) {
	if len(sps) < 4 || len(sps) > 0xffff || len(pps) == 0 || len(pps) > 255 {
		return dst, errors.New("h264: bad parameter sets for avcC")
	}
	dst = append(dst, 1, sps[1], sps[2], sps[3], 0xff, 0xe1)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(sps)))
	dst = append(dst, sps...)
	dst = append(dst, byte(len(pps)))
	for _, p := range pps {
		if len(p) > 0xffff {
			return dst, errors.New("h264: PPS too large for avcC")
		}
		dst = binary.BigEndian.AppendUint16(dst, uint16(len(p)))
		dst = append(dst, p...)
	}
	return dst, nil
}
