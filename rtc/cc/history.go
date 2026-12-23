package cc

import "time"

// RTX/NACK send history: the packets of one media SSRC kept for
// retransmission, and a limiter that bounds retransmissions to a fraction
// of the send rate (design: 10 %).

const (
	defaultHistoryPackets = 1024
	minHistoryAge         = time.Second
	maxPacketBytes        = 1500
)

type histEntry struct {
	seq        uint16
	valid      bool
	sent       time.Time
	retransmit time.Time
	times      int
	data       []byte
}

// PacketHistory keeps recently sent packets of one SSRC for NACK
// retransmission. Not goroutine-safe.
type PacketHistory struct {
	ring []histEntry
	// MaxAge is how long packets stay retransmittable (default: max(1 s,
	// 3 x RTT)).
	MaxAge time.Duration
}

// NewPacketHistory creates a history of capacity packets (power of two
// rounded up; default 1024).
func NewPacketHistory(capacity int) *PacketHistory {
	if capacity <= 0 {
		capacity = defaultHistoryPackets
	}
	n := 1
	for n < capacity && n < 1<<15 {
		n <<= 1
	}
	return &PacketHistory{ring: make([]histEntry, n)}
}

// Put stores a copy of a sent packet (full RTP bytes) under its sequence
// number. Packets larger than 1500 bytes are not kept.
func (h *PacketHistory) Put(now time.Time, seq uint16, pkt []byte) {
	if len(pkt) > maxPacketBytes {
		return
	}
	e := &h.ring[int(seq)&(len(h.ring)-1)]
	e.seq, e.valid, e.sent, e.retransmit, e.times = seq, true, now, time.Time{}, 0
	e.data = append(e.data[:0], pkt...)
}

// Get returns the stored packet for a NACKed sequence number if it may be
// retransmitted now: it is younger than the history age, and it was not
// retransmitted within the last RTT. The slice is valid until the next Put
// of the same slot.
func (h *PacketHistory) Get(now time.Time, seq uint16, rtt time.Duration) ([]byte, bool) {
	e := &h.ring[int(seq)&(len(h.ring)-1)]
	if !e.valid || e.seq != seq {
		return nil, false
	}
	age := h.MaxAge
	if age <= 0 {
		age = max(minHistoryAge, 3*rtt)
	}
	if now.Sub(e.sent) > age {
		return nil, false
	}
	if !e.retransmit.IsZero() && now.Sub(e.retransmit) < rtt {
		return nil, false
	}
	return e.data, true
}

// MarkRetransmitted records that seq was retransmitted at now.
func (h *PacketHistory) MarkRetransmitted(now time.Time, seq uint16) {
	e := &h.ring[int(seq)&(len(h.ring)-1)]
	if e.valid && e.seq == seq {
		e.retransmit = now
		e.times++
	}
}

// RetransmitLimiter allows retransmitted bytes up to Fraction of the media
// bytes sent over a sliding window. Not goroutine-safe.
type RetransmitLimiter struct {
	Fraction float64 // default 0.1 (window: 1 s)
	media    rateCounter
	rtx      rateCounter
}

// OnMedia counts sent media bytes.
func (l *RetransmitLimiter) OnMedia(now time.Time, bytes int) { l.media.add(now, bytes) }

// Allow reports whether a retransmission of bytes may be sent now, and
// counts it when it may.
func (l *RetransmitLimiter) Allow(now time.Time, bytes int) bool {
	f := l.Fraction
	if f <= 0 {
		f = 0.1
	}
	l.media.advance(now)
	l.rtx.advance(now)
	if float64(l.rtx.total+bytes) > f*float64(l.media.total) {
		return false
	}
	l.rtx.add(now, bytes)
	return true
}
