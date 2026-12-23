package h264

import (
	"encoding/binary"
	"errors"

	sx "browser/media/codec/video/h264syntax"
)

// AVCConfig is h264syntax's parsed avcC record.
type AVCConfig = sx.AVCConfig

// ParseAVCConfig parses an avcC record (h264syntax), mapping its errors.
func ParseAVCConfig(b []byte) (*AVCConfig, error) {
	c, err := sx.ParseAVCConfig(b, sx.Limits{})
	if err != nil {
		return nil, syntaxErr(err)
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
