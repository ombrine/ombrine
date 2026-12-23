package cc

import (
	"time"
)

// Priority orders the pacer's queues (libwebrtc's order).
type Priority uint8

// Priorities, highest first.
const (
	PriorityAudio Priority = iota
	PriorityRetransmission
	PriorityVideo
	PriorityFEC
	PriorityPadding
	numPriorities
)

// PacedPacket is one queued packet. The pacer only looks at Priority and
// Size; Ref carries the owner's handle (an *rtc.Buffer, a frame id...).
type PacedPacket struct {
	Priority Priority
	Size     int
	SSRC     uint32
	Ref      any
	Enqueued time.Time // set by Enqueue
}

// PaceInfo tells the owner how a packet left.
type PaceInfo struct {
	// ProbeID is the probe cluster the packet belongs to (0: none).
	ProbeID int
	// Padding is set when the pacer asks the owner to generate padding of
	// PacedPacket.Size bytes (RTX payload padding or padding-only packets);
	// the owner may send less or nothing.
	Padding bool
}

// PacerConfig configures a Pacer.
type PacerConfig struct {
	// MaxQueueTime: when the queue would take longer than this to drain,
	// the pacing rate is raised to drain it in time (default 2 s).
	MaxQueueTime time.Duration
	// MaxQueuePackets bounds the queue (default 4096); beyond it the
	// oldest video/FEC packets are dropped.
	MaxQueuePackets int
	// PaceAudio: audio waits for the budget too (default false: audio
	// leaves at once but is accounted).
	PaceAudio bool
	// Burst is the media debt allowed before pausing (default 5 ms worth
	// of the pacing rate, at least one packet).
	Burst time.Duration
}

type pqueue struct {
	items []PacedPacket
	head  int
}

func (q *pqueue) len() int { return len(q.items) - q.head }

func (q *pqueue) push(p PacedPacket) {
	if q.head > 0 && q.head == len(q.items) {
		q.items = q.items[:0]
		q.head = 0
	}
	if q.head > 1024 && q.head*2 > len(q.items) {
		n := copy(q.items, q.items[q.head:])
		clear(q.items[n:])
		q.items = q.items[:n]
		q.head = 0
	}
	q.items = append(q.items, p)
}

func (q *pqueue) front() *PacedPacket { return &q.items[q.head] }

func (q *pqueue) pop() PacedPacket {
	p := q.items[q.head]
	q.items[q.head] = PacedPacket{}
	q.head++
	return p
}

type activeProbe struct {
	Probe
	started   time.Time
	sentBytes int
	sentNum   int
	minBytes  int
}

const (
	probeClusterTimeout = 5 * time.Second
	minProbeDelta       = 2 * time.Millisecond
	pacerTick           = 5 * time.Millisecond
	maxPacerIdle        = 500 * time.Millisecond
)

// Pacer spreads packets at the pacing rate by priority (audio,
// retransmission, video, FEC, padding), sends probe clusters at their
// rate, and asks for padding when probing with an empty queue. Sans-I/O
// and driven by one goroutine.
type Pacer struct {
	cfg        PacerConfig
	queues     [numPriorities]pqueue
	queueBytes int
	queueNum   int
	pacingBps  int64
	paddingBps int64
	debt       float64 // media bytes owed
	padDebt    float64
	last       time.Time
	probes     []activeProbe
	nextProbe  time.Time
	out        []Sent
	// Dropped counts packets dropped from a full queue.
	Dropped uint64
	// SentBytes counts every byte released (media + padding).
	SentBytes uint64
}

// Sent is one released packet (Pop's result).
type Sent struct {
	Packet PacedPacket
	Info   PaceInfo
}

// NewPacer creates a pacer.
func NewPacer(c PacerConfig) *Pacer {
	if c.MaxQueueTime <= 0 {
		c.MaxQueueTime = 2 * time.Second
	}
	if c.MaxQueuePackets <= 0 {
		c.MaxQueuePackets = 4096
	}
	if c.Burst <= 0 {
		c.Burst = pacerTick
	}
	return &Pacer{cfg: c, pacingBps: int64(DefaultStartBps * PacingFactor)}
}

// SetRates sets the pacing and padding rates (bits per second).
func (p *Pacer) SetRates(pacingBps, paddingBps int64) {
	if pacingBps < 0 {
		pacingBps = 0
	}
	p.pacingBps = pacingBps
	p.paddingBps = max(paddingBps, 0)
}

// QueueSize returns the queued packets and bytes.
func (p *Pacer) QueueSize() (packets, bytes int) { return p.queueNum, p.queueBytes }

// OldestWait returns how long the oldest queued media packet has waited.
func (p *Pacer) OldestWait(now time.Time) time.Duration {
	var oldest time.Time
	for i := range p.queues {
		if p.queues[i].len() > 0 {
			t := p.queues[i].front().Enqueued
			if oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
		}
	}
	if oldest.IsZero() {
		return 0
	}
	return now.Sub(oldest)
}

// Enqueue queues a packet. It returns false when the packet was dropped
// (queue full of higher-priority packets).
func (p *Pacer) Enqueue(now time.Time, pkt PacedPacket) bool {
	if pkt.Priority >= numPriorities {
		pkt.Priority = PriorityVideo
	}
	if pkt.Size < 0 {
		pkt.Size = 0
	}
	if p.queueNum >= p.cfg.MaxQueuePackets {
		// Drop the oldest packet of the lowest non-empty priority not above
		// the new one.
		dropped := false
		for pr := numPriorities - 1; pr >= pkt.Priority && !dropped; pr-- {
			if p.queues[pr].len() > 0 {
				old := p.queues[pr].pop()
				p.queueNum--
				p.queueBytes -= old.Size
				p.Dropped++
				dropped = true
			}
			if pr == 0 {
				break
			}
		}
		if !dropped {
			p.Dropped++
			return false
		}
	}
	if p.last.IsZero() {
		p.last = now
	}
	pkt.Enqueued = now
	p.queues[pkt.Priority].push(pkt)
	p.queueNum++
	p.queueBytes += pkt.Size
	return true
}

// AddProbe starts a probe cluster (from Controller.Poll).
func (p *Pacer) AddProbe(now time.Time, pr Probe) {
	if pr.Bps <= 0 {
		return
	}
	if len(p.probes) >= maxProbeClusters {
		return
	}
	minBytes := pr.MinBytes()
	p.probes = append(p.probes, activeProbe{Probe: pr, minBytes: minBytes})
	if len(p.probes) == 1 {
		p.nextProbe = now
	}
}

// Probing reports whether a probe cluster is active.
func (p *Pacer) Probing() bool { return len(p.probes) > 0 }

func (p *Pacer) mediaRate(now time.Time) float64 {
	rate := float64(p.pacingBps) / 8 // bytes/s
	if p.queueBytes > 0 {
		left := p.cfg.MaxQueueTime - p.OldestWait(now)
		if left < time.Millisecond {
			left = time.Millisecond
		}
		need := float64(p.queueBytes) / left.Seconds()
		if need > rate {
			rate = need
		}
	}
	return rate
}

func (p *Pacer) popNext() (PacedPacket, bool) {
	for pr := Priority(0); pr < numPriorities; pr++ {
		if p.queues[pr].len() > 0 {
			pkt := p.queues[pr].pop()
			p.queueNum--
			p.queueBytes -= pkt.Size
			return pkt, true
		}
	}
	return PacedPacket{}, false
}

// Process releases the packets allowed to leave at now and returns when to
// call again.
func (p *Pacer) Process(now time.Time, send func(pkt PacedPacket, info PaceInfo)) time.Time {
	if p.last.IsZero() {
		p.last = now
	}
	elapsed := now.Sub(p.last)
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > maxPacerIdle {
		elapsed = maxPacerIdle
	}
	p.last = now
	rate := p.mediaRate(now)
	p.debt -= rate * elapsed.Seconds()
	if p.debt < 0 {
		p.debt = 0
	}
	p.padDebt -= float64(p.paddingBps) / 8 * elapsed.Seconds()
	if p.padDebt < 0 {
		p.padDebt = 0
	}
	burst := rate * p.cfg.Burst.Seconds()

	// Audio bypasses the budget unless paced.
	if !p.cfg.PaceAudio {
		for p.queues[PriorityAudio].len() > 0 {
			pkt := p.queues[PriorityAudio].pop()
			p.queueNum--
			p.queueBytes -= pkt.Size
			p.debt += float64(pkt.Size)
			p.SentBytes += uint64(pkt.Size)
			send(pkt, PaceInfo{})
		}
	}

	// Probe cluster due?
	for len(p.probes) > 0 && now.Sub(p.probes[0].started) > probeClusterTimeout && !p.probes[0].started.IsZero() {
		p.probes = p.probes[1:]
	}
	if len(p.probes) > 0 && !now.Before(p.nextProbe) {
		c := &p.probes[0]
		if c.started.IsZero() {
			c.started = now
		}
		// Send at least a 2 ms worth of the probe rate per round.
		want := int(float64(c.Bps) / 8 * (2 * minProbeDelta).Seconds())
		if want < 1 {
			want = 1
		}
		sent := 0
		for sent < want {
			pkt, ok := p.popNext()
			info := PaceInfo{ProbeID: c.ID}
			if !ok {
				pkt = PacedPacket{Priority: PriorityPadding, Size: min(want-sent, 1200)}
				if pkt.Size < 200 {
					pkt.Size = 200
				}
				info.Padding = true
			}
			sent += pkt.Size
			p.debt += float64(pkt.Size)
			p.SentBytes += uint64(pkt.Size)
			send(pkt, info)
		}
		c.sentBytes += sent
		c.sentNum++
		if c.sentBytes >= c.minBytes && c.sentNum >= minProbePackets {
			p.probes = p.probes[1:]
			if len(p.probes) > 0 {
				p.nextProbe = now
			}
		} else {
			p.nextProbe = c.started.Add(time.Duration(float64(c.sentBytes) * 8 / float64(c.Bps) * float64(time.Second)))
		}
		if p.debt > burst {
			p.debt = burst // probes do not eat the media budget beyond one burst
		}
	}

	// Media within the budget.
	for p.debt <= burst || p.debt == 0 {
		pkt, ok := p.popNext()
		if !ok {
			break
		}
		p.debt += float64(pkt.Size)
		p.SentBytes += uint64(pkt.Size)
		send(pkt, PaceInfo{})
	}

	// Padding when nothing is queued and a padding rate is set.
	if p.paddingBps > 0 && p.queueNum == 0 && len(p.probes) == 0 {
		padBurst := float64(p.paddingBps) / 8 * p.cfg.Burst.Seconds()
		for p.padDebt <= padBurst && p.debt <= burst {
			size := 1200
			p.padDebt += float64(size)
			p.debt += float64(size)
			p.SentBytes += uint64(size)
			send(PacedPacket{Priority: PriorityPadding, Size: size}, PaceInfo{Padding: true})
		}
	}

	next := now.Add(pacerTick)
	if p.queueNum > 0 && rate > 0 {
		wait := time.Duration((p.debt - burst) / rate * float64(time.Second))
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		if t := now.Add(wait); t.Before(next) {
			next = t
		}
	}
	if len(p.probes) > 0 && p.nextProbe.Before(next) {
		next = p.nextProbe
		if !next.After(now) {
			next = now.Add(time.Millisecond)
		}
	}
	return next
}

// Pop is Process collecting the released packets into a slice that is
// reused by the next call.
func (p *Pacer) Pop(now time.Time) ([]Sent, time.Time) {
	p.out = p.out[:0]
	next := p.Process(now, func(pkt PacedPacket, info PaceInfo) {
		p.out = append(p.out, Sent{pkt, info})
	})
	return p.out, next
}
