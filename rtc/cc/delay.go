package cc

import (
	"math"
	"time"
)

// This file is the delay-based part of Google congestion control, modelled
// on libwebrtc's InterArrivalDelta, TrendlineEstimator, AimdRateControl and
// LinkCapacityEstimator (constants as in libwebrtc's defaults). Written
// from the published algorithm descriptions (draft-ietf-rmcat-gcc-02) and
// libwebrtc's documented behaviour; no code was copied.

// Usage is the detector's hypothesis about the bottleneck.
type Usage int

// Usage values.
const (
	UsageNormal Usage = iota
	UsageUnderusing
	UsageOverusing
)

func (u Usage) String() string {
	switch u {
	case UsageUnderusing:
		return "underusing"
	case UsageOverusing:
		return "overusing"
	}
	return "normal"
}

// ---- inter-arrival grouping ----

const (
	sendGroupLength       = 5 * time.Millisecond
	burstDeltaThreshold   = 5 * time.Millisecond
	maxBurstDuration      = 100 * time.Millisecond
	arrivalOffsetLimit    = 3 * time.Second
	reorderResetThreshold = 3
)

type tsGroup struct {
	size          int
	firstSend     time.Duration
	send          time.Duration
	firstArrival  time.Duration
	complete      time.Duration
	lastSystem    time.Time
	valid, filled bool // valid: has a packet; filled: complete time set
}

// interArrival groups packets sent within 5 ms (and bursts) and returns
// deltas between consecutive groups. Times are durations on two
// independent clocks (sender's and receiver's).
type interArrival struct {
	cur, prev tsGroup
	reordered int
}

func (ia *interArrival) reset() { *ia = interArrival{} }

func (ia *interArrival) belongsToBurst(arrival, send time.Duration) bool {
	arrDelta := arrival - ia.cur.complete
	sendDelta := send - ia.cur.send
	if sendDelta == 0 {
		return true
	}
	prop := arrDelta - sendDelta
	return prop < 0 && arrDelta <= burstDeltaThreshold && arrival-ia.cur.firstArrival < maxBurstDuration
}

func (ia *interArrival) newGroup(arrival, send time.Duration) bool {
	if !ia.cur.valid {
		return false
	}
	if ia.belongsToBurst(arrival, send) {
		return false
	}
	return send-ia.cur.firstSend > sendGroupLength
}

// compute adds a packet and reports deltas when a group completed.
func (ia *interArrival) compute(send, arrival time.Duration, system time.Time, size int) (sendDelta, arrDelta time.Duration, sizeDelta int, ok bool) {
	switch {
	case !ia.cur.valid:
		ia.cur = tsGroup{valid: true, firstSend: send, send: send, firstArrival: arrival}
	case ia.cur.firstSend > send:
		return 0, 0, 0, false // reordered
	case ia.newGroup(arrival, send):
		if ia.prev.filled {
			sendDelta = ia.cur.send - ia.prev.send
			arrDelta = ia.cur.complete - ia.prev.complete
			sysDelta := ia.cur.lastSystem.Sub(ia.prev.lastSystem)
			if arrDelta-sysDelta >= arrivalOffsetLimit {
				ia.reset()
				return 0, 0, 0, false
			}
			if arrDelta < 0 {
				ia.reordered++
				if ia.reordered >= reorderResetThreshold {
					ia.reset()
				}
				return 0, 0, 0, false
			}
			ia.reordered = 0
			sizeDelta = ia.cur.size - ia.prev.size
			ok = true
		}
		ia.prev = ia.cur
		ia.cur = tsGroup{valid: true, firstSend: send, send: send, firstArrival: arrival}
	default:
		if send > ia.cur.send {
			ia.cur.send = send
		}
	}
	ia.cur.size += size
	ia.cur.complete = arrival
	ia.cur.filled = true
	ia.cur.lastSystem = system
	return sendDelta, arrDelta, sizeDelta, ok
}

// ---- trendline estimator ----

const (
	trendWindow          = 20
	trendSmoothing       = 0.9
	trendThresholdGain   = 4.0
	trendMinNumDeltas    = 60
	trendDeltaCounterMax = 1000
	overuseTimeThreshold = 10.0 // ms
	thresholdKUp         = 0.0087
	thresholdKDown       = 0.039
	maxAdaptOffsetMs     = 15.0
	initialThreshold     = 12.5
)

type trendPoint struct{ x, y float64 }

type trendline struct {
	numDeltas     int
	firstArrival  float64
	haveFirst     bool
	accumulated   float64
	smoothed      float64
	hist          [trendWindow]trendPoint
	histLen       int
	histHead      int
	prevTrend     float64
	threshold     float64
	lastUpdate    float64
	haveUpdate    bool
	overuseTime   float64 // -1 when not overusing
	overuseCount  int
	hypothesis    Usage
	modifiedTrend float64
}

func newTrendline() trendline {
	return trendline{threshold: initialThreshold, overuseTime: -1}
}

// update feeds one group delta (ms values) and returns the hypothesis.
func (t *trendline) update(recvDeltaMs, sendDeltaMs, arrivalMs float64) Usage {
	delta := recvDeltaMs - sendDeltaMs
	t.numDeltas++
	if t.numDeltas > trendDeltaCounterMax {
		t.numDeltas = trendDeltaCounterMax
	}
	if !t.haveFirst {
		t.firstArrival = arrivalMs
		t.haveFirst = true
	}
	t.accumulated += delta
	t.smoothed = trendSmoothing*t.smoothed + (1-trendSmoothing)*t.accumulated
	p := trendPoint{arrivalMs - t.firstArrival, t.smoothed}
	if t.histLen < trendWindow {
		t.hist[(t.histHead+t.histLen)%trendWindow] = p
		t.histLen++
	} else {
		t.hist[t.histHead] = p
		t.histHead = (t.histHead + 1) % trendWindow
	}
	trend := t.prevTrend
	if t.histLen == trendWindow {
		if s, ok := t.slope(); ok {
			trend = s
		}
	}
	t.detect(trend, sendDeltaMs, arrivalMs)
	return t.hypothesis
}

func (t *trendline) slope() (float64, bool) {
	var sx, sy float64
	for i := 0; i < t.histLen; i++ {
		sx += t.hist[i].x
		sy += t.hist[i].y
	}
	n := float64(t.histLen)
	xa, ya := sx/n, sy/n
	var num, den float64
	for i := 0; i < t.histLen; i++ {
		dx := t.hist[i].x - xa
		num += dx * (t.hist[i].y - ya)
		den += dx * dx
	}
	if den == 0 {
		return 0, false
	}
	return num / den, true
}

func (t *trendline) detect(trend, tsDelta, nowMs float64) {
	if t.numDeltas < 2 {
		t.hypothesis = UsageNormal
		return
	}
	mt := float64(min(t.numDeltas, trendMinNumDeltas)) * trend * trendThresholdGain
	t.modifiedTrend = mt
	switch {
	case mt > t.threshold:
		if t.overuseTime == -1 {
			t.overuseTime = tsDelta / 2
		} else {
			t.overuseTime += tsDelta
		}
		t.overuseCount++
		if t.overuseTime > overuseTimeThreshold && t.overuseCount > 1 && trend >= t.prevTrend {
			t.overuseTime = 0
			t.overuseCount = 0
			t.hypothesis = UsageOverusing
		}
	case mt < -t.threshold:
		t.overuseTime = -1
		t.overuseCount = 0
		t.hypothesis = UsageUnderusing
	default:
		t.overuseTime = -1
		t.overuseCount = 0
		t.hypothesis = UsageNormal
	}
	t.prevTrend = trend
	t.updateThreshold(mt, nowMs)
}

func (t *trendline) updateThreshold(mt, nowMs float64) {
	if !t.haveUpdate {
		t.lastUpdate = nowMs
		t.haveUpdate = true
	}
	a := math.Abs(mt)
	if a > t.threshold+maxAdaptOffsetMs {
		t.lastUpdate = nowMs
		return
	}
	k := thresholdKUp
	if a < t.threshold {
		k = thresholdKDown
	}
	dt := math.Max(math.Min(nowMs-t.lastUpdate, 100), 0) // a reference-time jump backwards must not slam the threshold
	t.threshold += k * (a - t.threshold) * dt
	t.threshold = math.Max(6, math.Min(600, t.threshold))
	t.lastUpdate = nowMs
}

// ---- link capacity estimate ----

type linkCapacity struct {
	estimate  float64 // kbps; 0 = none
	has       bool
	deviation float64
}

func newLinkCapacity() linkCapacity { return linkCapacity{deviation: 0.4} }

func (l *linkCapacity) upper() float64 {
	if !l.has {
		return math.Inf(1)
	}
	return (l.estimate + 3*l.devKbps()) * 1000
}

func (l *linkCapacity) lower() float64 {
	if !l.has {
		return 0
	}
	return math.Max(0, (l.estimate-3*l.devKbps())*1000)
}

func (l *linkCapacity) devKbps() float64 { return math.Sqrt(l.deviation * l.estimate) }

func (l *linkCapacity) reset() { l.has = false }

func (l *linkCapacity) update(sampleBps float64, alpha float64) {
	s := sampleBps / 1000
	if !l.has {
		l.estimate = s
		l.has = true
	} else {
		l.estimate = (1-alpha)*l.estimate + alpha*s
	}
	norm := math.Max(l.estimate, 1)
	e := l.estimate - s
	l.deviation = (1-alpha)*l.deviation + alpha*e*e/norm
	l.deviation = math.Max(0.4, math.Min(2.5, l.deviation))
}

// ---- AIMD rate control ----

type rcState int

const (
	rcHold rcState = iota
	rcIncrease
	rcDecrease
)

const (
	aimdBeta           = 0.85
	defaultRTT         = 200 * time.Millisecond
	minIncreaseBpsPerS = 4000
	aimdInitTime       = 5 * time.Second
)

type aimd struct {
	minBps, maxBps   float64
	current          float64
	latestThroughput float64
	state            rcState
	lastChange       time.Time
	lastDecrease     time.Time
	firstThroughput  time.Time
	initialized      bool
	rtt              time.Duration
	link             linkCapacity
	lastDecreaseBps  float64
	inALR            bool
}

func newAIMD(minBps, maxBps float64) aimd {
	return aimd{minBps: minBps, maxBps: maxBps, current: maxBps, latestThroughput: maxBps, rtt: defaultRTT, link: newLinkCapacity()}
}

func (a *aimd) setStart(bps float64) {
	a.current = bps
	a.latestThroughput = bps
	a.initialized = true
}

func (a *aimd) valid() bool { return a.initialized }

func (a *aimd) timeToReduceFurther(now time.Time, throughput float64) bool {
	interval := a.rtt
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	if interval > 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	if a.lastChange.IsZero() || now.Sub(a.lastChange) >= interval {
		return true
	}
	if a.valid() {
		return throughput < 0.5*a.current
	}
	return false
}

func (a *aimd) initialTimeToReduceFurther(now time.Time) bool {
	return a.valid() && a.timeToReduceFurther(now, a.current/2-1)
}

func (a *aimd) setEstimate(bps float64, now time.Time) {
	a.initialized = true
	prev := a.current
	a.current = a.clamp(bps)
	a.lastChange = now
	if a.current < prev {
		a.lastDecrease = now
	}
}

func (a *aimd) clamp(bps float64) float64 {
	if math.IsNaN(bps) || math.IsInf(bps, -1) || bps < a.minBps {
		return a.minBps
	}
	if math.IsInf(bps, 1) || bps > a.maxBps {
		return a.maxBps
	}
	return bps
}

func (a *aimd) nearMaxIncreasePerSecond() float64 {
	frameSize := a.current / 30 // bits per frame at 30 fps
	packets := math.Ceil(frameSize / (8 * 1200))
	if packets < 1 {
		packets = 1
	}
	avgPacket := frameSize / packets
	resp := (a.rtt + 100*time.Millisecond).Seconds()
	return math.Max(minIncreaseBpsPerS, avgPacket/resp)
}

// update runs one step with the detector state and the acknowledged
// throughput (0: unknown).
func (a *aimd) update(u Usage, throughput float64, now time.Time) float64 {
	if !a.initialized {
		if a.firstThroughput.IsZero() {
			if throughput > 0 {
				a.firstThroughput = now
			}
		} else if now.Sub(a.firstThroughput) > aimdInitTime && throughput > 0 {
			a.current = throughput
			a.initialized = true
		}
	}
	a.change(u, throughput, now)
	return a.current
}

func (a *aimd) change(u Usage, throughput float64, now time.Time) {
	est := a.latestThroughput
	if throughput > 0 {
		est = throughput
		a.latestThroughput = throughput
	}
	if !a.initialized && u != UsageOverusing {
		return
	}
	switch u {
	case UsageNormal:
		if a.state == rcHold {
			a.lastChange = now
			a.state = rcIncrease
		}
	case UsageOverusing:
		a.state = rcDecrease
	case UsageUnderusing:
		a.state = rcHold
	}
	newBps := a.current
	switch a.state {
	case rcIncrease:
		if est > a.link.upper() {
			a.link.reset()
		}
		limit := 1.5*est + 10000
		if a.current < limit {
			var inc float64
			if a.link.has {
				inc = a.nearMaxIncreasePerSecond() * now.Sub(a.lastChange).Seconds()
			} else {
				alpha := 1.08
				if !a.lastChange.IsZero() {
					alpha = math.Pow(alpha, math.Min(now.Sub(a.lastChange).Seconds(), 1))
				}
				inc = math.Max(a.current*(alpha-1), 1000)
			}
			newBps = math.Min(a.current+inc, limit)
		}
		a.lastChange = now
	case rcDecrease:
		dec := est * aimdBeta
		if dec > a.current && a.link.has {
			dec = aimdBeta * a.link.estimate * 1000
		}
		if dec < a.current {
			newBps = dec
		}
		if a.initialized && est < a.current {
			a.lastDecreaseBps = a.current - newBps
		}
		if est < a.link.lower() {
			a.link.reset()
		}
		a.initialized = true
		a.link.update(est, 0.05)
		a.state = rcHold
		a.lastChange = now
		a.lastDecrease = now
	}
	a.current = a.clamp(newBps)
}

// ---- delay-based estimator ----

const streamTimeout = 2 * time.Second

type delayResult struct {
	updated, probe, recovered bool
	target                    float64
	state                     Usage
}

type delayBased struct {
	ia        interArrival
	tl        trendline
	rate      aimd
	lastSeen  time.Time
	prevState Usage
}

func newDelayBased(minBps, maxBps float64) *delayBased {
	return &delayBased{tl: newTrendline(), rate: newAIMD(minBps, maxBps)}
}

// packetResult is one acknowledged packet.
type packetResult struct {
	send    time.Time     // our clock
	recv    time.Duration // receiver clock (feedback reference + deltas)
	size    int
	probeID int
	probe   probeMeta
	lost    bool
}

func (d *delayBased) incoming(results []packetResult, now time.Time, acked, probeBps float64) delayResult {
	recovered := false
	prev := d.tl.hypothesis
	n := 0
	for i := range results {
		r := &results[i]
		if r.lost {
			continue
		}
		n++
		if d.lastSeen.IsZero() || now.Sub(d.lastSeen) > streamTimeout {
			d.ia.reset()
			d.tl = newTrendline()
		}
		d.lastSeen = now
		sendD := time.Duration(r.send.UnixNano())
		sd, ad, _, ok := d.ia.compute(sendD, r.recv, now, r.size)
		if ok {
			d.tl.update(float64(ad)/1e6, float64(sd)/1e6, float64(r.recv)/1e6)
		}
		if prev == UsageUnderusing && d.tl.hypothesis == UsageNormal {
			recovered = true
		}
		prev = d.tl.hypothesis
	}
	if n == 0 {
		return delayResult{state: d.tl.hypothesis}
	}
	return d.maybeUpdate(now, acked, probeBps, recovered)
}

func (d *delayBased) maybeUpdate(now time.Time, acked, probeBps float64, recovered bool) delayResult {
	var res delayResult
	state := d.tl.hypothesis
	if state == UsageOverusing {
		if acked > 0 && d.rate.timeToReduceFurther(now, acked) {
			res.target = d.rate.update(state, acked, now)
			res.updated = d.rate.valid()
		} else if acked <= 0 && d.rate.valid() && d.rate.initialTimeToReduceFurther(now) {
			d.rate.setEstimate(d.rate.current/2, now)
			res.updated = true
			res.target = d.rate.current
		}
	} else if probeBps > 0 {
		res.probe, res.updated = true, true
		d.rate.setEstimate(probeBps, now)
		res.target = d.rate.current
	} else {
		res.target = d.rate.update(state, acked, now)
		res.updated = d.rate.valid()
		res.recovered = recovered
	}
	res.state = state
	d.prevState = state
	return res
}
