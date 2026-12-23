package rtcp

import (
	"encoding/binary"
	"time"
)

// RFC 8888 congestion control feedback (RTPFB FMT 11).

// CCFB bounds.
const (
	maxCCFBBlocks  = 64
	maxCCFBReports = 16384
	// CCFBATOUnit is the arrival time offset resolution (1/1024 s).
	CCFBATOUnit = time.Second / 1024
)

// CCFBReport is the metric of one packet.
type CCFBReport struct {
	Seq      uint16
	Received bool
	ECN      uint8
	// ATO is how long before the report timestamp the packet arrived
	// (0x1FFF on the wire: unknown/over-range, reported as -1).
	ATO time.Duration
}

// CCFBBlock is the report block of one SSRC.
type CCFBBlock struct {
	SSRC     uint32
	BeginSeq uint16
	Reports  []CCFBReport
}

// CCFB is an RFC 8888 feedback packet.
type CCFB struct {
	SenderSSRC uint32
	Blocks     []CCFBBlock
	// Timestamp is the report timestamp: the middle 32 bits of NTP time.
	Timestamp uint32
}

func parseCCFB(b []byte) (Packet, error) {
	if len(b) < 8 {
		return nil, errShort
	}
	p := &CCFB{SenderSSRC: binary.BigEndian.Uint32(b)}
	p.Timestamp = binary.BigEndian.Uint32(b[len(b)-4:])
	body := b[4 : len(b)-4]
	for len(body) > 0 {
		if len(p.Blocks) == maxCCFBBlocks {
			return nil, errMalform
		}
		if len(body) < 8 {
			return nil, errShort
		}
		blk := CCFBBlock{SSRC: binary.BigEndian.Uint32(body), BeginSeq: binary.BigEndian.Uint16(body[4:])}
		n := int(binary.BigEndian.Uint16(body[6:]))
		if n > maxCCFBReports {
			return nil, errMalform
		}
		body = body[8:]
		size := (2*n + 3) &^ 3
		if size > len(body) {
			return nil, errShort
		}
		blk.Reports = make([]CCFBReport, n)
		for i := 0; i < n; i++ {
			v := binary.BigEndian.Uint16(body[2*i:])
			r := CCFBReport{Seq: blk.BeginSeq + uint16(i), Received: v&0x8000 != 0, ECN: uint8(v>>13) & 3}
			ato := v & 0x1FFF
			if ato == 0x1FFF {
				r.ATO = -1
			} else {
				r.ATO = time.Duration(ato) * CCFBATOUnit
			}
			blk.Reports[i] = r
		}
		body = body[size:]
		p.Blocks = append(p.Blocks, blk)
	}
	return p, nil
}

// MarshalSize implements Sizer.
func (p *CCFB) MarshalSize() int {
	n := 4 + 4 + 4
	for _, b := range p.Blocks {
		n += 8 + (2*len(b.Reports)+3)&^3
	}
	return n
}

// MarshalTo implements Packet.
func (p *CCFB) MarshalTo(dst []byte) (int, error) {
	if len(p.Blocks) > maxCCFBBlocks {
		return 0, errField
	}
	for _, b := range p.Blocks {
		if len(b.Reports) > maxCCFBReports {
			return 0, errField
		}
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, FmtCCFB, TypeRTPFB, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SenderSSRC)
	o := 8
	for _, b := range p.Blocks {
		binary.BigEndian.PutUint32(dst[o:], b.SSRC)
		binary.BigEndian.PutUint16(dst[o+4:], b.BeginSeq)
		binary.BigEndian.PutUint16(dst[o+6:], uint16(len(b.Reports)))
		o += 8
		start := o
		for _, r := range b.Reports {
			var v uint16
			if r.Received {
				v = 0x8000 | uint16(r.ECN&3)<<13
				ato := uint16(0x1FFF)
				if r.ATO >= 0 {
					a := r.ATO / CCFBATOUnit
					if a < 0x1FFE {
						ato = uint16(a)
					} else {
						ato = 0x1FFE
					}
				}
				v |= ato
			}
			binary.BigEndian.PutUint16(dst[o:], v)
			o += 2
		}
		for o < start+(2*len(b.Reports)+3)&^3 {
			dst[o] = 0
			o++
		}
	}
	binary.BigEndian.PutUint32(dst[o:], p.Timestamp)
	return n, nil
}
