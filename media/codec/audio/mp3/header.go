package mp3

// Header is a parsed MPEG audio frame header.
type Header struct {
	Version    int // 1 = MPEG-1, 2 = MPEG-2 (LSF), 25 = MPEG-2.5
	Layer      int // 1, 2 or 3
	Bitrate    int // bits per second; 0 = free format
	SampleRate int
	Channels   int
	Mode       int // 0 stereo, 1 joint stereo, 2 dual channel, 3 mono
	ModeExt    int
	Padding    bool
	CRC        bool // a 16-bit CRC follows the header
	// FrameSize is the frame length in bytes including the header and
	// padding; 0 for free-format frames (the length is not coded).
	FrameSize int
	Samples   int // samples per channel in the frame
}

// HeaderSize is the size of an MPEG audio frame header.
const HeaderSize = 4

// Channel modes.
const (
	ModeStereo      = 0
	ModeJointStereo = 1
	ModeDual        = 2
	ModeMono        = 3
)

// halfrate[mpeg1][layer-1][index] is half the bitrate in kbit/s.
var halfrate = [2][3][15]uint8{
	{{0, 4, 8, 12, 16, 20, 24, 28, 32, 40, 48, 56, 64, 72, 80}, {0, 4, 8, 12, 16, 20, 24, 28, 32, 40, 48, 56, 64, 72, 80}, {0, 16, 24, 28, 32, 40, 48, 56, 64, 72, 80, 88, 96, 112, 128}},
	{{0, 16, 20, 24, 28, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160}, {0, 16, 24, 28, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192}, {0, 16, 32, 48, 64, 80, 96, 112, 128, 144, 160, 176, 192, 208, 224}},
}

var baseRates = [3]int{44100, 48000, 32000}

// hdrValid is minimp3's header plausibility check on 4 raw bytes.
func hdrValid(h []byte) bool {
	return len(h) >= 4 && h[0] == 0xff &&
		(h[1]&0xF0 == 0xf0 || h[1]&0xFE == 0xe2) &&
		(h[1]>>1)&3 != 0 &&
		h[2]>>4 != 15 &&
		(h[2]>>2)&3 != 3
}

// ParseHeader parses the 4-byte frame header at the start of b.
func ParseHeader(b []byte) (Header, bool) {
	if !hdrValid(b) {
		return Header{}, false
	}
	var h Header
	mpeg1 := b[1]&0x08 != 0
	notMPEG25 := b[1]&0x10 != 0
	switch {
	case mpeg1:
		h.Version = 1
	case notMPEG25:
		h.Version = 2
	default:
		h.Version = 25
	}
	h.Layer = 4 - int(b[1]>>1&3)
	m1 := 0
	if mpeg1 {
		m1 = 1
	}
	h.Bitrate = 2000 * int(halfrate[m1][3-h.Layer][b[2]>>4])
	h.SampleRate = baseRates[b[2]>>2&3]
	if !mpeg1 {
		h.SampleRate >>= 1
	}
	if !notMPEG25 {
		h.SampleRate >>= 1
	}
	h.Padding = b[2]&2 != 0
	h.CRC = b[1]&1 == 0
	h.Mode = int(b[3] >> 6)
	h.ModeExt = int(b[3] >> 4 & 3)
	h.Channels = 2
	if h.Mode == ModeMono {
		h.Channels = 1
	}
	switch {
	case h.Layer == 1:
		h.Samples = 384
	case h.Layer == 3 && !mpeg1:
		h.Samples = 576
	default:
		h.Samples = 1152
	}
	if h.Bitrate != 0 {
		fb := h.Samples * (h.Bitrate / 1000) * 125 / h.SampleRate
		pad := 0
		if h.Padding {
			pad = 1
		}
		if h.Layer == 1 {
			fb &^= 3
			pad *= 4
		}
		h.FrameSize = fb + pad
	}
	return h, true
}

// Compatible reports whether two headers can belong to the same stream
// (same version, layer and sample rate; both free format or neither),
// minimp3's hdr_compare.
func Compatible(a, b []byte) bool {
	return hdrValid(a) && hdrValid(b) &&
		(a[1]^b[1])&0xFE == 0 &&
		(a[2]^b[2])&0x0C == 0 &&
		(a[2]&0xF0 == 0) == (b[2]&0xF0 == 0)
}

// SideInfoSize returns the Layer III side information size for a header
// (excluding the optional CRC), which is where Xing/Info tags start.
func SideInfoSize(h Header) int {
	switch {
	case h.Version == 1 && h.Channels == 1:
		return 17
	case h.Version == 1:
		return 32
	case h.Channels == 1:
		return 9
	default:
		return 17
	}
}
