package aac

import "browser/media/codec/audio"

// ADTSHeader is a parsed ADTS frame header (ISO/IEC 14496-3 1.A.2.2 /
// ISO/IEC 13818-7 6.2).
type ADTSHeader struct {
	MPEG2            bool
	ProtectionAbsent bool
	ObjectType       int // profile + 1 (2 = LC)
	RateIndex        int
	SampleRate       int
	ChannelConfig    int
	FrameLength      int // whole frame, header included
	BufferFullness   int
	RawBlocks        int // raw_data_blocks in the frame (1..4)
	HeaderLength     int // 7, or 9 with CRC
}

// ADTSHeaderSize is the size of the fixed and variable header without CRC.
const ADTSHeaderSize = 7

// IsADTSSync reports whether b starts with an ADTS syncword and layer 0.
func IsADTSSync(b []byte) bool {
	return len(b) >= 2 && b[0] == 0xff && b[1]&0xf6 == 0xf0
}

// Parse parses the header at the start of b (at least 7 bytes).
func (h *ADTSHeader) Parse(b []byte) error {
	if len(b) < ADTSHeaderSize {
		return audio.Corruptf("aac: short ADTS header")
	}
	if !IsADTSSync(b) {
		return audio.Corruptf("aac: no ADTS sync")
	}
	h.MPEG2 = b[1]&0x08 != 0
	h.ProtectionAbsent = b[1]&0x01 != 0
	h.ObjectType = int(b[2]>>6) + 1
	h.RateIndex = int(b[2]>>2) & 0xf
	if h.RateIndex >= len(sampleRates) {
		return audio.Corruptf("aac: ADTS sampling frequency index %d", h.RateIndex)
	}
	h.SampleRate = sampleRates[h.RateIndex]
	h.ChannelConfig = int(b[2]&1)<<2 | int(b[3]>>6)
	h.FrameLength = int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
	h.BufferFullness = int(b[5]&0x1f)<<6 | int(b[6]>>2)
	h.RawBlocks = int(b[6]&3) + 1
	h.HeaderLength = 7
	if !h.ProtectionAbsent {
		h.HeaderLength = 9
		if h.RawBlocks > 1 {
			h.HeaderLength += 2 * (h.RawBlocks - 1)
		}
	}
	if h.FrameLength < h.HeaderLength+1 {
		return audio.Corruptf("aac: ADTS frame length %d", h.FrameLength)
	}
	return nil
}

func (h *ADTSHeader) sameStream(o *ADTSHeader) bool {
	return h.ObjectType == o.ObjectType && h.RateIndex == o.RateIndex && h.ChannelConfig == o.ChannelConfig
}

// Config returns the stream configuration the header describes.
func (h *ADTSHeader) Config() (*Config, error) {
	if h.ObjectType != AOTLC {
		return nil, audio.Unsupportedf("aac: ADTS profile %d", h.ObjectType-1)
	}
	return &Config{
		ObjectType:    AOTLC,
		SampleRate:    h.SampleRate,
		ChannelConfig: h.ChannelConfig,
		FrameLength:   1024,
		SBR:           -1,
		PS:            -1,
	}, nil
}

// AudioSpecificConfig returns the 2-byte AudioSpecificConfig equivalent
// to the header (for containers that need one).
func (h *ADTSHeader) AudioSpecificConfig() []byte {
	v := uint16(h.ObjectType)<<11 | uint16(h.RateIndex)<<7 | uint16(h.ChannelConfig)<<3
	return []byte{byte(v >> 8), byte(v)}
}
