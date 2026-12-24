package cc

import (
	"math"
	"sort"
	"time"

	"browser/rtc"
	"browser/rtc/rtcp"
	"browser/rtc/rtp"
)

// Default rates (Chromium's: 300 kb/s start, 30 kb/s video minimum; the
// maximum is rtc.Limits.MaxSendBitrate).
const (
	DefaultStartBps = 300_000
	DefaultMinBps   = 30_000
	PacingFactor    = 2.5 // pacing rate = target x 2.5, as libwebrtc
	processInterval = 25 * time.Millisecond
	historySize     = 1 << 14 // sent packets remembered for feedback (8 s at 2000 packets/s)
	maxFeedbackRTTs = 32
)

// Config configures a Controller.
type Config struct {
	StartBps, MinBps, MaxBps int64
	Clock                    rtc.Clock // unused by the sans-I/O core; kept for the b.6 contract
}

// SendInfo describes a sent packet for the estimator.
type SendInfo struct {
	SSRC     uint32
	Probe    bool // part of a probe cluster
	ProbeID  int
	Audio    bool
	Retransm bool
}

// Target is the estimator's output.
type Target struct {
	Bps          int64
	LossFraction float64
	RTT          time.Duration
	// PacingBps is the rate the pacer should drain at (Bps x PacingFactor).
	PacingBps int64
}

// Probe asks the pacer to send a probe cluster.
type Probe struct {
	ID       int
	Bps      int64
	Duration time.Duration
}

// MinProbes and MinBytes of a probe cluster (what the pacer must send).
func (p Probe) MinProbes() int { return minProbePackets }

// MinBytes returns the bytes the cluster must carry.
func (p Probe) MinBytes() int { return int(float64(p.Bps) / 8 * p.Duration.Seconds()) }

type sentPacket struct {
	seq          int64
	send         time.Time
	size         int
	probeID      int
	valid        bool
	acked        bool
	lossReported bool
}

type rrState struct {
	highest uint32
	lost    int32
}

// Estimates exposes the internal estimates (stats, tests).
type Estimates struct {
	DelayBasedBps float64
	LossBasedBps  float64
	AckedBps      float64
	State         Usage
	InALR         bool
	FeedbackRTT   time.Duration
}

// Controller is the send-side estimator of one bundle transport (Google
// congestion control: delay-based trendline + AIMD, loss-based, probing,
// REMB as an upper limit). Driven by one goroutine (the transport loop).
type Controller struct {
	cfg     Config
	started bool
	unwrap  rtp.SeqUnwrapper
	hist    []sentPacket

	delay *delayBased
	loss  lossBased
	acked ackRate
	alr   alrDetector
	probe probeController
	pest  probeEstimator
	metas map[int]probeMeta

	haveRef    bool
	lastRef    int64
	refUnwrap  int64
	results    []packetResult
	fbRTTs     [maxFeedbackRTTs]time.Duration
	fbRTTn     int
	fbRTTi     int
	propRTT    time.Duration
	rrRTT      time.Duration
	rrRTTAt    time.Time
	lastTWLoss time.Time
	rr         map[uint32]rrState
	lastTarget float64
	alrWasIn   bool
	alrEnd     time.Time
}

// NewController creates a controller.
func NewController(c Config) *Controller {
	if c.MaxBps <= 0 {
		c.MaxBps = rtc.DefaultLimits().MaxSendBitrate
	}
	if c.MinBps <= 0 {
		c.MinBps = DefaultMinBps
	}
	if c.MinBps > c.MaxBps {
		c.MinBps = c.MaxBps
	}
	if c.StartBps <= 0 {
		c.StartBps = DefaultStartBps
	}
	c.StartBps = max(c.MinBps, min(c.StartBps, c.MaxBps))
	ctl := &Controller{
		cfg:   c,
		hist:  make([]sentPacket, historySize),
		delay: newDelayBased(float64(c.MinBps), float64(c.MaxBps)),
		loss:  newLossBased(float64(c.StartBps), float64(c.MinBps), float64(c.MaxBps)),
		acked: newAckRate(),
		metas: make(map[int]probeMeta),
		rr:    make(map[uint32]rrState),
	}
	ctl.delay.rate.setStart(float64(c.StartBps))
	ctl.alr.setRate(float64(c.StartBps))
	ctl.lastTarget = float64(c.StartBps)
	return ctl
}

func (c *Controller) start(now time.Time) {
	if c.started {
		return
	}
	c.started = true
	c.probe.setBitrates(now, float64(c.cfg.StartBps), float64(c.cfg.MaxBps))
}

// SetBitrates changes the constraints (setParameters maxBitrate, the
// allocation's sum). start <= 0 keeps the current estimate.
func (c *Controller) SetBitrates(now time.Time, minBps, startBps, maxBps int64) {
	if maxBps <= 0 {
		maxBps = rtc.DefaultLimits().MaxSendBitrate
	}
	if minBps <= 0 {
		minBps = DefaultMinBps
	}
	minBps = min(minBps, maxBps)
	c.cfg.MinBps, c.cfg.MaxBps = minBps, maxBps
	c.delay.rate.minBps, c.delay.rate.maxBps = float64(minBps), float64(maxBps)
	c.loss.minBps, c.loss.maxBps = float64(minBps), float64(maxBps)
	if startBps > 0 {
		startBps = max(minBps, min(startBps, maxBps))
		c.delay.rate.setEstimate(float64(startBps), now)
		c.loss.setSendBitrate(float64(startBps))
	}
	c.start(now)
	c.probe.setBitrates(now, float64(startBps), float64(maxBps))
	c.changed(now)
}

// SetMaxAllocated tells the prober the sum of the streams' maximum
// bitrates (it probes towards it when application limited).
func (c *Controller) SetMaxAllocated(now time.Time, bps int64) {
	c.probe.onMaxAllocated(now, float64(bps), c.alr.inALR())
}

// SetAllocationLimited reports whether the last allocation left an active
// simulcast layer off for lack of bandwidth (Allocation.Limited): while it
// is and the encoders send less than the estimate, Poll probes upward
// every few seconds.
func (c *Controller) SetAllocationLimited(limited bool) { c.probe.limited = limited }

// OnProbeSent registers a probe cluster the pacer started (so feedback for
// its packets can be evaluated). Poll's probes are registered
// automatically; call this only for probes created elsewhere.
func (c *Controller) OnProbeSent(p Probe) {
	if len(c.metas) >= 4*maxProbeClusters {
		for k := range c.metas {
			if k < p.ID-2*maxProbeClusters {
				delete(c.metas, k)
			}
		}
		if len(c.metas) >= 4*maxProbeClusters {
			clear(c.metas)
		}
	}
	c.metas[p.ID] = probeMeta{minProbes: p.MinProbes(), minBytes: p.MinBytes()}
}

// OnPacketSent records a sent packet with its transport-wide sequence.
func (c *Controller) OnPacketSent(now time.Time, twSeq uint16, size int, info SendInfo) {
	c.start(now)
	seq := c.unwrap.Unwrap(twSeq)
	e := &c.hist[seq&(historySize-1)]
	*e = sentPacket{seq: seq, send: now, size: size, valid: true}
	if info.Probe {
		e.probeID = info.ProbeID
	}
	c.alr.onSent(now, size)
	in := c.alr.inALR()
	if c.alrWasIn && !in {
		c.alrEnd = now
	}
	c.alrWasIn = in
}

func (c *Controller) lookup(twSeq uint16) *sentPacket {
	seq := c.unwrap.Peek(twSeq)
	e := &c.hist[seq&(historySize-1)]
	if !e.valid || e.seq != seq {
		return nil
	}
	return e
}

// OnTransportFeedback consumes transport-cc feedback.
func (c *Controller) OnTransportFeedback(now time.Time, fb *rtcp.TransportCC) {
	if fb == nil || len(fb.Received) == 0 || !c.started {
		return
	}
	ticks := int64(fb.RefTicks())
	if !c.haveRef {
		c.haveRef = true
		c.refUnwrap = ticks
	} else {
		d := (ticks - c.lastRef) & 0xFFFFFF
		if d >= 1<<23 {
			d -= 1 << 24
		}
		c.refUnwrap += d
	}
	c.lastRef = ticks
	recv := time.Duration(c.refUnwrap) * rtcp.TCCRefTick
	c.results = c.results[:0]
	var lost, total int64
	for _, p := range fb.Received {
		if p.Received {
			recv += p.Delta
		}
		e := c.lookup(p.Seq)
		if e == nil || e.acked {
			continue
		}
		if !p.Received {
			if !e.lossReported {
				e.lossReported = true
				lost++
				total++
			}
			continue
		}
		if !e.lossReported {
			total++
		} else {
			lost-- // reported lost earlier, arrived late
			if lost < 0 {
				lost = 0
			}
		}
		e.acked = true
		r := packetResult{send: e.send, recv: recv, size: e.size, probeID: e.probeID}
		if e.probeID > 0 {
			r.probe = c.metas[e.probeID]
		}
		c.results = append(c.results, r)
	}
	if total > 0 {
		c.loss.packetsLost(lost, total, now)
		c.lastTWLoss = now
	}
	if len(c.results) == 0 {
		c.changed(now)
		return
	}
	sort.SliceStable(c.results, func(i, j int) bool { return c.results[i].recv < c.results[j].recv })
	// Round-trip times from feedback.
	maxRecv := c.results[len(c.results)-1].recv
	maxFB, minProp := time.Duration(-1), time.Duration(math.MaxInt64)
	for _, r := range c.results {
		fbRTT := now.Sub(r.send)
		prop := fbRTT - (maxRecv - r.recv)
		if fbRTT > maxFB {
			maxFB = fbRTT
		}
		if prop < minProp {
			minProp = prop
		}
	}
	if maxFB >= 0 {
		c.fbRTTs[c.fbRTTi] = maxFB
		c.fbRTTi = (c.fbRTTi + 1) % maxFeedbackRTTs
		if c.fbRTTn < maxFeedbackRTTs {
			c.fbRTTn++
		}
		var sum time.Duration
		for i := 0; i < c.fbRTTn; i++ {
			sum += c.fbRTTs[i]
		}
		c.delay.rate.rtt = sum / time.Duration(c.fbRTTn)
	}
	if minProp > 0 && minProp < time.Duration(math.MaxInt64) {
		c.propRTT = minProp
	}
	c.loss.rtt = c.rtt(now)
	// Acknowledged bitrate and probe results.
	inALR := c.alr.inALR()
	for i := range c.results {
		r := &c.results[i]
		if !c.alrEnd.IsZero() && r.send.After(c.alrEnd) {
			c.acked.expectFastChange()
			c.alrEnd = time.Time{}
		}
		c.acked.update(r.recv, r.size, inALR)
		if r.probeID > 0 && r.probe.minProbes > 0 {
			c.pest.handle(r)
		}
	}
	ackedBps := c.acked.bps()
	probeBps := c.pest.fetch()
	if probeBps > 0 && ackedBps > 0 {
		limit := math.Min(c.delay.rate.current, ackedBps*0.85)
		probeBps = math.Max(probeBps, limit)
	}
	res := c.delay.incoming(c.results, now, ackedBps, probeBps)
	if res.updated {
		if res.probe {
			c.loss.setSendBitrate(res.target)
		}
		c.loss.updateDelayBased(res.target)
	}
	if res.recovered {
		c.probe.requestAfterRecovery(now, &c.alr)
	}
	c.changed(now)
}

// OnReceiverReport consumes loss and RTT from receiver reports. rtt is the
// round-trip time the caller computed from the report's LSR/DLSR (0 when
// unknown). Loss from RRs is used only while no transport-cc feedback
// arrives (peers without transport-cc).
func (c *Controller) OnReceiverReport(now time.Time, rr *rtcp.ReceiverReport, rtt time.Duration) {
	c.start(now)
	if rtt > 0 {
		c.rrRTT = rtt
		c.rrRTTAt = now
		c.loss.rtt = rtt
	}
	if rr == nil {
		return
	}
	var lost, total int64
	for _, r := range rr.Reports {
		prev, ok := c.rr[r.SSRC]
		if !ok && len(c.rr) >= 64 {
			continue
		}
		c.rr[r.SSRC] = rrState{highest: r.HighestSeq, lost: r.TotalLost}
		if !ok {
			continue
		}
		exp := int64(int32(r.HighestSeq - prev.highest))
		if exp <= 0 {
			continue
		}
		total += exp
		lost += int64(r.TotalLost - prev.lost)
	}
	if total > 0 && (c.lastTWLoss.IsZero() || now.Sub(c.lastTWLoss) > 2*time.Second) {
		c.loss.packetsLost(max(lost, 0), total, now)
	}
	c.changed(now)
}

// OnREMB consumes a REMB (peers without transport-cc, or SFUs that send it
// as a cap).
func (c *Controller) OnREMB(now time.Time, bps uint64) {
	c.start(now)
	if bps > uint64(math.MaxInt64) {
		bps = math.MaxInt64
	}
	c.loss.updateReceiver(float64(bps))
	c.changed(now)
}

func (c *Controller) rtt(now time.Time) time.Duration {
	if c.rrRTT > 0 && now.Sub(c.rrRTTAt) < 10*time.Second {
		return c.rrRTT
	}
	if c.propRTT > 0 {
		return c.propRTT
	}
	return 0
}

func (c *Controller) changed(now time.Time) {
	t := c.loss.current
	if t != c.lastTarget {
		c.lastTarget = t
		c.probe.setEstimate(now, t)
		c.alr.setRate(t)
	}
}

// Poll returns the current target, probes to send and the next deadline.
func (c *Controller) Poll(now time.Time) (target Target, probes []Probe, next time.Time) {
	c.start(now)
	c.loss.update(now)
	c.probe.process(now)
	c.changed(now)
	c.probe.periodicALR(now, c.alr.inALR())
	probes = c.probe.take()
	for _, p := range probes {
		c.OnProbeSent(p)
	}
	bps := int64(c.loss.current)
	return Target{
		Bps:          bps,
		LossFraction: float64(c.loss.fractionLoss) / 256,
		RTT:          c.rtt(now),
		PacingBps:    int64(float64(bps) * PacingFactor),
	}, probes, now.Add(processInterval)
}

// Estimates returns the internal estimates.
func (c *Controller) Estimates() Estimates {
	return Estimates{
		DelayBasedBps: c.delay.rate.current,
		LossBasedBps:  c.loss.current,
		AckedBps:      c.acked.bps(),
		State:         c.delay.tl.hypothesis,
		InALR:         c.alr.inALR(),
		FeedbackRTT:   c.delay.rate.rtt,
	}
}
