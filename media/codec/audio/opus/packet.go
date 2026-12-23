package opus

import "errors"

// Errors of the raw packet API. The audio.Decoder wraps them in
// audio.ErrCorrupt.
var (
	ErrInvalidPacket  = errors.New("opus: invalid packet")
	ErrBufferTooSmall = errors.New("opus: output buffer too small")
	ErrBadArg         = errors.New("opus: bad argument")
	ErrInternal       = errors.New("opus: internal decoder error")
)

// Modes and bandwidths (RFC 6716 section 3.1).
const (
	modeSILK   = 1000 // MODE_SILK_ONLY
	modeHybrid = 1001 // MODE_HYBRID
	modeCELT   = 1002 // MODE_CELT_ONLY

	BandwidthNarrow    = 1101 // 4 kHz
	BandwidthMedium    = 1102 // 6 kHz
	BandwidthWide      = 1103 // 8 kHz
	BandwidthSuperWide = 1104 // 12 kHz
	BandwidthFull      = 1105 // 20 kHz
)

// maxFrames is the most frames one packet can hold (48 x 2.5 ms = 120 ms).
const maxFrames = 48

// packetMode returns the coding mode of a TOC byte.
func packetMode(toc byte) int {
	switch {
	case toc&0x80 != 0:
		return modeCELT
	case toc&0x60 == 0x60:
		return modeHybrid
	}
	return modeSILK
}

// PacketBandwidth returns the audio bandwidth signalled by a TOC byte.
func PacketBandwidth(toc byte) int {
	switch {
	case toc&0x80 != 0:
		bw := BandwidthMedium + int(toc>>5&3)
		if bw == BandwidthMedium {
			bw = BandwidthNarrow
		}
		return bw
	case toc&0x60 == 0x60:
		if toc&0x10 != 0 {
			return BandwidthFull
		}
		return BandwidthSuperWide
	}
	return BandwidthNarrow + int(toc>>5&3)
}

// PacketChannels returns the coded channel count of a TOC byte.
func PacketChannels(toc byte) int {
	if toc&4 != 0 {
		return 2
	}
	return 1
}

// SamplesPerFrame returns the frame duration of a TOC byte in samples at fs.
func SamplesPerFrame(toc byte, fs int) int {
	switch {
	case toc&0x80 != 0:
		return (fs << (toc >> 3 & 3)) / 400
	case toc&0x60 == 0x60:
		if toc&8 != 0 {
			return fs / 50
		}
		return fs / 100
	}
	n := toc >> 3 & 3
	if n == 3 {
		return fs * 60 / 1000
	}
	return (fs << n) / 100
}

// packet is a parsed Opus packet (opus_packet_parse).
type packet struct {
	toc     byte
	count   int
	frames  [maxFrames][]byte
	padding int // padding bytes (excluded from frames)
	// selfLen is the number of bytes the packet occupied (for
	// self-delimited packets inside multistream packets).
	selfLen int
}

func parseSize(data []byte) (size, n int) {
	if len(data) < 1 {
		return -1, -1
	}
	if data[0] < 252 {
		return int(data[0]), 1
	}
	if len(data) < 2 {
		return -1, -1
	}
	return 4*int(data[1]) + int(data[0]), 2
}

// parsePacket splits an Opus packet into frames (opus_packet_parse_impl).
// With selfDelimited the last frame's size is coded explicitly (RFC 6716
// appendix B) and p.selfLen tells where the packet ends.
func parsePacket(data []byte, selfDelimited bool, p *packet) error {
	if len(data) == 0 {
		return ErrInvalidPacket
	}
	var size [maxFrames]int
	framesize := SamplesPerFrame(data[0], 48000)
	toc := data[0]
	pos := 1
	length := len(data) - 1
	lastSize := length
	cbr := false
	count := 0
	pad := 0
	switch toc & 3 {
	case 0:
		count = 1
	case 1:
		count = 2
		cbr = true
		if !selfDelimited {
			if length&1 != 0 {
				return ErrInvalidPacket
			}
			lastSize = length / 2
			size[0] = lastSize
		}
	case 2:
		count = 2
		s, n := parseSize(data[pos:])
		if n < 0 {
			return ErrInvalidPacket
		}
		length -= n
		if s > length {
			return ErrInvalidPacket
		}
		size[0] = s
		pos += n
		lastSize = length - s
	default:
		if length < 1 {
			return ErrInvalidPacket
		}
		ch := data[pos]
		pos++
		count = int(ch & 0x3f)
		if count <= 0 || framesize*count > 5760 {
			return ErrInvalidPacket
		}
		length--
		if ch&0x40 != 0 {
			for {
				if length <= 0 {
					return ErrInvalidPacket
				}
				b := int(data[pos])
				pos++
				length--
				tmp := b
				if b == 255 {
					tmp = 254
				}
				length -= tmp
				pad += tmp
				if b != 255 {
					break
				}
			}
		}
		if length < 0 {
			return ErrInvalidPacket
		}
		cbr = ch&0x80 == 0
		if !cbr {
			lastSize = length
			for i := 0; i < count-1; i++ {
				s, n := parseSize(data[pos:])
				if n < 0 {
					return ErrInvalidPacket
				}
				length -= n
				if s > length {
					return ErrInvalidPacket
				}
				size[i] = s
				pos += n
				lastSize -= n + s
			}
			if lastSize < 0 {
				return ErrInvalidPacket
			}
		} else if !selfDelimited {
			lastSize = length / count
			if lastSize*count != length {
				return ErrInvalidPacket
			}
			for i := 0; i < count-1; i++ {
				size[i] = lastSize
			}
		}
	}
	if selfDelimited {
		s, n := parseSize(data[pos:])
		if n < 0 {
			return ErrInvalidPacket
		}
		length -= n
		if s > length {
			return ErrInvalidPacket
		}
		size[count-1] = s
		pos += n
		if cbr {
			if s*count > length {
				return ErrInvalidPacket
			}
			for i := 0; i < count-1; i++ {
				size[i] = s
			}
		} else if n+s > lastSize {
			return ErrInvalidPacket
		}
	} else {
		if lastSize > 1275 {
			return ErrInvalidPacket
		}
		size[count-1] = lastSize
	}
	p.toc = toc
	p.count = count
	p.padding = pad
	for i := 0; i < count; i++ {
		if size[i] > len(data)-pos {
			return ErrInvalidPacket
		}
		p.frames[i] = data[pos : pos+size[i] : pos+size[i]]
		pos += size[i]
	}
	p.selfLen = pos + pad
	if p.selfLen > len(data) {
		return ErrInvalidPacket
	}
	return nil
}

// PacketSamples returns the number of samples per channel a packet decodes
// to at fs (opus_packet_get_nb_samples), or an error for a malformed TOC.
func PacketSamples(data []byte, fs int) (int, error) {
	if len(data) < 1 {
		return 0, ErrBadArg
	}
	var count int
	switch data[0] & 3 {
	case 0:
		count = 1
	case 3:
		if len(data) < 2 {
			return 0, ErrInvalidPacket
		}
		count = int(data[1] & 0x3f)
	default:
		count = 2
	}
	n := count * SamplesPerFrame(data[0], fs)
	if n*25 > fs*3 {
		return 0, ErrInvalidPacket
	}
	return n, nil
}
