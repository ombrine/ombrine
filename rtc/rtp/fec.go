package rtp

import "encoding/binary"

// ULPFEC receive (RFC 5109, level 0 only, as libwebrtc sends it): XOR
// parity over up to 48 media packets. A FEC packet whose protected set
// misses exactly one packet recovers it.

const (
	ulpfecHeaderSize = 10
	fecMediaSlots    = 512 // media packets remembered for recovery (power of two)
	fecMaxPending    = 64  // FEC packets waiting for their protected set
	fecMaxProtected  = 48
	fecMaxPacket     = 1500 + HeaderSize
)

// ULPFECHeader is the parsed FEC and level-0 header.
type ULPFECHeader struct {
	PRecovery      byte // P, X, CC bits of the first byte (low 6 bits)
	MPTRecovery    byte
	SNBase         uint16
	TSRecovery     uint32
	LengthRecovery uint16
	ProtLength     uint16
	Mask           uint64 // bit 47-i (or 15-i without L) = protects SNBase+i; normalised to 48 bits
	Body           []byte // level-0 payload (aliases the packet)
}

// ParseULPFEC parses a ULPFEC payload.
func ParseULPFEC(b []byte) (ULPFECHeader, error) {
	var f ULPFECHeader
	if len(b) < ulpfecHeaderSize+4 {
		return f, errPayload
	}
	if b[0]&0x80 != 0 { // E: extension flag, reserved
		return f, errPayload
	}
	long := b[0]&0x40 != 0
	f.PRecovery = b[0] & 0x3F
	f.MPTRecovery = b[1]
	f.SNBase = binary.BigEndian.Uint16(b[2:])
	f.TSRecovery = binary.BigEndian.Uint32(b[4:])
	f.LengthRecovery = binary.BigEndian.Uint16(b[8:])
	f.ProtLength = binary.BigEndian.Uint16(b[10:])
	off := 12
	if long {
		if len(b) < off+6 {
			return f, errPayload
		}
		f.Mask = uint64(binary.BigEndian.Uint16(b[off:]))<<32 | uint64(binary.BigEndian.Uint32(b[off+2:]))
		off += 6
	} else {
		if len(b) < off+2 {
			return f, errPayload
		}
		f.Mask = uint64(binary.BigEndian.Uint16(b[off:])) << 32
		off += 2
	}
	if f.Mask == 0 {
		return f, errPayload
	}
	f.Body = b[off:]
	if int(f.ProtLength) > len(f.Body) {
		return f, errPayload
	}
	return f, nil
}

// Protects reports whether the header covers sequence number seq.
func (f *ULPFECHeader) Protects(seq uint16) bool {
	i := seq - f.SNBase
	return i < fecMaxProtected && f.Mask&(1<<(47-uint(i))) != 0
}

type fecSlot struct {
	seq   int64
	valid bool
	pkt   []byte
}

type fecPending struct {
	hdr  ULPFECHeader
	base int64
	body []byte // owned copy
}

// FECReceiver recovers lost media packets of one SSRC from ULPFEC packets.
// Not goroutine-safe (transport loop).
type FECReceiver struct {
	SSRC    uint32
	unwrap  SeqUnwrapper
	media   [fecMediaSlots]fecSlot
	pending []fecPending
	scratch []byte
	// Recovered counts packets rebuilt.
	Recovered uint64
}

// AddMedia records a received media packet (full RTP bytes; copied).
// Recovered packets are passed to emit (valid during the call).
func (r *FECReceiver) AddMedia(pkt []byte, emit func(pkt []byte)) {
	var h Header
	if len(pkt) > fecMaxPacket || h.Unmarshal(pkt) != nil {
		return
	}
	r.store(r.unwrap.Unwrap(h.SequenceNumber), pkt)
	r.try(emit)
}

// AddFEC adds a ULPFEC payload (from RED or a dedicated payload type) and
// tries recovery.
func (r *FECReceiver) AddFEC(payload []byte, emit func(pkt []byte)) error {
	f, err := ParseULPFEC(payload)
	if err != nil {
		return err
	}
	base := r.unwrap.Peek(f.SNBase)
	if len(r.pending) == fecMaxPending {
		copy(r.pending, r.pending[1:])
		r.pending = r.pending[:len(r.pending)-1]
	}
	body := append([]byte(nil), f.Body[:f.ProtLength]...)
	f.Body = body
	r.pending = append(r.pending, fecPending{hdr: f, base: base, body: body})
	r.try(emit)
	return nil
}

func (r *FECReceiver) store(seq int64, pkt []byte) {
	s := &r.media[seq&(fecMediaSlots-1)]
	if s.valid && s.seq == seq {
		return
	}
	s.seq, s.valid = seq, true
	s.pkt = append(s.pkt[:0], pkt...)
}

func (r *FECReceiver) has(seq int64) []byte {
	s := &r.media[seq&(fecMediaSlots-1)]
	if s.valid && s.seq == seq {
		return s.pkt
	}
	return nil
}

func (r *FECReceiver) try(emit func([]byte)) {
	for progress := true; progress; {
		progress = false
		keep := r.pending[:0]
		for _, p := range r.pending {
			missing, count, stale := int64(0), 0, false
			for i := 0; i < fecMaxProtected; i++ {
				if p.hdr.Mask&(1<<(47-uint(i))) == 0 {
					continue
				}
				seq := p.base + int64(i)
				if r.has(seq) == nil {
					// Too old to ever arrive: the slot was reused.
					if s := &r.media[seq&(fecMediaSlots-1)]; s.valid && s.seq > seq {
						stale = true
					}
					missing = seq
					count++
				}
			}
			switch {
			case count == 0 || stale || count > 1 && r.unwrap.last-p.base > fecMediaSlots/2:
				// Done, or hopeless: drop.
			case count == 1:
				if pkt := r.recover(&p, missing); pkt != nil {
					r.store(missing, pkt)
					r.Recovered++
					if emit != nil {
						emit(pkt)
					}
					progress = true
				}
			default:
				keep = append(keep, p)
			}
		}
		r.pending = keep
	}
}

func (r *FECReceiver) recover(p *fecPending, missing int64) []byte {
	var b0, b1 byte = p.hdr.PRecovery, p.hdr.MPTRecovery
	ts := p.hdr.TSRecovery
	length := p.hdr.LengthRecovery
	body := append(r.scratch[:0], p.body...)
	for i := 0; i < fecMaxProtected; i++ {
		if p.hdr.Mask&(1<<(47-uint(i))) == 0 {
			continue
		}
		seq := p.base + int64(i)
		if seq == missing {
			continue
		}
		pkt := r.has(seq)
		if len(pkt) < HeaderSize {
			return nil
		}
		b0 ^= pkt[0]
		b1 ^= pkt[1]
		ts ^= binary.BigEndian.Uint32(pkt[4:])
		length ^= uint16(len(pkt) - HeaderSize)
		rest := pkt[HeaderSize:]
		if len(rest) > len(body) {
			rest = rest[:len(body)]
		}
		for j := range rest {
			body[j] ^= rest[j]
		}
	}
	r.scratch = body
	if int(length) > len(body) || int(length)+HeaderSize > fecMaxPacket {
		return nil
	}
	out := make([]byte, HeaderSize+int(length))
	out[0] = 0x80 | b0&0x3F
	out[1] = b1
	binary.BigEndian.PutUint16(out[2:], uint16(missing))
	binary.BigEndian.PutUint32(out[4:], ts)
	binary.BigEndian.PutUint32(out[8:], r.SSRC)
	copy(out[HeaderSize:], body[:length])
	var h Header
	if h.Unmarshal(out) != nil {
		return nil
	}
	return out
}

// ULPFECEncode builds a ULPFEC payload protecting packets (full RTP
// bytes, consecutive or not, at most 48 sequence numbers from the first).
// It is used by tests and by a sender that negotiates ulpfec.
func ULPFECEncode(packets [][]byte) ([]byte, error) {
	if len(packets) == 0 {
		return nil, errPayload
	}
	var hs []Header
	for _, p := range packets {
		var h Header
		if err := h.Unmarshal(p); err != nil {
			return nil, err
		}
		hs = append(hs, h)
	}
	base := hs[0].SequenceNumber
	long := false
	maxLen := 0
	var mask uint64
	var b0, b1 byte
	var ts uint32
	var length uint16
	for i, p := range packets {
		d := hs[i].SequenceNumber - base
		if d >= fecMaxProtected {
			return nil, errTooMany
		}
		if d >= 16 {
			long = true
		}
		mask |= 1 << (47 - uint(d))
		b0 ^= p[0]
		b1 ^= p[1]
		ts ^= binary.BigEndian.Uint32(p[4:])
		length ^= uint16(len(p) - HeaderSize)
		if len(p)-HeaderSize > maxLen {
			maxLen = len(p) - HeaderSize
		}
	}
	out := make([]byte, 0, 18+maxLen)
	f0 := b0 & 0x3F
	if long {
		f0 |= 0x40
	}
	out = append(out, f0, b1)
	out = binary.BigEndian.AppendUint16(out, base)
	out = binary.BigEndian.AppendUint32(out, ts)
	out = binary.BigEndian.AppendUint16(out, length)
	out = binary.BigEndian.AppendUint16(out, uint16(maxLen))
	if long {
		out = binary.BigEndian.AppendUint16(out, uint16(mask>>32))
		out = binary.BigEndian.AppendUint32(out, uint32(mask))
	} else {
		out = binary.BigEndian.AppendUint16(out, uint16(mask>>32))
	}
	body := make([]byte, maxLen)
	for _, p := range packets {
		for j, c := range p[HeaderSize:] {
			body[j] ^= c
		}
	}
	return append(out, body...), nil
}
