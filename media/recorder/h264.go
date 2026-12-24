package recorder

import (
	"encoding/binary"

	"browser/media/codec/video/h264"
)

// mp4MuxerAvailable: the fragmented MP4 muxer (media/container/mp4mux)
// writes H.264 and Opus.
const mp4MuxerAvailable = true

// h264Converter turns the encoder's Annex B access units into the
// length-prefixed (4-byte) samples Matroska and MP4 store, and builds the
// avcC record from the first SPS and PPS.
type h264Converter struct {
	nals []h264.NAL
}

// convert returns the AVCC sample (nil when the access unit is invalid)
// and, when the unit carries an SPS and a PPS, an avcC record. Access
// unit delimiters are dropped; parameter sets stay in band as well.
func (c *h264Converter) convert(annexB []byte) (sample, avcC []byte) {
	nals, err := h264.SplitNALs(c.nals, annexB, h264.AnnexB, 4096, 16<<20)
	c.nals = nals[:0]
	if err != nil || len(nals) == 0 {
		return nil, nil
	}
	var sps []byte
	var pps [][]byte
	n := 0
	for _, u := range nals {
		if u.Type != h264.NALAUD {
			n += 4 + len(u.Data)
		}
	}
	sample = make([]byte, 0, n)
	for _, u := range nals {
		switch u.Type {
		case h264.NALAUD:
			continue
		case h264.NALSPS:
			if sps == nil {
				sps = u.Data
			}
		case h264.NALPPS:
			if len(pps) < 16 {
				pps = append(pps, u.Data)
			}
		}
		sample = binary.BigEndian.AppendUint32(sample, uint32(len(u.Data)))
		sample = append(sample, u.Data...)
	}
	if sps != nil && len(pps) > 0 {
		if b, err := h264.AppendAVCConfig(nil, sps, pps); err == nil {
			avcC = b
		}
	}
	return sample, avcC
}
