package cc

import (
	"time"

	"browser/rtc/rtcp"
	"browser/rtc/rtp"
)

// Receive side of transport-wide congestion control: record arrival times
// by transport sequence number and emit TransportCC feedback periodically
// (libwebrtc's RemoteEstimatorProxy: every 100 ms by default, adapted to
// spend about 5 % of the receive bitrate, between 50 and 250 ms).

const (
	fbWindow        = 1 << 13 // arrivals remembered
	fbMaxPerPacket  = 1000    // statuses per feedback packet
	fbMaxPackets    = 8       // feedback packets per Poll
	fbMinInterval   = 50 * time.Millisecond
	fbMaxInterval   = 250 * time.Millisecond
	fbDefaultPeriod = 100 * time.Millisecond
	fbMaxBytes      = 1100 // keep each feedback packet below a typical MTU
)

type arrival struct {
	seq   int64
	at    time.Duration // since the generator's epoch
	valid bool
}

// FeedbackGenerator is the receive side of transport-cc: OnPacket(now,
// twSeq) and Poll(now) -> []*rtcp.TransportCC. Not goroutine-safe.
type FeedbackGenerator struct {
	SenderSSRC, MediaSSRC uint32

	interval time.Duration
	epoch    time.Time
	unwrap   rtp.SeqUnwrapper
	ring     []arrival
	next     int64 // first sequence not reported yet
	maxSeq   int64
	have     bool
	count    uint8
	lastSend time.Time
	pending  bool // a feedback request (transport-cc-02) asks for an immediate report
	out      []*rtcp.TransportCC
}

// NewFeedbackGenerator creates a generator.
func NewFeedbackGenerator(senderSSRC, mediaSSRC uint32) *FeedbackGenerator {
	return &FeedbackGenerator{SenderSSRC: senderSSRC, MediaSSRC: mediaSSRC, interval: fbDefaultPeriod, ring: make([]arrival, fbWindow)}
}

// SetBitrate adapts the feedback interval to the receive bitrate so that
// feedback costs about 5 % of it.
func (g *FeedbackGenerator) SetBitrate(bps int64) {
	if bps <= 0 {
		g.interval = fbDefaultPeriod
		return
	}
	// A feedback packet of ~ 68 bytes plus IP/UDP/SRTP overhead.
	const fbBits = (68 + 28 + 20) * 8
	iv := time.Duration(float64(fbBits) / (0.05 * float64(bps)) * float64(time.Second))
	g.interval = max(fbMinInterval, min(iv, fbMaxInterval))
}

// OnPacket records the arrival of a packet with transport sequence twSeq.
func (g *FeedbackGenerator) OnPacket(now time.Time, twSeq uint16) {
	if g.epoch.IsZero() {
		g.epoch = now
	}
	seq := g.unwrap.Unwrap(twSeq)
	at := now.Sub(g.epoch)
	if !g.have {
		g.have = true
		g.next = seq
		g.maxSeq = seq
	}
	if seq > g.maxSeq {
		g.maxSeq = seq
	}
	if seq < g.maxSeq-fbWindow+1 {
		return // too old to report
	}
	e := &g.ring[seq&(fbWindow-1)]
	if e.valid && e.seq == seq {
		return // duplicate
	}
	*e = arrival{seq: seq, at: at, valid: true}
	if seq < g.next {
		g.next = seq // a late packet: report it again with the next feedback
	}
	if g.next < g.maxSeq-fbWindow+1 {
		g.next = g.maxSeq - fbWindow + 1
	}
}

// RequestFeedback asks for feedback at the next Poll (transport-cc-02
// feedback request).
func (g *FeedbackGenerator) RequestFeedback() { g.pending = true }

func (g *FeedbackGenerator) arrival(seq int64) (time.Duration, bool) {
	e := &g.ring[seq&(fbWindow-1)]
	if e.valid && e.seq == seq {
		return e.at, true
	}
	return 0, false
}

// Poll returns the feedback packets due at now (nil if none) and the next
// deadline. The returned slice is reused by the next call.
func (g *FeedbackGenerator) Poll(now time.Time) ([]*rtcp.TransportCC, time.Time) {
	g.out = g.out[:0]
	if !g.have || g.next > g.maxSeq {
		return nil, now.Add(g.interval)
	}
	if !g.pending && !g.lastSend.IsZero() && now.Sub(g.lastSend) < g.interval {
		return nil, g.lastSend.Add(g.interval)
	}
	g.pending = false
	g.lastSend = now
	for g.next <= g.maxSeq && len(g.out) < fbMaxPackets {
		fb := g.build()
		if fb == nil {
			break
		}
		g.out = append(g.out, fb)
	}
	return g.out, now.Add(g.interval)
}

// build makes one feedback packet starting at g.next.
func (g *FeedbackGenerator) build() *rtcp.TransportCC {
	// The reference time comes from the first received packet; sequence
	// numbers before it (lost so far) are reported as not received.
	var first time.Duration
	found := false
	for s := g.next; s <= g.maxSeq; s++ {
		if at, ok := g.arrival(s); ok {
			first, found = at, true
			if s-g.next >= fbMaxPerPacket {
				// A loss run longer than one packet's statuses: skip
				// it rather than reporting it one status per packet
				// (the received packets would never be reported).
				g.next = s
			}
			break
		}
	}
	if !found {
		g.next = g.maxSeq + 1
		return nil
	}
	refTicks := int64(first / rtcp.TCCRefTick)
	fb := &rtcp.TransportCC{
		SenderSSRC: g.SenderSSRC, MediaSSRC: g.MediaSSRC, BaseSeq: uint16(g.next), FeedbackCount: g.count,
		ReferenceTime: time.Duration(refTicks&0xFFFFFF) * rtcp.TCCRefTick,
	}
	g.count++
	prevTicks := refTicks * int64(rtcp.TCCRefTick/rtcp.TCCDeltaTick)
	size := 20
	statuses := 0
	seq := g.next
	lastIncluded := seq
	for ; seq <= g.maxSeq && len(fb.Received) < fbMaxPerPacket; seq++ {
		at, ok := g.arrival(seq)
		p := rtcp.TransportCCPacket{Seq: uint16(seq)}
		add := 0
		if ok {
			ticks := int64(at / rtcp.TCCDeltaTick)
			d := ticks - prevTicks
			if d < -32768 || d > 32767 {
				break // starts the next feedback packet
			}
			p.Received = true
			p.Delta = time.Duration(d) * rtcp.TCCDeltaTick
			if d >= 0 && d <= 255 {
				add = 1
			} else {
				add = 2
			}
			prevTicks = ticks
		}
		statuses++
		// Worst case 2 bytes of chunk per 7 statuses.
		if size+add+2*(statuses/7+1) > fbMaxBytes {
			break
		}
		size += add
		fb.Received = append(fb.Received, p)
		if ok {
			lastIncluded = seq
		}
	}
	// Do not end a packet with trailing losses: they are reported by the
	// next one if they arrive.
	n := int(lastIncluded-g.next) + 1
	if n < len(fb.Received) {
		fb.Received = fb.Received[:n]
	}
	g.next = lastIncluded + 1
	return fb
}
