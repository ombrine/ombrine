package rtcp

import (
	"encoding/binary"
	"time"
)

// Transport-wide congestion control feedback
// (draft-holmer-rmcat-transport-wide-cc-extensions-01, RTPFB FMT 15).

// TransportCC constants.
const (
	// TCCDeltaTick is the resolution of receive deltas.
	TCCDeltaTick = 250 * time.Microsecond
	// TCCRefTick is the resolution of the reference time.
	TCCRefTick = 64 * time.Millisecond
	// MaxTCCPackets bounds the packet statuses of one feedback (libwebrtc
	// never reports more than 0x7FFF; senders send far fewer).
	MaxTCCPackets = 1 << 14
)

const (
	tccNotReceived = 0
	tccSmallDelta  = 1
	tccLargeDelta  = 2
)

// TransportCC is transport-wide congestion control feedback (RTPFB FMT 15).
type TransportCC struct {
	SenderSSRC, MediaSSRC uint32
	BaseSeq               uint16
	FeedbackCount         uint8
	ReferenceTime         time.Duration // multiples of 64 ms (24-bit field: wraps every 2^24 * 64 ms)
	// Received lists, for each sequence number from BaseSeq on, whether it
	// arrived and its arrival delta relative to the previous one.
	Received []TransportCCPacket
}

// TransportCCPacket is one sequence number's status.
type TransportCCPacket struct {
	Seq      uint16
	Received bool
	Delta    time.Duration // 250 us resolution; relative to the previous received packet (the first: to ReferenceTime)
}

// RefTicks returns the 24-bit reference time field.
func (p *TransportCC) RefTicks() uint32 { return uint32(p.ReferenceTime/TCCRefTick) & 0xFFFFFF }

func parseTransportCC(b []byte) (Packet, error) { return parseTransportCCLimit(b, MaxTCCPackets) }

// parseTransportCCLimit parses one feedback of at most limit statuses
// (the compound packet's remaining budget).
func parseTransportCCLimit(b []byte, limit int) (Packet, error) {
	// Need the 16-byte header plus at least one 2-byte status chunk.
	if len(b) < 18 {
		return nil, errShort
	}
	p := &TransportCC{
		SenderSSRC:    binary.BigEndian.Uint32(b),
		MediaSSRC:     binary.BigEndian.Uint32(b[4:]),
		BaseSeq:       binary.BigEndian.Uint16(b[8:]),
		FeedbackCount: b[15],
	}
	count := int(binary.BigEndian.Uint16(b[10:]))
	ref := uint32(b[12])<<16 | uint32(b[13])<<8 | uint32(b[14])
	p.ReferenceTime = time.Duration(ref) * TCCRefTick
	if count == 0 {
		return nil, errMalform
	}
	if count > MaxTCCPackets || count > limit {
		return nil, errMalform
	}
	o := 16
	seq := p.BaseSeq
	// Grow statuses lazily and defer allocating p.Received until chunks and
	// required receive-delta bytes are validated against len(b).
	statuses := make([]uint8, 0, min(count, 64))
	needDelta := 0
	for len(statuses) < count {
		if o+2 > len(b) {
			return nil, errShort
		}
		c := binary.BigEndian.Uint16(b[o:])
		o += 2
		rem := count - len(statuses)
		if c&0x8000 == 0 { // run length
			sym := uint8(c >> 13 & 3)
			run := int(c & 0x1FFF)
			if sym == 3 {
				return nil, errMalform
			}
			if run == 0 {
				return nil, errMalform
			}
			if run > rem {
				run = rem
			}
			if sym == tccSmallDelta {
				needDelta += run
			} else if sym == tccLargeDelta {
				needDelta += 2 * run
			}
			if o+needDelta > len(b) {
				return nil, errShort
			}
			for i := 0; i < run; i++ {
				statuses = append(statuses, sym)
			}
		} else if c&0x4000 == 0 { // 14 one-bit symbols
			for i := 0; i < 14 && len(statuses) < count; i++ {
				s := uint8(c >> (13 - uint(i)) & 1)
				if s == tccSmallDelta {
					needDelta++
				}
				statuses = append(statuses, s)
			}
			if o+needDelta > len(b) {
				return nil, errShort
			}
		} else { // 7 two-bit symbols
			for i := 0; i < 7 && len(statuses) < count; i++ {
				s := uint8(c >> (12 - 2*uint(i)) & 3)
				if s == 3 {
					return nil, errMalform
				}
				if s == tccSmallDelta {
					needDelta++
				} else if s == tccLargeDelta {
					needDelta += 2
				}
				statuses = append(statuses, s)
			}
			if o+needDelta > len(b) {
				return nil, errShort
			}
		}
	}
	p.Received = make([]TransportCCPacket, 0, count)
	for _, s := range statuses {
		pk := TransportCCPacket{Seq: seq}
		seq++
		switch s {
		case tccSmallDelta:
			if o+1 > len(b) {
				return nil, errShort
			}
			pk.Received = true
			pk.Delta = time.Duration(b[o]) * TCCDeltaTick
			o++
		case tccLargeDelta:
			if o+2 > len(b) {
				return nil, errShort
			}
			pk.Received = true
			pk.Delta = time.Duration(int16(binary.BigEndian.Uint16(b[o:]))) * TCCDeltaTick
			o += 2
		}
		p.Received = append(p.Received, pk)
	}
	return p, nil
}

// deltaTicks returns the delta of a received packet in 250 us ticks.
func deltaTicks(d time.Duration) int64 {
	if d >= 0 {
		return int64((d + TCCDeltaTick/2) / TCCDeltaTick)
	}
	return -int64((-d + TCCDeltaTick/2) / TCCDeltaTick)
}

func (p *TransportCC) symbol(i int) uint8 {
	r := p.Received[i]
	if !r.Received {
		return tccNotReceived
	}
	t := deltaTicks(r.Delta)
	if t >= 0 && t <= 255 {
		return tccSmallDelta
	}
	return tccLargeDelta
}

// chunks calls fn for each 16-bit status chunk. The encoding follows
// libwebrtc's (TransportFeedback::LastChunk), so feedback we send is
// byte-identical to Chromium's for the same statuses: symbols accumulate
// while they fit a run-length (all equal), a one-bit vector (14, no large
// delta) or a two-bit vector (7); when the next one does not fit, the
// pending ones are emitted as a run, a full one-bit vector, or a two-bit
// vector of the first 7 (the rest carried over).
func (p *TransportCC) chunks(fn func(c uint16)) {
	var last tccLastChunk
	for i := range p.Received {
		s := p.symbol(i)
		if !last.canAdd(s) {
			fn(last.emit())
		}
		last.add(s)
	}
	if last.size > 0 {
		fn(last.encodeLast())
	}
}

const (
	tccMaxRun    = 0x1FFF
	tccMaxOneBit = 14
	tccMaxTwoBit = 7
)

type tccLastChunk struct {
	sym      [tccMaxOneBit]uint8
	size     int
	allSame  bool
	hasLarge bool
}

func (c *tccLastChunk) canAdd(s uint8) bool {
	switch {
	case c.size < tccMaxTwoBit:
		return true
	case c.size < tccMaxOneBit && !c.hasLarge && s != tccLargeDelta:
		return true
	case c.size < tccMaxRun && c.allSame && c.sym[0] == s:
		return true
	}
	return false
}

func (c *tccLastChunk) add(s uint8) {
	if c.size == 0 {
		c.allSame, c.hasLarge = true, false
	}
	if c.size < tccMaxOneBit {
		c.sym[c.size] = s
	}
	c.size++
	c.allSame = c.allSame && s == c.sym[0]
	c.hasLarge = c.hasLarge || s == tccLargeDelta
}

func (c *tccLastChunk) runLength() uint16 { return uint16(c.sym[0])<<13 | uint16(c.size) }

func (c *tccLastChunk) oneBit() uint16 {
	v := uint16(0x8000)
	for i := 0; i < c.size && i < tccMaxOneBit; i++ {
		v |= uint16(c.sym[i]) << (tccMaxOneBit - 1 - i)
	}
	return v
}

func (c *tccLastChunk) twoBit(n int) uint16 {
	v := uint16(0xC000)
	for i := 0; i < n; i++ {
		v |= uint16(c.sym[i]) << (2 * (tccMaxTwoBit - 1 - i))
	}
	return v
}

func (c *tccLastChunk) emit() uint16 {
	if c.allSame {
		v := c.runLength()
		c.size = 0
		return v
	}
	if c.size == tccMaxOneBit {
		v := c.oneBit()
		c.size = 0
		return v
	}
	v := c.twoBit(tccMaxTwoBit)
	c.size -= tccMaxTwoBit
	c.allSame, c.hasLarge = true, false
	for i := 0; i < c.size; i++ {
		s := c.sym[tccMaxTwoBit+i]
		c.sym[i] = s
		c.allSame = c.allSame && s == c.sym[0]
		c.hasLarge = c.hasLarge || s == tccLargeDelta
	}
	return v
}

func (c *tccLastChunk) encodeLast() uint16 {
	switch {
	case c.allSame:
		return c.runLength()
	case c.size <= tccMaxTwoBit:
		return c.twoBit(c.size)
	}
	return c.oneBit()
}

func (p *TransportCC) bodySize() int {
	n := 20 // header + sender + media + base/count + ref/fbcount
	p.chunks(func(uint16) { n += 2 })
	for i := range p.Received {
		switch p.symbol(i) {
		case tccSmallDelta:
			n++
		case tccLargeDelta:
			n += 2
		}
	}
	return n
}

// MarshalSize implements Sizer.
func (p *TransportCC) MarshalSize() int { return (p.bodySize() + 3) &^ 3 }

// MarshalTo implements Packet. Every Received entry must have consecutive
// Seq from BaseSeq; deltas must fit in a signed 16-bit count of 250 us.
func (p *TransportCC) MarshalTo(dst []byte) (int, error) {
	if len(p.Received) == 0 || len(p.Received) > MaxTCCPackets {
		return 0, errField
	}
	for i, r := range p.Received {
		if r.Seq != p.BaseSeq+uint16(i) {
			return 0, errField
		}
		if r.Received {
			t := deltaTicks(r.Delta)
			if t < -32768 || t > 32767 {
				return 0, errField
			}
		}
	}
	body := p.bodySize()
	n := (body + 3) &^ 3
	if len(dst) < n {
		return 0, errBufSmall
	}
	pad := n - body
	header(dst, FmtTransportCC, TypeRTPFB, n, pad > 0)
	binary.BigEndian.PutUint32(dst[4:], p.SenderSSRC)
	binary.BigEndian.PutUint32(dst[8:], p.MediaSSRC)
	binary.BigEndian.PutUint16(dst[12:], p.BaseSeq)
	binary.BigEndian.PutUint16(dst[14:], uint16(len(p.Received)))
	ref := p.RefTicks()
	dst[16], dst[17], dst[18] = byte(ref>>16), byte(ref>>8), byte(ref)
	dst[19] = p.FeedbackCount
	o := 20
	p.chunks(func(c uint16) {
		binary.BigEndian.PutUint16(dst[o:], c)
		o += 2
	})
	for i, r := range p.Received {
		switch p.symbol(i) {
		case tccSmallDelta:
			dst[o] = byte(deltaTicks(r.Delta))
			o++
		case tccLargeDelta:
			binary.BigEndian.PutUint16(dst[o:], uint16(int16(deltaTicks(r.Delta))))
			o += 2
		}
	}
	for o < n {
		dst[o] = 0
		o++
	}
	if pad > 0 {
		dst[n-1] = byte(pad)
	}
	return n, nil
}
