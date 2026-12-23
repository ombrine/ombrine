package flac

import (
	"encoding/binary"
	"errors"
)

// StreamInfo is the FLAC STREAMINFO metadata block.
type StreamInfo struct {
	MinBlockSize, MaxBlockSize int
	MinFrameSize, MaxFrameSize int // 0 = unknown
	SampleRate                 int
	Channels                   int
	BitsPerSample              int
	TotalSamples               int64 // 0 = unknown
	MD5                        [16]byte
}

// StreamInfoSize is the length of a STREAMINFO block body.
const StreamInfoSize = 34

var (
	errStreamInfo = errors.New("flac: invalid STREAMINFO")
	errNoInfo     = errors.New("flac: no STREAMINFO in config")
)

// ParseStreamInfo decodes a 34-byte STREAMINFO body.
func ParseStreamInfo(b []byte) (StreamInfo, error) {
	if len(b) < StreamInfoSize {
		return StreamInfo{}, errStreamInfo
	}
	si := StreamInfo{
		MinBlockSize: int(binary.BigEndian.Uint16(b[0:])),
		MaxBlockSize: int(binary.BigEndian.Uint16(b[2:])),
		MinFrameSize: int(b[4])<<16 | int(b[5])<<8 | int(b[6]),
		MaxFrameSize: int(b[7])<<16 | int(b[8])<<8 | int(b[9]),
	}
	v := binary.BigEndian.Uint64(b[10:18])
	si.SampleRate = int(v >> 44)
	si.Channels = int(v>>41&7) + 1
	si.BitsPerSample = int(v>>36&31) + 1
	si.TotalSamples = int64(v & (1<<36 - 1))
	copy(si.MD5[:], b[18:34])
	if si.BitsPerSample < 4 || si.SampleRate > 655350 {
		return StreamInfo{}, errStreamInfo
	}
	return si, nil
}

// Bytes encodes si as a 34-byte STREAMINFO body.
func (si StreamInfo) Bytes() []byte {
	b := make([]byte, StreamInfoSize)
	binary.BigEndian.PutUint16(b[0:], uint16(si.MinBlockSize))
	binary.BigEndian.PutUint16(b[2:], uint16(si.MaxBlockSize))
	b[4], b[5], b[6] = byte(si.MinFrameSize>>16), byte(si.MinFrameSize>>8), byte(si.MinFrameSize)
	b[7], b[8], b[9] = byte(si.MaxFrameSize>>16), byte(si.MaxFrameSize>>8), byte(si.MaxFrameSize)
	v := uint64(si.SampleRate&(1<<20-1))<<44 | uint64((si.Channels-1)&7)<<41 |
		uint64((si.BitsPerSample-1)&31)<<36 | uint64(si.TotalSamples)&(1<<36-1)
	binary.BigEndian.PutUint64(b[10:], v)
	copy(b[18:], si.MD5[:])
	return b
}

// MetadataBlock types.
const (
	BlockStreamInfo    = 0
	BlockPadding       = 1
	BlockApplication   = 2
	BlockSeekTable     = 3
	BlockVorbisComment = 4
	BlockCueSheet      = 5
	BlockPicture       = 6
)

// ParseConfig finds the STREAMINFO in a codec configuration: a bare
// 34-byte STREAMINFO body, "fLaC" followed by metadata blocks (Matroska
// CodecPrivate), metadata blocks without the marker, or an MP4 dfLa box
// payload (4-byte version/flags then metadata blocks).
func ParseConfig(cfg []byte) (StreamInfo, error) {
	switch {
	case len(cfg) == StreamInfoSize:
		return ParseStreamInfo(cfg)
	case len(cfg) >= 4 && string(cfg[:4]) == "fLaC":
		return findStreamInfo(cfg[4:])
	}
	if si, err := findStreamInfo(cfg); err == nil {
		return si, nil
	}
	if len(cfg) >= 4 && cfg[0] == 0 { // dfLa: version 0 + flags
		return findStreamInfo(cfg[4:])
	}
	return StreamInfo{}, errNoInfo
}

func findStreamInfo(b []byte) (StreamInfo, error) {
	for i := 0; i < 64 && len(b) >= 4; i++ {
		typ := b[0] & 0x7f
		n := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
		if n > len(b)-4 {
			break
		}
		if typ == BlockStreamInfo && n >= StreamInfoSize {
			return ParseStreamInfo(b[4 : 4+n])
		}
		if b[0]&0x80 != 0 {
			break
		}
		b = b[4+n:]
	}
	return StreamInfo{}, errNoInfo
}

// ChannelAssignment of a frame.
const (
	ChannelIndependent = 0 // 1-8 independent channels
	ChannelLeftSide    = 8
	ChannelSideRight   = 9
	ChannelMidSide     = 10
)

// FrameHeader is a parsed FLAC frame header.
type FrameHeader struct {
	VariableBlockSize bool  // blocking strategy bit
	Number            int64 // frame number (fixed) or first sample number (variable)
	BlockSize         int
	SampleRate        int // 0 = from STREAMINFO
	Channels          int
	ChannelAssignment int // 0 for independent, or ChannelLeftSide/SideRight/MidSide
	BitsPerSample     int // 0 = from STREAMINFO
	Size              int // header length in bytes, CRC-8 included
}

var errHeader = errors.New("flac: invalid frame header")

var sampleRateCodes = [12]int{0, 88200, 176400, 192000, 8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000}
var sampleSizeCodes = [8]int{0, 8, 12, -1, 16, 20, 24, 32}

// MaxHeaderSize is the longest possible frame header.
const MaxHeaderSize = 16

// ParseFrameHeader parses (and CRC-8 checks) the frame header at the start
// of b.
func ParseFrameHeader(b []byte) (FrameHeader, error) {
	var h FrameHeader
	if len(b) < 6 || b[0] != 0xFF || b[1]&0xFE != 0xF8 {
		return h, errHeader
	}
	h.VariableBlockSize = b[1]&1 != 0
	bsCode := int(b[2] >> 4)
	srCode := int(b[2] & 15)
	chCode := int(b[3] >> 4)
	ssCode := int(b[3] >> 1 & 7)
	if bsCode == 0 || srCode == 15 || chCode > 10 || sampleSizeCodes[ssCode] < 0 || b[3]&1 != 0 {
		return h, errHeader
	}
	p := 4
	// UTF-8-like coded number.
	c := b[p]
	p++
	var num int64
	var extra int
	switch {
	case c&0x80 == 0:
		num = int64(c)
	case c&0xE0 == 0xC0:
		num, extra = int64(c&0x1F), 1
	case c&0xF0 == 0xE0:
		num, extra = int64(c&0x0F), 2
	case c&0xF8 == 0xF0:
		num, extra = int64(c&0x07), 3
	case c&0xFC == 0xF8:
		num, extra = int64(c&0x03), 4
	case c&0xFE == 0xFC:
		num, extra = int64(c&0x01), 5
	case c == 0xFE:
		num, extra = 0, 6
	default:
		return h, errHeader
	}
	if !h.VariableBlockSize && extra > 5 {
		return h, errHeader
	}
	if len(b) < p+extra {
		return h, errHeader
	}
	for range extra {
		if b[p]&0xC0 != 0x80 {
			return h, errHeader
		}
		num = num<<6 | int64(b[p]&0x3F)
		p++
	}
	h.Number = num
	switch {
	case bsCode == 1:
		h.BlockSize = 192
	case bsCode <= 5:
		h.BlockSize = 576 << (bsCode - 2)
	case bsCode == 6:
		if len(b) < p+1 {
			return h, errHeader
		}
		h.BlockSize = int(b[p]) + 1
		p++
	case bsCode == 7:
		if len(b) < p+2 {
			return h, errHeader
		}
		h.BlockSize = int(binary.BigEndian.Uint16(b[p:])) + 1
		p += 2
	default:
		h.BlockSize = 256 << (bsCode - 8)
	}
	switch {
	case srCode < 12:
		h.SampleRate = sampleRateCodes[srCode]
	case srCode == 12:
		if len(b) < p+1 {
			return h, errHeader
		}
		h.SampleRate = int(b[p]) * 1000
		p++
	default:
		if len(b) < p+2 {
			return h, errHeader
		}
		h.SampleRate = int(binary.BigEndian.Uint16(b[p:]))
		if srCode == 14 {
			h.SampleRate *= 10
		}
		p += 2
	}
	if len(b) < p+1 {
		return h, errHeader
	}
	if CRC8(b[:p]) != b[p] {
		return h, errHeader
	}
	p++
	if chCode < 8 {
		h.Channels = chCode + 1
	} else {
		h.Channels = 2
		h.ChannelAssignment = chCode
	}
	h.BitsPerSample = sampleSizeCodes[ssCode]
	h.Size = p
	return h, nil
}
