package webcodecs

import (
	"encoding/binary"

	"browser/media"
	"browser/media/codec/video/h264"
)

// IsKeyFrame reports whether an encoded video chunk is a key frame of
// codec (Chromium checks chunks marked "key" after configure and flush and
// throws a DataError for the ones that are not). ok is false when the
// data cannot be classified (truncated, unknown framing): the chunk is
// then taken as marked. avcc is the H.264 NAL length size from the avcC
// description (0: Annex B).
func IsKeyFrame(codec string, data []byte, avccLen int) (key, ok bool) {
	switch codec {
	case media.CodecVP8:
		if len(data) < 3 {
			return false, false
		}
		// frame tag bit 0: 0 = key frame (RFC 6386 9.1)
		return data[0]&1 == 0, true
	case media.CodecVP9:
		return vp9Key(data)
	case media.CodecAV1:
		return av1Key(data)
	case media.CodecH264:
		f := h264.AnnexB
		if avccLen > 0 {
			var err error
			if f, err = h264.FormatForLengthSize(avccLen); err != nil {
				return false, false
			}
		}
		nals, err := h264.SplitNALs(nil, data, f, 4096, media.MaxSampleSize)
		if err != nil {
			return false, false
		}
		for _, n := range nals {
			if n.Type == h264.NALSliceIDR {
				return true, true
			}
		}
		return false, len(nals) > 0
	}
	return false, false
}

// vp9Key reads the frame type of a VP9 frame (the last frame of a
// superframe is the displayed one; the first decides decodability).
func vp9Key(data []byte) (bool, bool) {
	if len(data) < 1 {
		return false, false
	}
	b := data[0]
	// frame_marker(2) profile_low(1) profile_high(1) [reserved(1) if
	// profile 3] show_existing_frame(1) frame_type(1)
	if b>>6 != 2 {
		return false, false
	}
	profile := int(b>>5&1) | int(b>>4&1)<<1
	bit := 4 // next bit index, MSB first
	if profile == 3 {
		bit++
	}
	get := func() (int, bool) {
		byteIdx, sh := bit/8, 7-bit%8
		if byteIdx >= len(data) {
			return 0, false
		}
		bit++
		return int(data[byteIdx]>>sh) & 1, true
	}
	show, ok := get()
	if !ok {
		return false, false
	}
	if show == 1 {
		return false, true
	}
	ft, ok := get()
	if !ok {
		return false, false
	}
	return ft == 0, true
}

// av1Key looks for a sequence header and a key frame header in a
// temporal unit (low-overhead OBU format).
func av1Key(data []byte) (bool, bool) {
	seq := false
	for n := 0; len(data) > 0 && n < 4096; n++ {
		h := data[0]
		if h&0x80 != 0 {
			return false, false
		}
		typ := h >> 3 & 15
		ext := h&4 != 0
		hasSize := h&2 != 0
		p := 1
		if ext {
			p++
		}
		if p > len(data) {
			return false, false
		}
		size := len(data) - p
		if hasSize {
			v, l := leb128(data[p:])
			if l == 0 || v > uint64(len(data)-p-l) {
				return false, false
			}
			p += l
			size = int(v)
		}
		payload := data[p : p+size]
		switch typ {
		case 1: // OBU_SEQUENCE_HEADER
			seq = true
		case 3, 6: // OBU_FRAME_HEADER, OBU_FRAME
			if len(payload) == 0 {
				return false, false
			}
			// with reduced_still_picture_header unknown here, read the
			// common case: show_existing_frame(1) frame_type(2)
			b := payload[0]
			if b&0x80 != 0 {
				return false, true
			}
			ft := b >> 5 & 3
			return ft == 0 && seq, true
		}
		data = data[p+size:]
	}
	return false, seq
}

func leb128(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < 8 && i < len(b); i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

// AVCLengthSize returns the NAL length size of an avcC description (0
// when invalid).
func AVCLengthSize(desc []byte) int {
	c, err := h264.ParseAVCConfig(desc)
	if err != nil {
		return 0
	}
	return c.LengthSize
}

// h264Out converts an encoder's Annex B access unit to what a
// VideoEncoder outputs: for the "avc" format, 4-byte length prefixes
// without parameter sets (they go to the avcC description, returned when
// the unit carried an SPS and PPS); for "annexb" the data as it is.
type h264Out struct {
	sps, pps []byte
	nals     []h264.NAL
}

func (o *h264Out) convert(data []byte, avc bool) (out, desc []byte, err error) {
	o.nals, err = h264.SplitNALs(o.nals, data, h264.AnnexB, 4096, media.MaxSampleSize)
	if err != nil {
		return nil, nil, err
	}
	newParams := false
	for _, n := range o.nals {
		switch n.Type {
		case h264.NALSPS:
			if string(n.Data) != string(o.sps) {
				o.sps = append(o.sps[:0], n.Data...)
				newParams = true
			}
		case h264.NALPPS:
			if string(n.Data) != string(o.pps) {
				o.pps = append(o.pps[:0], n.Data...)
				newParams = true
			}
		}
	}
	if newParams && len(o.sps) > 0 && len(o.pps) > 0 {
		desc, _ = h264.AppendAVCConfig(nil, o.sps, [][]byte{o.pps})
	}
	if !avc {
		return append([]byte(nil), data...), desc, nil
	}
	out = make([]byte, 0, len(data)+16)
	for _, n := range o.nals {
		switch n.Type {
		case h264.NALSPS, h264.NALPPS, h264.NALAUD:
			continue
		}
		out = binary.BigEndian.AppendUint32(out, uint32(len(n.Data)))
		out = append(out, n.Data...)
	}
	return out, desc, nil
}

// h264Description returns the avcC record of the last parameter sets.
func (o *h264Out) description() []byte {
	if len(o.sps) == 0 || len(o.pps) == 0 {
		return nil
	}
	d, _ := h264.AppendAVCConfig(nil, o.sps, [][]byte{o.pps})
	return d
}
