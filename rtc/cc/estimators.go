package cc

import (
	"math"
	"time"
)

// Acknowledged bitrate, loss-based estimate, ALR detection and probing, as
// in libwebrtc's AcknowledgedBitrateEstimator/BitrateEstimator,
// SendSideBandwidthEstimation (loss-based v1), AlrDetector,
// ProbeController and ProbeBitrateEstimator.

// ---- acknowledged bitrate ----

const (
	ackInitialWindow  = 500 * time.Millisecond
	ackWindow         = 150 * time.Millisecond
	ackUncertainty    = 10.0
	ackUncertaintyALR = 20.0
)

type ackRate struct {
	estimate      float64 // kbps; <0 none
	variance      float64
	sum           int
	currentWindow time.Duration
	prevTime      time.Duration
	havePrev      bool
}

func newAckRate() ackRate { return ackRate{estimate: -1, variance: 50} }

func (a *ackRate) bps() float64 {
	if a.estimate < 0 {
		return 0
	}
	return a.estimate * 1000
}

func (a *ackRate) expectFastChange() { a.variance += 200 }

func (a *ackRate) update(at time.Duration, bytes int, inALR bool) {
	window := ackWindow
	if a.estimate < 0 {
		window = ackInitialWindow
	}
	sample := a.updateWindow(at, bytes, window)
	if sample < 0 {
		return
	}
	if a.estimate <= 0 {
		a.estimate = sample
		return
	}
	scale := ackUncertainty
	if inALR && sample < a.estimate {
		scale = ackUncertaintyALR
	}
	unc := scale * math.Abs(a.estimate-sample) / a.estimate
	if unc > 1e6 {
		unc = 1e6
	}
	sv := unc * unc
	pv := a.variance + 5
	next := (sv*a.estimate + pv*sample) / (sv + pv)
	if math.IsNaN(next) || math.IsInf(next, 0) || next < 0 {
		next = 0
	}
	a.estimate = next
	nextVar := sv * pv / (sv + pv)
	if !math.IsNaN(nextVar) && !math.IsInf(nextVar, 0) {
		a.variance = nextVar
	}
}

func (a *ackRate) updateWindow(now time.Duration, bytes int, window time.Duration) float64 {
	if a.havePrev && now < a.prevTime {
		a.havePrev, a.sum, a.currentWindow = false, 0, 0
	}
	if a.havePrev {
		a.currentWindow += now - a.prevTime
		if now-a.prevTime > window {
			a.sum = 0
			a.currentWindow %= window
		}
	}
	a.prevTime, a.havePrev = now, true
	sample := -1.0
	if a.currentWindow >= window {
		sample = 8 * float64(a.sum) / float64(window.Milliseconds())
		a.currentWindow -= window
		a.sum = 0
	}
	a.sum += bytes
	return sample
}

// ---- loss-based estimate (send side, v1) ----

const (
	lossIncreaseInterval = time.Second
	lossDecreaseInterval = 300 * time.Millisecond
	lossStartPhase       = 2 * time.Second
	lossLimitNumPackets  = 20
	lossLow              = 0.02
	lossHigh             = 0.10
	maxFeedbackInterval  = 5 * time.Second
)

type minPoint struct {
	at  time.Time
	bps float64
}

type lossBased struct {
	minBps, maxBps float64
	current        float64
	delayLimit     float64 // +Inf none
	receiverLimit  float64 // +Inf none
	lostSince      int64
	expectedSince  int64
	fractionLoss   int // Q8
	hasDecreased   bool
	firstReport    time.Time
	lastLossReport time.Time
	lastDecrease   time.Time
	rtt            time.Duration
	minHist        []minPoint
}

func newLossBased(start, minBps, maxBps float64) lossBased {
	return lossBased{current: start, minBps: minBps, maxBps: maxBps, delayLimit: math.Inf(1), receiverLimit: math.Inf(1)}
}

func (l *lossBased) upper() float64 {
	return math.Min(math.Min(l.delayLimit, l.receiverLimit), l.maxBps)
}

func (l *lossBased) setTarget(bps float64) {
	if math.IsNaN(bps) || math.IsInf(bps, 0) {
		bps = l.minBps
	}
	bps = math.Min(bps, l.upper())
	if bps < l.minBps || math.IsNaN(bps) {
		bps = l.minBps
	}
	l.current = bps
}

func (l *lossBased) setSendBitrate(bps float64) {
	l.delayLimit = math.Inf(1)
	l.setTarget(bps)
	l.minHist = l.minHist[:0]
}

func (l *lossBased) updateDelayBased(bps float64) {
	if bps <= 0 {
		l.delayLimit = math.Inf(1)
	} else {
		l.delayLimit = bps
	}
	l.setTarget(l.current)
}

func (l *lossBased) updateReceiver(bps float64) {
	if bps <= 0 {
		l.receiverLimit = math.Inf(1)
	} else {
		l.receiverLimit = bps
	}
	l.setTarget(l.current)
}

func (l *lossBased) packetsLost(lost, total int64, now time.Time) {
	if l.firstReport.IsZero() {
		l.firstReport = now
	}
	if total <= 0 {
		return
	}
	exp := l.expectedSince + total
	if exp < lossLimitNumPackets {
		l.expectedSince = exp
		l.lostSince += lost
		return
	}
	l.hasDecreased = false
	lq8 := l.lostSince + lost
	if lq8 < 0 {
		lq8 = 0
	}
	l.fractionLoss = int(min(lq8<<8/exp, 255))
	l.lostSince, l.expectedSince = 0, 0
	l.lastLossReport = now
	l.update(now)
}

func (l *lossBased) inStartPhase(now time.Time) bool {
	return l.firstReport.IsZero() || now.Sub(l.firstReport) < lossStartPhase
}

func (l *lossBased) updateMinHistory(now time.Time) {
	i := 0
	for i < len(l.minHist) && now.Sub(l.minHist[i].at)+time.Millisecond > lossIncreaseInterval {
		i++
	}
	l.minHist = l.minHist[i:]
	for len(l.minHist) > 0 && l.current <= l.minHist[len(l.minHist)-1].bps {
		l.minHist = l.minHist[:len(l.minHist)-1]
	}
	if len(l.minHist) == cap(l.minHist) && len(l.minHist) >= 1024 {
		l.minHist = append(l.minHist[:0], l.minHist[1:]...)
	}
	l.minHist = append(l.minHist, minPoint{now, l.current})
}

func (l *lossBased) update(now time.Time) {
	if l.fractionLoss == 0 && l.inStartPhase(now) {
		nb := l.current
		if !math.IsInf(l.receiverLimit, 1) {
			nb = math.Max(nb, l.receiverLimit)
		}
		if !math.IsInf(l.delayLimit, 1) {
			nb = math.Max(nb, l.delayLimit)
		}
		if nb != l.current {
			l.minHist = append(l.minHist[:0], minPoint{now, l.current})
			l.setTarget(nb)
			return
		}
	}
	l.updateMinHistory(now)
	if l.lastLossReport.IsZero() {
		l.setTarget(l.current)
		return
	}
	if now.Sub(l.lastLossReport) < maxFeedbackInterval*6/5 {
		loss := float64(l.fractionLoss) / 256
		if loss <= lossLow {
			nb := l.minHist[0].bps*1.08 + 0.5 + 1000
			l.setTarget(nb)
			return
		}
		if loss > lossHigh && !l.hasDecreased && now.Sub(l.lastDecrease) >= lossDecreaseInterval+l.rtt {
			l.lastDecrease = now
			l.hasDecreased = true
			l.setTarget(l.current * float64(512-l.fractionLoss) / 512)
			return
		}
	}
	l.setTarget(l.current)
}

// ---- application-limited region ----

const (
	alrUsageRatio = 0.65
	alrStartLevel = 0.80
	alrStopLevel  = 0.50
	alrWindow     = 500 * time.Millisecond
)

type alrDetector struct {
	budget float64 // bytes remaining in the interval budget
	rate   float64 // bps the budget refills at
	last   time.Time
	start  time.Time // zero: not in ALR
	end    time.Time
}

func (a *alrDetector) setRate(targetBps float64) { a.rate = targetBps * alrUsageRatio }

func (a *alrDetector) maxBudget() float64 { return a.rate / 8 * alrWindow.Seconds() }

func (a *alrDetector) onSent(now time.Time, bytes int) {
	if !a.last.IsZero() {
		dt := now.Sub(a.last)
		if dt > alrWindow {
			dt = alrWindow
		}
		a.budget += a.rate / 8 * dt.Seconds()
	}
	a.last = now
	a.budget -= float64(bytes)
	mb := a.maxBudget()
	if a.budget > mb {
		a.budget = mb
	}
	if a.budget < -mb {
		a.budget = -mb
	}
	if mb <= 0 {
		return
	}
	level := a.budget / mb
	if a.start.IsZero() && level > alrStartLevel {
		a.start = now
	} else if !a.start.IsZero() && level < alrStopLevel {
		a.start = time.Time{}
		a.end = now
	}
}

func (a *alrDetector) inALR() bool { return !a.start.IsZero() }

// ---- probe bitrate estimation ----

const (
	minReceivedProbesRatio = 0.80
	minReceivedBytesRatio  = 0.80
	maxValidProbeRatio     = 2.0
	minRatioUnsaturated    = 0.9
	targetUtilization      = 0.95
	maxClusterHistory      = time.Second
	maxProbeInterval       = time.Second
	minProbeDuration       = 15 * time.Millisecond
	minProbePackets        = 5
	maxProbeClusters       = 16
)

type probeMeta struct {
	minProbes int
	minBytes  int
}

type probeCluster struct {
	id                          int
	firstSend, lastSend         time.Time
	firstRecv, lastRecv         time.Duration
	sizeLastSend, sizeFirstRecv int
	sizeTotal, num              int
	haveSend, haveRecv          bool
}

type probeEstimator struct {
	clusters []probeCluster
	last     float64
}

func (p *probeEstimator) handle(r *packetResult) {
	// Drop clusters whose last packet is more than 1 s older than this one.
	keep := p.clusters[:0]
	for _, c := range p.clusters {
		if r.recv-c.lastRecv < maxClusterHistory {
			keep = append(keep, c)
		}
	}
	p.clusters = keep
	var c *probeCluster
	for i := range p.clusters {
		if p.clusters[i].id == r.probeID {
			c = &p.clusters[i]
		}
	}
	if c == nil {
		if len(p.clusters) == maxProbeClusters {
			p.clusters = append(p.clusters[:0], p.clusters[1:]...)
		}
		p.clusters = append(p.clusters, probeCluster{id: r.probeID})
		c = &p.clusters[len(p.clusters)-1]
	}
	if !c.haveSend || r.send.Before(c.firstSend) {
		c.firstSend = r.send
	}
	if !c.haveSend || r.send.After(c.lastSend) {
		c.lastSend = r.send
		c.sizeLastSend = r.size
	}
	c.haveSend = true
	if !c.haveRecv || r.recv < c.firstRecv {
		c.firstRecv = r.recv
		c.sizeFirstRecv = r.size
	}
	if !c.haveRecv || r.recv > c.lastRecv {
		c.lastRecv = r.recv
	}
	c.haveRecv = true
	c.sizeTotal += r.size
	c.num++
	minProbes := int(float64(r.probe.minProbes) * minReceivedProbesRatio)
	minBytes := float64(r.probe.minBytes) * minReceivedBytesRatio
	if c.num < minProbes || float64(c.sizeTotal) < minBytes {
		return
	}
	si := c.lastSend.Sub(c.firstSend)
	ri := c.lastRecv - c.firstRecv
	if si <= 0 || si > maxProbeInterval || ri <= 0 || ri > maxProbeInterval {
		return
	}
	sendRate := float64(c.sizeTotal-c.sizeLastSend) * 8 / si.Seconds()
	recvRate := float64(c.sizeTotal-c.sizeFirstRecv) * 8 / ri.Seconds()
	if sendRate <= 0 || recvRate/sendRate > maxValidProbeRatio {
		return
	}
	res := math.Min(sendRate, recvRate)
	if recvRate < minRatioUnsaturated*sendRate {
		res = targetUtilization * recvRate
	}
	p.last = res
}

func (p *probeEstimator) fetch() float64 {
	v := p.last
	p.last = 0
	return v
}

// ---- probe controller ----

const (
	firstProbeScale        = 3.0
	secondProbeScale       = 6.0
	furtherProbeScale      = 2.0
	furtherProbeThreshold  = 0.7
	maxWaitProbingResult   = time.Second
	bitrateDropThreshold   = 0.66
	bitrateDropTimeout     = 5 * time.Second
	probeFractionAfterDrop = 0.85
	probeUncertainty       = 0.05
	minTimeBetweenALRProbe = 5 * time.Second
	alrEndedTimeout        = 3 * time.Second
	allocProbeFirstScale   = 1.0
	allocProbeSecondScale  = 2.0
	allocProbeLimitScale   = 2.0
)

type probeState int

const (
	probeInit probeState = iota
	probeWaiting
	probeComplete
)

type probeController struct {
	state         probeState
	start, max    float64
	estimate      float64
	minToFurther  float64 // +Inf none
	lastInitiated time.Time
	lastLargeDrop time.Time
	beforeDrop    float64
	lastDropProbe time.Time
	maxAllocated  float64
	nextID        int
	pending       []Probe
	limited       bool      // the allocator could not start an active layer
	lastALRProbe  time.Time // periodic probe toward a starved layer
}

func (p *probeController) initiate(now time.Time, rates []float64, further bool) {
	maxProbe := p.max
	if p.maxAllocated > 0 {
		maxProbe = math.Min(maxProbe, p.maxAllocated*allocProbeLimitScale)
	}
	last := 0.0
	for _, r := range rates {
		if r >= maxProbe {
			r = maxProbe
			further = false
		}
		p.nextID++
		p.pending = append(p.pending, Probe{ID: p.nextID, Bps: int64(r), Duration: minProbeDuration})
		last = r
	}
	p.lastInitiated = now
	if further {
		p.state = probeWaiting
		p.minToFurther = last * furtherProbeThreshold
	} else {
		p.state = probeComplete
		p.minToFurther = math.Inf(1)
	}
}

func (p *probeController) setBitrates(now time.Time, start, max float64) {
	if start > 0 {
		p.start = start
		p.estimate = start
	}
	oldMax := p.max
	p.max = max
	switch p.state {
	case probeInit:
		rates := []float64{firstProbeScale * p.start}
		if secondProbeScale*p.start > 0 {
			rates = append(rates, secondProbeScale*p.start)
		}
		p.initiate(now, rates, true)
	case probeComplete:
		if p.estimate > 0 && oldMax < p.max && p.estimate < p.max {
			p.initiate(now, []float64{p.max}, false)
		}
	}
}

func (p *probeController) setEstimate(now time.Time, bps float64) {
	if bps < bitrateDropThreshold*p.estimate {
		p.lastLargeDrop = now
		p.beforeDrop = p.estimate
	}
	p.estimate = bps
	if p.state == probeWaiting && !math.IsInf(p.minToFurther, 1) && bps > p.minToFurther {
		p.initiate(now, []float64{furtherProbeScale * bps}, true)
	}
}

func (p *probeController) process(now time.Time) {
	if now.Sub(p.lastInitiated) > maxWaitProbingResult && p.state == probeWaiting {
		p.state = probeComplete
		p.minToFurther = math.Inf(1)
	}
}

// requestAfterRecovery probes back towards the rate before a large drop
// (only in or just after ALR, as libwebrtc).
func (p *probeController) requestAfterRecovery(now time.Time, alr *alrDetector) {
	inALR := alr.inALR()
	ended := !alr.end.IsZero() && now.Sub(alr.end) < alrEndedTimeout
	if !(inALR || ended) || p.state != probeComplete {
		return
	}
	suggested := probeFractionAfterDrop * p.beforeDrop
	minExpected := (1 - probeUncertainty) * suggested
	if minExpected > p.estimate && now.Sub(p.lastLargeDrop) < bitrateDropTimeout &&
		(p.lastDropProbe.IsZero() || now.Sub(p.lastDropProbe) > minTimeBetweenALRProbe) {
		p.lastDropProbe = now
		p.initiate(now, []float64{suggested}, false)
	}
}

func (p *probeController) onMaxAllocated(now time.Time, bps float64, inALR bool) {
	if p.state == probeComplete && bps != p.maxAllocated && p.estimate < p.max && p.estimate < bps && inALR {
		p.maxAllocated = bps
		rates := []float64{bps * allocProbeFirstScale}
		if s := bps * allocProbeSecondScale; s > rates[0] {
			rates = append(rates, s)
		}
		p.initiate(now, rates, false)
		return
	}
	p.maxAllocated = bps
}

// alrProbeInterval spaces the probes toward a layer the estimate cannot
// start while the encoders send less than it (libwebrtc's ALR probing
// interval).
const alrProbeInterval = 5 * time.Second

// periodicALR probes at twice the estimate while the allocation is
// limited and the sender is application-limited: the acknowledged rate
// caps the estimate's growth, so content that underfills its layers (a
// static camera) would never raise it far enough to start the next layer.
func (p *probeController) periodicALR(now time.Time, inALR bool) {
	if !p.limited || !inALR || p.state != probeComplete || p.estimate <= 0 ||
		(p.maxAllocated > 0 && p.estimate >= p.maxAllocated) || p.estimate >= p.max {
		return
	}
	if !p.lastALRProbe.IsZero() && now.Sub(p.lastALRProbe) < alrProbeInterval {
		return
	}
	if now.Sub(p.lastInitiated) < alrProbeInterval {
		return // another probe ran recently
	}
	p.lastALRProbe = now
	p.initiate(now, []float64{2 * p.estimate}, false)
}

func (p *probeController) take() []Probe {
	if len(p.pending) == 0 {
		return nil
	}
	out := p.pending
	p.pending = nil
	return out
}
