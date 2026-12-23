package rtp

import (
	"fmt"
	"strconv"
	"strings"

	"browser/rtc"
)

var (
	errUnknownCodec = fmt.Errorf("rtp: no payload format for codec: %w", rtc.ErrUnsupported)
	errPayload      = fmt.Errorf("rtp: malformed payload: %w", rtc.ErrCorrupt)
	errFrameTooBig  = fmt.Errorf("rtp: frame exceeds limits: %w", rtc.ErrTooLarge)
)

// Codec names beyond the media.Codec* ones (which are "opus", "vp8",
// "vp9", "av1", "h264").
const (
	CodecOpus           = "opus"
	CodecVP8            = "vp8"
	CodecVP9            = "vp9"
	CodecAV1            = "av1"
	CodecH264           = "h264"
	CodecRTX            = "rtx"
	CodecRED            = "red"
	CodecULPFEC         = "ulpfec"
	CodecFlexFEC        = "flexfec-03"
	CodecTelephoneEvent = "telephone-event"
	CodecCN             = "cn"
	CodecPCMU           = "pcmu"
	CodecPCMA           = "pcma"
	CodecG722           = "g722"
)

// Limits bounds depacketizer state (derived from rtc.Limits).
type Limits struct {
	MaxFrameBytes int // largest reassembled unit kept by a depacketizer
}

// LimitsFrom derives the package limits.
func LimitsFrom(l rtc.Limits) Limits {
	l = l.WithDefaults()
	return Limits{MaxFrameBytes: l.MaxFrameBytes}
}

func defaultLimits() Limits { return LimitsFrom(rtc.Limits{}) }

// NewPayloader returns the payloader of a codec (case-insensitive name as in
// a=rtpmap). fmtp carries negotiated parameters: H.264
// "packetization-mode"; RED "pt" (primary payload type, also accepted as
// the a=fmtp "111/111" form under key "") and "distance". RTX is not a
// frame payloader: use AppendRTX/ParseRTX.
func NewPayloader(codec string, fmtp map[string]string) (Payloader, error) {
	switch strings.ToLower(codec) {
	case CodecOpus, CodecPCMU, CodecPCMA, CodecG722, CodecCN, CodecTelephoneEvent:
		return passthroughPayloader{}, nil
	case CodecVP8:
		return &VP8Payloader{}, nil
	case CodecVP9:
		return &VP9Payloader{}, nil
	case CodecH264:
		mode := 1
		if v, ok := fmtp["packetization-mode"]; ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || (n != 0 && n != 1) {
				return nil, fmt.Errorf("rtp: h264 packetization-mode %q: %w", v, rtc.ErrUnsupported)
			}
			mode = n
		}
		return &H264Payloader{Mode: mode}, nil
	case CodecAV1:
		return &AV1Payloader{}, nil
	case CodecRED:
		pt, dist := uint8(0), 1
		if v, ok := fmtp["pt"]; ok {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 127 {
				return nil, fmt.Errorf("rtp: red pt %q: %w", v, rtc.ErrCorrupt)
			}
			pt = uint8(n)
		} else if v, ok := fmtp[""]; ok {
			f := strings.Split(v, "/")
			n, err := strconv.Atoi(strings.TrimSpace(f[0]))
			if err != nil || n < 0 || n > 127 {
				return nil, fmt.Errorf("rtp: red fmtp %q: %w", v, rtc.ErrCorrupt)
			}
			pt = uint8(n)
			dist = len(f) - 1
		} else {
			return nil, fmt.Errorf("rtp: red needs the primary payload type: %w", rtc.ErrCorrupt)
		}
		if v, ok := fmtp["distance"]; ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("rtp: red distance %q: %w", v, rtc.ErrCorrupt)
			}
			dist = n
		}
		return NewREDPayloader(pt, dist), nil
	}
	return nil, fmt.Errorf("%w: %q", errUnknownCodec, codec)
}

// NewDepacketizer returns the depacketizer of a codec. Limits come from
// rtc.Limits defaults; use NewDepacketizerLimits to override.
func NewDepacketizer(codec string, fmtp map[string]string) (Depacketizer, error) {
	return NewDepacketizerLimits(codec, fmtp, defaultLimits())
}

// NewDepacketizerLimits is NewDepacketizer with explicit limits.
func NewDepacketizerLimits(codec string, fmtp map[string]string, l Limits) (Depacketizer, error) {
	if l.MaxFrameBytes <= 0 {
		l = defaultLimits()
	}
	switch strings.ToLower(codec) {
	case CodecOpus, CodecPCMU, CodecPCMA, CodecG722, CodecCN, CodecTelephoneEvent:
		return passthroughDepacketizer{}, nil
	case CodecVP8:
		return &VP8Depacketizer{}, nil
	case CodecVP9:
		return &VP9Depacketizer{}, nil
	case CodecH264:
		return &H264Depacketizer{limits: l}, nil
	case CodecAV1:
		return &AV1Depacketizer{limits: l}, nil
	}
	return nil, fmt.Errorf("%w: %q", errUnknownCodec, codec)
}

// passthroughPayloader sends the frame as one payload (Opus RFC 7587, G.711,
// G.722, comfort noise, telephone-event). The marker bit is left to the
// sender (talkspurt start after DTX).
type passthroughPayloader struct{}

func (passthroughPayloader) Payload(f *Unit, mtu int, emit func([]byte, bool)) {
	if len(f.Data) == 0 {
		return
	}
	emit(f.Data, false)
}

// passthroughDepacketizer: each packet is a whole frame.
type passthroughDepacketizer struct{}

func (passthroughDepacketizer) Push(h *Header, payload []byte) (PacketInfo, error) {
	info := emptyInfo()
	if len(payload) == 0 {
		return info, errPayload
	}
	info.StartOfFrame, info.EndOfFrame, info.EndOfPicture, info.Key = true, true, true, true
	info.Payload = payload
	return info, nil
}

// splitSizes divides n bytes into the fewest payloads of at most max bytes
// with sizes differing by at most one (as libwebrtc does, so no packet is
// tiny). It calls fn with each size.
func splitSizes(n, max int, fn func(size int)) {
	if max <= 0 {
		max = 1
	}
	count := (n + max - 1) / max
	if count == 0 {
		return
	}
	base, extra := n/count, n%count
	for i := 0; i < count; i++ {
		s := base
		if i >= count-extra {
			s++
		}
		fn(s)
	}
}
