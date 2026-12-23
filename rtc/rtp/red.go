package rtp

import "encoding/binary"

// MaxREDBlocks bounds the blocks of one RED payload (RFC 2198). Chromium
// sends at most 2 redundant blocks; anything above this cap is malformed.
const MaxREDBlocks = 16

// REDBlock is one block of a RED payload.
type REDBlock struct {
	PT       uint8
	TSOffset uint32 // primary timestamp minus this block's (0 for the primary)
	Data     []byte // aliases the payload
	Primary  bool
}

// ParseRED splits a RED payload (RFC 2198) and calls fn for each block,
// redundant ones first (oldest first, as sent) and the primary last. It
// does not allocate.
func ParseRED(payload []byte, fn func(b REDBlock)) error {
	var hdrs [MaxREDBlocks]REDBlock
	var lens [MaxREDBlocks]int
	n := 0
	off := 0
	for {
		if off >= len(payload) {
			return errPayload
		}
		if payload[off]&0x80 == 0 { // last header: the primary
			hdrs[n] = REDBlock{PT: payload[off] & 0x7F, Primary: true}
			n++
			off++
			break
		}
		if n == MaxREDBlocks-1 || off+4 > len(payload) {
			return errPayload
		}
		v := binary.BigEndian.Uint32(payload[off:])
		hdrs[n] = REDBlock{PT: uint8(v>>24) & 0x7F, TSOffset: (v >> 10) & 0x3FFF}
		lens[n] = int(v & 0x3FF)
		n++
		off += 4
	}
	for i := 0; i < n-1; i++ {
		l := lens[i]
		if off+l > len(payload) {
			return errPayload
		}
		hdrs[i].Data = payload[off : off+l : off+l]
		off += l
	}
	hdrs[n-1].Data = payload[off:]
	for i := 0; i < n; i++ {
		fn(hdrs[i])
	}
	return nil
}

// REDPayloader wraps each frame in RED with up to Distance previous frames
// as redundancy (audio RED, RFC 2198 as used for Opus by Chromium).
type REDPayloader struct {
	PT       uint8 // payload type of the primary encoding
	Distance int   // redundant blocks (0..MaxREDBlocks-1)
	hist     []redHist
	buf      []byte
}

type redHist struct {
	ts   uint32
	data []byte
}

// NewREDPayloader returns a RED payloader for primary payload type pt.
func NewREDPayloader(pt uint8, distance int) *REDPayloader {
	if distance < 0 {
		distance = 0
	}
	if distance > MaxREDBlocks-1 {
		distance = MaxREDBlocks - 1
	}
	return &REDPayloader{PT: pt & 0x7F, Distance: distance}
}

// Payload implements Payloader. f.Timestamp must be set.
func (p *REDPayloader) Payload(f *Unit, mtu int, emit func([]byte, bool)) {
	if len(f.Data) == 0 {
		return
	}
	// Choose the redundant blocks that fit (newest kept first when the MTU
	// is tight), each within the 14-bit offset and 10-bit length.
	use := 0
	size := 1 + len(f.Data)
	for i := len(p.hist) - 1; i >= 0; i-- {
		h := p.hist[i]
		off := f.Timestamp - h.ts
		if off == 0 || off > 0x3FFF || len(h.data) > 0x3FF || size+4+len(h.data) > mtu {
			break
		}
		size += 4 + len(h.data)
		use++
	}
	p.buf = p.buf[:0]
	start := len(p.hist) - use
	for _, h := range p.hist[start:] {
		v := uint32(0x80|p.PT)<<24 | (f.Timestamp-h.ts)<<10 | uint32(len(h.data))
		p.buf = binary.BigEndian.AppendUint32(p.buf, v)
	}
	p.buf = append(p.buf, p.PT)
	for _, h := range p.hist[start:] {
		p.buf = append(p.buf, h.data...)
	}
	p.buf = append(p.buf, f.Data...)
	emit(p.buf, false)
	if p.Distance == 0 {
		return
	}
	// Remember this frame (copied; the caller reuses f.Data).
	var slot []byte
	if len(p.hist) == p.Distance {
		slot = p.hist[0].data[:0]
		copy(p.hist, p.hist[1:])
		p.hist = p.hist[:len(p.hist)-1]
	}
	p.hist = append(p.hist, redHist{ts: f.Timestamp, data: append(slot, f.Data...)})
}
