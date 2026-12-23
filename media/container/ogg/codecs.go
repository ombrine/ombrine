package ogg

import (
	"encoding/binary"

	"browser/media"
	"browser/media/codec/audio/vorbis"
)

type codecKind int

const (
	codecUnknown codecKind = iota
	codecVorbis
	codecOpus
	codecFLAC
)

// identify classifies a logical stream from its first (BOS) packet.
func identify(p []byte) codecKind {
	switch {
	case vorbis.IsHeader(p, 1):
		return codecVorbis
	case len(p) >= 19 && string(p[:8]) == "OpusHead":
		return codecOpus
	case len(p) >= 51 && p[0] == 0x7f && string(p[1:5]) == "FLAC" && string(p[9:13]) == "fLaC":
		return codecFLAC
	}
	return codecUnknown
}

// minimalComment is an empty Vorbis comment header; the track Config uses
// it instead of the stream's (possibly huge, cover-art carrying) one.
var minimalComment = []byte{3, 'v', 'o', 'r', 'b', 'i', 's', 0, 0, 0, 0, 0, 0, 0, 0, 1}

// opusHead holds the OpusHead fields the demuxer needs.
type opusHead struct {
	channels int
	preSkip  int
}

func parseOpusHead(p []byte) (opusHead, bool) {
	var h opusHead
	if len(p) < 19 || string(p[:8]) != "OpusHead" || p[8]>>4 != 0 {
		return h, false
	}
	h.channels = int(p[9])
	h.preSkip = int(binary.LittleEndian.Uint16(p[10:]))
	family := p[18]
	if h.channels == 0 || (family == 0 && h.channels > 2) {
		return h, false
	}
	if family != 0 && len(p) < 21+h.channels {
		return h, false
	}
	return h, true
}

// opusDuration returns the duration of an Opus packet in 48 kHz samples
// from its TOC (RFC 6716 section 3.1), 0 if invalid.
func opusDuration(p []byte) int {
	if len(p) < 1 {
		return 0
	}
	cfg := int(p[0] >> 3)
	var fs int // frame size in samples at 48 kHz
	switch {
	case cfg < 12: // SILK 10/20/40/60 ms
		fs = [4]int{480, 960, 1920, 2880}[cfg&3]
	case cfg < 16: // hybrid 10/20 ms
		fs = [2]int{480, 960}[cfg&1]
	default: // CELT 2.5/5/10/20 ms
		fs = [4]int{120, 240, 480, 960}[cfg&3]
	}
	var frames int
	switch p[0] & 3 {
	case 0:
		frames = 1
	case 1, 2:
		frames = 2
	case 3:
		if len(p) < 2 {
			return 0
		}
		frames = int(p[1] & 63)
	}
	d := fs * frames
	if d > 5760 { // 120 ms maximum
		return 0
	}
	return d
}

// flacInfo is what the demuxer takes from STREAMINFO.
type flacInfo struct {
	rate, channels, bits int
	minBlock, maxBlock   int
	totalSamples         int64
}

func parseStreamInfo(b []byte) (flacInfo, bool) {
	var fi flacInfo
	if len(b) < 34 {
		return fi, false
	}
	fi.minBlock = int(binary.BigEndian.Uint16(b[0:]))
	fi.maxBlock = int(binary.BigEndian.Uint16(b[2:]))
	fi.rate = int(b[10])<<12 | int(b[11])<<4 | int(b[12])>>4
	fi.channels = int(b[12]>>1&7) + 1
	fi.bits = int(b[12]&1)<<4 | int(b[13]>>4) + 1
	fi.totalSamples = int64(b[13]&15)<<32 | int64(binary.BigEndian.Uint32(b[14:]))
	if fi.rate == 0 || fi.rate > media.MaxSampleRate || fi.maxBlock < 16 && fi.maxBlock != 0 {
		return fi, false
	}
	return fi, true
}

// flacFrameBlockSize returns the block size of a FLAC frame from its
// header (FLAC format: frame header), 0 if p is not a frame.
func flacFrameBlockSize(p []byte) int {
	if len(p) < 5 || p[0] != 0xff || p[1]&0xfe != 0xf8 {
		return 0
	}
	code := int(p[2] >> 4)
	switch {
	case code == 0:
		return 0
	case code == 1:
		return 192
	case code <= 5:
		return 576 << (code - 2)
	case code >= 8:
		return 256 << (code - 8)
	}
	// 6/7: the size follows the UTF-8-like coded frame/sample number.
	i := 4
	b := p[4]
	n := 0
	switch {
	case b < 0x80:
		n = 0
	case b&0xe0 == 0xc0:
		n = 1
	case b&0xf0 == 0xe0:
		n = 2
	case b&0xf8 == 0xf0:
		n = 3
	case b&0xfc == 0xf8:
		n = 4
	case b&0xfe == 0xfc:
		n = 5
	case b == 0xfe:
		n = 6
	default:
		return 0
	}
	i += 1 + n
	if code == 6 {
		if len(p) <= i {
			return 0
		}
		return int(p[i]) + 1
	}
	if len(p) <= i+1 {
		return 0
	}
	return int(binary.BigEndian.Uint16(p[i:])) + 1
}
