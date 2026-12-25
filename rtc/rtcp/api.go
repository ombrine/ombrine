package rtcp

import (
	"encoding/binary"
	"errors"
	"fmt"

	"browser/rtc"
)

var (
	errShort    = fmt.Errorf("rtcp: packet too short: %w", rtc.ErrCorrupt)
	errVersion  = fmt.Errorf("rtcp: bad version: %w", rtc.ErrCorrupt)
	errLength   = fmt.Errorf("rtcp: bad length: %w", rtc.ErrCorrupt)
	errPadding  = fmt.Errorf("rtcp: bad padding: %w", rtc.ErrCorrupt)
	errTooMany  = fmt.Errorf("rtcp: too many packets in compound: %w", rtc.ErrTooLarge)
	errMalform  = fmt.Errorf("rtcp: malformed packet: %w", rtc.ErrCorrupt)
	errBufSmall = fmt.Errorf("rtcp: destination buffer too small: %w", rtc.ErrTooLarge)
	errField    = fmt.Errorf("rtcp: field out of range: %w", rtc.ErrTooLarge)
)

// Packet is one RTCP packet of a compound datagram.
type Packet interface {
	MarshalTo(dst []byte) (int, error)
}

// Sizer is implemented by every packet type of this package.
type Sizer interface {
	MarshalSize() int
}

// MaxCompoundPackets bounds Unmarshal (rtc.Limits.MaxRTCPCompoundPackets).
const MaxCompoundPackets = 64

// Packet types.
const (
	TypeSR    = 200
	TypeRR    = 201
	TypeSDES  = 202
	TypeBYE   = 203
	TypeAPP   = 204
	TypeRTPFB = 205
	TypePSFB  = 206
	TypeXR    = 207
)

// Feedback message types (FMT).
const (
	FmtNACK        = 1  // RTPFB
	FmtTMMBR       = 3  // RTPFB
	FmtTMMBN       = 4  // RTPFB
	FmtCCFB        = 11 // RTPFB, RFC 8888
	FmtTransportCC = 15 // RTPFB
	FmtPLI         = 1  // PSFB
	FmtSLI         = 2  // PSFB
	FmtFIR         = 4  // PSFB
	FmtAFB         = 15 // PSFB (REMB)
)

// IsRTCP reports whether a demultiplexed RTP/RTCP datagram is RTCP
// (RFC 5761: payload types 64-95 in the second byte are RTCP).
func IsRTCP(b []byte) bool {
	return len(b) >= 4 && b[0]>>6 == 2 && b[1] >= 192 && b[1] <= 223
}

// Unmarshal parses a compound (or reduced-size, RFC 5506) packet and calls
// emit per packet in order. Unknown packet types and feedback formats are
// skipped. A structural error (bad version, length or padding, more than
// MaxCompoundPackets) stops parsing; a malformed body of a known type is
// skipped and reported in the returned error after the rest was parsed.
func Unmarshal(compound []byte, emit func(Packet)) error {
	return UnmarshalLimit(compound, MaxCompoundPackets, emit)
}

// UnmarshalLimit is Unmarshal with an explicit packet-count cap.
func UnmarshalLimit(compound []byte, max int, emit func(Packet)) error {
	if len(compound) < 4 {
		return errShort
	}
	var bodyErr error
	n := 0
	// One budget of transport-cc statuses for the whole compound packet:
	// 64 run-length "all lost" feedbacks of MaxTCCPackets statuses each
	// would expand ~2 KiB of input into a million entries.
	tccBudget := MaxTCCPackets
	for len(compound) > 0 {
		if n == max {
			return errTooMany
		}
		n++
		if len(compound) < 4 {
			return errShort
		}
		if compound[0]>>6 != 2 {
			return errVersion
		}
		size := (int(binary.BigEndian.Uint16(compound[2:])) + 1) * 4
		if size > len(compound) {
			return errLength
		}
		pkt := compound[:size]
		compound = compound[size:]
		body := pkt[4:]
		if pkt[0]&0x20 != 0 {
			pad := int(pkt[size-1])
			if pad == 0 || pad > len(body) {
				return errPadding
			}
			body = body[:len(body)-pad]
		}
		count := int(pkt[0] & 0x1F)
		p, err := parseOne(pkt[1], count, body, &tccBudget)
		if err != nil {
			if bodyErr == nil {
				bodyErr = err
			}
			continue
		}
		if p != nil {
			emit(p)
		}
	}
	return bodyErr
}

func parseOne(pt byte, count int, body []byte, tccBudget *int) (Packet, error) {
	switch pt {
	case TypeSR:
		return parseSR(count, body)
	case TypeRR:
		return parseRR(count, body)
	case TypeSDES:
		return parseSDES(count, body)
	case TypeBYE:
		return parseBye(count, body)
	case TypeXR:
		return parseXR(body)
	case TypeRTPFB:
		switch count {
		case FmtNACK:
			return parseNack(body)
		case FmtTransportCC:
			p, err := parseTransportCCLimit(body, *tccBudget)
			if err == nil {
				*tccBudget -= len(p.(*TransportCC).Received)
			} else if *tccBudget > 0 {
				// Charge failed TWCC sub-packets so repeated malformed packets
				// in a compound datagram cannot bypass the status budget.
				*tccBudget = max(0, *tccBudget-256)
			}
			return p, err
		case FmtCCFB:
			return parseCCFB(body)
		}
	case TypePSFB:
		switch count {
		case FmtPLI:
			return parsePLI(body)
		case FmtFIR:
			return parseFIR(body)
		case FmtAFB:
			if len(body) >= 12 && string(body[8:12]) == "REMB" {
				return parseREMB(body)
			}
		}
	}
	return nil, nil
}

// header writes the common header for a packet of total size bytes.
func header(dst []byte, count int, pt byte, size int, padding bool) {
	b := byte(2<<6) | byte(count&0x1F)
	if padding {
		b |= 0x20
	}
	dst[0] = b
	dst[1] = pt
	binary.BigEndian.PutUint16(dst[2:], uint16(size/4-1))
}

// Marshal appends the packets as one compound datagram to dst.
func Marshal(dst []byte, pkts ...Packet) ([]byte, error) {
	for _, p := range pkts {
		s, ok := p.(Sizer)
		if !ok {
			return dst, fmt.Errorf("rtcp: packet type %T has no size: %w", p, rtc.ErrUnsupported)
		}
		l := len(dst)
		need := s.MarshalSize()
		if cap(dst)-l < need {
			nd := make([]byte, l, 2*(l+need))
			copy(nd, dst)
			dst = nd
		}
		dst = dst[:l+need]
		n, err := p.MarshalTo(dst[l:])
		if err != nil {
			return dst[:l], err
		}
		dst = dst[:l+n]
	}
	return dst, nil
}

// ReceptionReport is one report block of SR/RR.
type ReceptionReport struct {
	SSRC                     uint32
	FractionLost             uint8
	TotalLost                int32 // 24-bit signed on the wire
	HighestSeq               uint32
	Jitter                   uint32
	LastSR, DelaySinceLastSR uint32
}

const reportSize = 24

func parseReports(b []byte, n int) ([]ReceptionReport, error) {
	if len(b) < n*reportSize {
		return nil, errShort
	}
	if n == 0 {
		return nil, nil
	}
	r := make([]ReceptionReport, n)
	for i := range r {
		o := b[i*reportSize:]
		lost := int32(o[5])<<16 | int32(o[6])<<8 | int32(o[7])
		if lost&0x800000 != 0 {
			lost -= 1 << 24
		}
		r[i] = ReceptionReport{
			SSRC:             binary.BigEndian.Uint32(o),
			FractionLost:     o[4],
			TotalLost:        lost,
			HighestSeq:       binary.BigEndian.Uint32(o[8:]),
			Jitter:           binary.BigEndian.Uint32(o[12:]),
			LastSR:           binary.BigEndian.Uint32(o[16:]),
			DelaySinceLastSR: binary.BigEndian.Uint32(o[20:]),
		}
	}
	return r, nil
}

func putReports(dst []byte, r []ReceptionReport) {
	for i, x := range r {
		o := dst[i*reportSize:]
		binary.BigEndian.PutUint32(o, x.SSRC)
		o[4] = x.FractionLost
		lost := x.TotalLost
		if lost > 0x7FFFFF {
			lost = 0x7FFFFF
		}
		if lost < -0x800000 {
			lost = -0x800000
		}
		u := uint32(lost) & 0xFFFFFF
		o[5], o[6], o[7] = byte(u>>16), byte(u>>8), byte(u)
		binary.BigEndian.PutUint32(o[8:], x.HighestSeq)
		binary.BigEndian.PutUint32(o[12:], x.Jitter)
		binary.BigEndian.PutUint32(o[16:], x.LastSR)
		binary.BigEndian.PutUint32(o[20:], x.DelaySinceLastSR)
	}
}

// SenderReport (PT 200).
type SenderReport struct {
	SSRC        uint32
	NTPTime     uint64
	RTPTime     uint32
	PacketCount uint32
	OctetCount  uint32
	Reports     []ReceptionReport
}

func parseSR(count int, b []byte) (Packet, error) {
	if len(b) < 24 {
		return nil, errShort
	}
	p := &SenderReport{
		SSRC:        binary.BigEndian.Uint32(b),
		NTPTime:     binary.BigEndian.Uint64(b[4:]),
		RTPTime:     binary.BigEndian.Uint32(b[12:]),
		PacketCount: binary.BigEndian.Uint32(b[16:]),
		OctetCount:  binary.BigEndian.Uint32(b[20:]),
	}
	var err error
	p.Reports, err = parseReports(b[24:], count)
	return p, err
}

// MarshalSize implements Sizer.
func (p *SenderReport) MarshalSize() int { return 4 + 24 + reportSize*len(p.Reports) }

// MarshalTo implements Packet.
func (p *SenderReport) MarshalTo(dst []byte) (int, error) {
	if len(p.Reports) > 31 {
		return 0, errField
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, len(p.Reports), TypeSR, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SSRC)
	binary.BigEndian.PutUint64(dst[8:], p.NTPTime)
	binary.BigEndian.PutUint32(dst[16:], p.RTPTime)
	binary.BigEndian.PutUint32(dst[20:], p.PacketCount)
	binary.BigEndian.PutUint32(dst[24:], p.OctetCount)
	putReports(dst[28:], p.Reports)
	return n, nil
}

// ReceiverReport (PT 201).
type ReceiverReport struct {
	SSRC    uint32
	Reports []ReceptionReport
}

func parseRR(count int, b []byte) (Packet, error) {
	if len(b) < 4 {
		return nil, errShort
	}
	p := &ReceiverReport{SSRC: binary.BigEndian.Uint32(b)}
	var err error
	p.Reports, err = parseReports(b[4:], count)
	return p, err
}

// MarshalSize implements Sizer.
func (p *ReceiverReport) MarshalSize() int { return 8 + reportSize*len(p.Reports) }

// MarshalTo implements Packet.
func (p *ReceiverReport) MarshalTo(dst []byte) (int, error) {
	if len(p.Reports) > 31 {
		return 0, errField
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, len(p.Reports), TypeRR, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SSRC)
	putReports(dst[8:], p.Reports)
	return n, nil
}

// IsCorrupt reports whether err is a malformed-input error of this package.
func IsCorrupt(err error) bool { return errors.Is(err, rtc.ErrCorrupt) }
