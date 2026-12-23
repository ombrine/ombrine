package opus

import (
	"encoding/binary"
	"errors"
)

// Head is a parsed OpusHead identification header (RFC 7845 section 5.1).
type Head struct {
	Version       int
	Channels      int    // output channel count
	PreSkip       int    // samples at 48 kHz to discard at the start
	InputRate     int    // original input sample rate (informational)
	OutputGain    int    // Q7.8 dB, applied by the decoder
	MappingFamily int    // 0, 1, 2 or 255
	Streams       int    // number of elementary streams
	Coupled       int    // number of coupled (stereo) streams
	Mapping       []byte // per output channel: coded channel index or 255 (silence)
}

// ErrHead reports a malformed or unsupported OpusHead.
var ErrHead = errors.New("opus: invalid OpusHead")

// maxOutputChannels caps the channel count we decode (media.MaxChannels).
const maxOutputChannels = 8

// ParseHead parses an OpusHead packet (Ogg ID header, Matroska
// CodecPrivate, or MP4 dOps converted to OpusHead layout by the
// container). Families 2 (ambisonics, decoded as discrete channels) and
// 255 are accepted with up to 8 channels; family 3 (projection with a
// demixing matrix) is not supported.
func ParseHead(b []byte) (*Head, error) {
	if len(b) < 19 || string(b[:8]) != "OpusHead" {
		return nil, ErrHead
	}
	h := &Head{
		Version:       int(b[8]),
		Channels:      int(b[9]),
		PreSkip:       int(binary.LittleEndian.Uint16(b[10:])),
		InputRate:     int(binary.LittleEndian.Uint32(b[12:])),
		OutputGain:    int(int16(binary.LittleEndian.Uint16(b[16:]))),
		MappingFamily: int(b[18]),
	}
	// Major version 0 only (versions 0-15 are compatible).
	if h.Version>>4 != 0 {
		return nil, ErrHead
	}
	if h.Channels < 1 {
		return nil, ErrHead
	}
	switch h.MappingFamily {
	case 0:
		if h.Channels > 2 {
			return nil, ErrHead
		}
		h.Streams = 1
		h.Coupled = h.Channels - 1
		h.Mapping = []byte{0, 1}[:h.Channels]
		return h, nil
	case 1, 2, 255:
	default:
		return nil, ErrHead
	}
	if h.MappingFamily == 1 && h.Channels > 8 {
		return nil, ErrHead
	}
	if h.Channels > maxOutputChannels {
		return nil, ErrHead
	}
	if len(b) < 21+h.Channels {
		return nil, ErrHead
	}
	h.Streams = int(b[19])
	h.Coupled = int(b[20])
	if h.Streams < 1 || h.Coupled > h.Streams || h.Streams+h.Coupled > 255 {
		return nil, ErrHead
	}
	h.Mapping = append([]byte(nil), b[21:21+h.Channels]...)
	for _, m := range h.Mapping {
		if m != 255 && int(m) >= h.Streams+h.Coupled {
			return nil, ErrHead
		}
	}
	return h, nil
}
