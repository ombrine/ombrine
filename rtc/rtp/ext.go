package rtp

import (
	"encoding/binary"
	"time"
)

// Header extension URIs (a=extmap) of the WebRTC set.
const (
	ExtMID                = "urn:ietf:params:rtp-hdrext:sdes:mid"
	ExtRID                = "urn:ietf:params:rtp-hdrext:sdes:rtp-stream-id"
	ExtRepairedRID        = "urn:ietf:params:rtp-hdrext:sdes:repaired-rtp-stream-id"
	ExtAbsSendTime        = "http://www.webrtc.org/experiments/rtp-hdrext/abs-send-time"
	ExtTransportCC        = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"
	ExtTransportCC02      = "http://www.webrtc.org/experiments/rtp-hdrext/transport-wide-cc-02"
	ExtAudioLevel         = "urn:ietf:params:rtp-hdrext:ssrc-audio-level"
	ExtTOffset            = "urn:ietf:params:rtp-hdrext:toffset"
	ExtVideoOrientation   = "urn:3gpp:video-orientation"
	ExtPlayoutDelay       = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"
	ExtAbsCaptureTime     = "http://www.webrtc.org/experiments/rtp-hdrext/abs-capture-time"
	ExtDependencyDesc     = "https://aomediacodec.github.io/av1-rtp-spec/#dependency-descriptor-rtp-header-extension"
	ExtVideoLayersAlloc   = "http://www.webrtc.org/experiments/rtp-hdrext/video-layers-allocation00"
	ExtVideoContentType   = "http://www.webrtc.org/experiments/rtp-hdrext/video-content-type"
	ExtVideoTiming        = "http://www.webrtc.org/experiments/rtp-hdrext/video-timing"
	ExtColorSpace         = "http://www.webrtc.org/experiments/rtp-hdrext/color-space"
	ExtCSRCAudioLevel     = "urn:ietf:params:rtp-hdrext:csrc-audio-level"
	ExtVideoFrameTracking = "http://www.webrtc.org/experiments/rtp-hdrext/video-frame-tracking-id"
)

// MaxSDESLen is the longest MID/RID value accepted (RFC 8852 allows 255 in
// the two-byte form; Chromium caps at 16, the one-byte maximum).
const MaxSDESLen = 255

// ValidRID reports whether b is a valid rid-id / MID token: 1 to 255
// characters from ALPHA / DIGIT / "-" / "_" (RFC 8851 section 10).
// MIDs from the remote description may contain other token characters, so
// ValidMID is looser.
func ValidRID(b []byte) bool {
	if len(b) == 0 || len(b) > MaxSDESLen {
		return false
	}
	for _, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ValidMID reports whether b is a valid MID: 1 to 255 bytes of RFC 4566
// token characters (printable ASCII except separators). A trailing NUL
// padding byte, which some senders add, is not accepted here: use
// TrimSDES first.
func ValidMID(b []byte) bool {
	if len(b) == 0 || len(b) > MaxSDESLen {
		return false
	}
	for _, c := range b {
		if c <= 0x20 || c >= 0x7F {
			return false
		}
		switch c {
		case '"', '(', ')', ',', '/', ':', ';', '<', '=', '>', '?', '@', '[', '\\', ']', '{', '}':
			return false
		}
	}
	return true
}

// TrimSDES strips trailing NUL bytes (RFC 8852 senders may pad).
func TrimSDES(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// AbsSendTime encodes t (time since an arbitrary epoch) as the 24-bit 6.18
// fixed-point seconds of the abs-send-time extension.
func AbsSendTime(t time.Duration) uint32 {
	us := uint64(t / time.Microsecond)
	return uint32((us<<18)/1000000) & 0xFFFFFF
}

// PutAbsSendTime writes the 3-byte extension value.
func PutAbsSendTime(dst []byte, v uint32) []byte {
	return append(dst, byte(v>>16), byte(v>>8), byte(v))
}

// ParseAbsSendTime reads the 24-bit value.
func ParseAbsSendTime(b []byte) (uint32, bool) {
	if len(b) != 3 {
		return 0, false
	}
	return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2]), true
}

// AbsSendTimeDuration converts a 6.18 value to a duration (mod 64 s).
func AbsSendTimeDuration(v uint32) time.Duration {
	return time.Duration(uint64(v&0xFFFFFF) * uint64(time.Second) >> 18)
}

// PutTransportSeq writes the transport-wide sequence number extension.
func PutTransportSeq(dst []byte, seq uint16) []byte {
	return binary.BigEndian.AppendUint16(dst, seq)
}

// ParseTransportSeq reads the transport-wide sequence number; the -02
// form may carry a 2-byte feedback request (returned as req, hasReq).
func ParseTransportSeq(b []byte) (seq uint16, req uint16, hasReq bool, ok bool) {
	switch len(b) {
	case 2:
		return binary.BigEndian.Uint16(b), 0, false, true
	case 4:
		return binary.BigEndian.Uint16(b), binary.BigEndian.Uint16(b[2:]), true, true
	}
	return 0, 0, false, false
}

// ParseAudioLevel reads ssrc-audio-level (RFC 6464): voice activity flag
// and the level in -dBov (0 loudest, 127 silence).
func ParseAudioLevel(b []byte) (voice bool, level uint8, ok bool) {
	if len(b) < 1 {
		return false, 0, false
	}
	return b[0]&0x80 != 0, b[0] & 0x7F, true
}

// PutAudioLevel writes ssrc-audio-level.
func PutAudioLevel(dst []byte, voice bool, level uint8) []byte {
	if level > 127 {
		level = 127
	}
	if voice {
		level |= 0x80
	}
	return append(dst, level)
}

// ParseTOffset reads the 24-bit signed transmission time offset (RFC 5450).
func ParseTOffset(b []byte) (int32, bool) {
	if len(b) != 3 {
		return 0, false
	}
	v := int32(b[0])<<16 | int32(b[1])<<8 | int32(b[2])
	if v&0x800000 != 0 {
		v -= 1 << 24
	}
	return v, true
}

// VideoOrientation is the 3GPP coordination of video orientation (CVO).
type VideoOrientation struct {
	BackCamera bool
	Flip       bool // horizontal flip
	Rotation   int  // degrees clockwise: 0, 90, 180, 270
}

// ParseVideoOrientation reads urn:3gpp:video-orientation.
func ParseVideoOrientation(b []byte) (VideoOrientation, bool) {
	if len(b) < 1 {
		return VideoOrientation{}, false
	}
	return VideoOrientation{BackCamera: b[0]&0x08 != 0, Flip: b[0]&0x04 != 0, Rotation: int(b[0]&3) * 90}, true
}

// PutVideoOrientation writes the CVO byte.
func PutVideoOrientation(dst []byte, v VideoOrientation) []byte {
	var c byte
	if v.BackCamera {
		c |= 0x08
	}
	if v.Flip {
		c |= 0x04
	}
	r := ((v.Rotation%360 + 360) % 360) / 90
	return append(dst, c|byte(r&3))
}

// ParsePlayoutDelay reads the playout-delay extension (12-bit min and max
// in 10 ms units).
func ParsePlayoutDelay(b []byte) (min, max time.Duration, ok bool) {
	if len(b) != 3 {
		return 0, 0, false
	}
	mn := int(b[0])<<4 | int(b[1])>>4
	mx := int(b[1]&0x0F)<<8 | int(b[2])
	if mn > mx {
		return 0, 0, false
	}
	return time.Duration(mn) * 10 * time.Millisecond, time.Duration(mx) * 10 * time.Millisecond, true
}

// PutPlayoutDelay writes the playout-delay extension (values clamped to
// 0..40.95 s).
func PutPlayoutDelay(dst []byte, min, max time.Duration) []byte {
	clamp := func(d time.Duration) int {
		v := int(d / (10 * time.Millisecond))
		if v < 0 {
			v = 0
		}
		if v > 0xFFF {
			v = 0xFFF
		}
		return v
	}
	mn, mx := clamp(min), clamp(max)
	return append(dst, byte(mn>>4), byte(mn<<4)|byte(mx>>8), byte(mx))
}

// AbsCaptureTime is the abs-capture-time extension: the NTP capture time
// and, optionally, the estimated offset of the capturer's clock (Q32.32
// signed seconds).
type AbsCaptureTime struct {
	NTP         uint64
	ClockOffset int64
	HasOffset   bool
}

// ParseAbsCaptureTime reads the 8- or 16-byte form.
func ParseAbsCaptureTime(b []byte) (AbsCaptureTime, bool) {
	switch len(b) {
	case 8:
		return AbsCaptureTime{NTP: binary.BigEndian.Uint64(b)}, true
	case 16:
		return AbsCaptureTime{NTP: binary.BigEndian.Uint64(b), ClockOffset: int64(binary.BigEndian.Uint64(b[8:])), HasOffset: true}, true
	}
	return AbsCaptureTime{}, false
}

// PutAbsCaptureTime writes the extension.
func PutAbsCaptureTime(dst []byte, v AbsCaptureTime) []byte {
	dst = binary.BigEndian.AppendUint64(dst, v.NTP)
	if v.HasOffset {
		dst = binary.BigEndian.AppendUint64(dst, uint64(v.ClockOffset))
	}
	return dst
}

// SeqUnwrapper extends 16-bit sequence numbers to int64, tolerating
// reordering of up to half the space. The zero value is ready.
type SeqUnwrapper struct {
	last  int64
	valid bool
}

// Unwrap returns the extended value of seq.
func (u *SeqUnwrapper) Unwrap(seq uint16) int64 {
	if !u.valid {
		u.valid = true
		u.last = int64(seq)
		return u.last
	}
	d := int64(int16(seq - uint16(u.last)))
	v := u.last + d
	if d > 0 {
		u.last = v
	}
	return v
}

// Peek returns the extended value of seq without updating the state.
func (u *SeqUnwrapper) Peek(seq uint16) int64 {
	if !u.valid {
		return int64(seq)
	}
	return u.last + int64(int16(seq-uint16(u.last)))
}

// TimestampUnwrapper extends 32-bit RTP timestamps to int64. The zero value
// is ready.
type TimestampUnwrapper struct {
	last  int64
	valid bool
}

// Unwrap returns the extended value of ts.
func (u *TimestampUnwrapper) Unwrap(ts uint32) int64 {
	if !u.valid {
		u.valid = true
		u.last = int64(ts)
		return u.last
	}
	d := int64(int32(ts - uint32(u.last)))
	v := u.last + d
	if d > 0 {
		u.last = v
	}
	return v
}
