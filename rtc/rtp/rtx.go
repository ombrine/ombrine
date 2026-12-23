package rtp

import "encoding/binary"

// RTX (RFC 4588) in session-multiplexing mode: the retransmission stream has
// its own SSRC, payload type and sequence numbers; its payload is the
// original sequence number (OSN) followed by the original payload.

// AppendRTXPayload appends the RTX payload for an original packet's
// sequence number and payload.
func AppendRTXPayload(dst []byte, osn uint16, payload []byte) []byte {
	dst = binary.BigEndian.AppendUint16(dst, osn)
	return append(dst, payload...)
}

// ParseRTX returns the original sequence number and payload of an RTX
// payload. An empty original payload (2 bytes total) is padding-only
// probing traffic: err is nil and orig is empty.
func ParseRTX(payload []byte) (osn uint16, orig []byte, err error) {
	if len(payload) < 2 {
		return 0, nil, errPayload
	}
	return binary.BigEndian.Uint16(payload), payload[2:], nil
}

// RTXPacket builds a complete RTX packet from an original packet: header
// fields (marker, timestamp, CSRCs, extensions) are copied, the payload
// type, SSRC and sequence number replaced, and the repaired-rid extension
// (if ridID != 0 and rid != "") set in place of the rid one. dst is reused.
func RTXPacket(dst []byte, orig *Header, origPayload []byte, rtxPT uint8, rtxSSRC uint32, rtxSeq uint16, ridID, rridID uint8) ([]byte, error) {
	h := orig.Clone()
	h.PayloadType = rtxPT
	h.SSRC = rtxSSRC
	h.SequenceNumber = rtxSeq
	h.PaddingLen = 0
	if ridID != 0 && rridID != 0 {
		if v := h.GetExtension(ridID); v != nil {
			h.DelExtension(ridID)
			if err := h.SetExtension(rridID, v); err != nil {
				return dst[:0], err
			}
		}
	}
	n := h.MarshalSize()
	need := n + 2 + len(origPayload)
	if cap(dst) < need {
		dst = make([]byte, need)
	}
	dst = dst[:need]
	if _, err := h.MarshalTo(dst); err != nil {
		return dst[:0], err
	}
	binary.BigEndian.PutUint16(dst[n:], orig.SequenceNumber)
	copy(dst[n+2:], origPayload)
	return dst, nil
}

// TelephoneEvent is an RFC 4733 DTMF event payload.
type TelephoneEvent struct {
	Event    uint8
	End      bool
	Volume   uint8 // 0..63, -dBm0
	Duration uint16
}

// ParseTelephoneEvent reads a 4-byte event (further events in the same
// payload, which RFC 4733 allows for redundancy, are ignored).
func ParseTelephoneEvent(b []byte) (TelephoneEvent, bool) {
	if len(b) < 4 {
		return TelephoneEvent{}, false
	}
	return TelephoneEvent{Event: b[0], End: b[1]&0x80 != 0, Volume: b[1] & 0x3F, Duration: binary.BigEndian.Uint16(b[2:])}, true
}

// AppendTelephoneEvent writes the 4-byte payload.
func AppendTelephoneEvent(dst []byte, e TelephoneEvent) []byte {
	b1 := e.Volume & 0x3F
	if e.End {
		b1 |= 0x80
	}
	dst = append(dst, e.Event, b1)
	return binary.BigEndian.AppendUint16(dst, e.Duration)
}
