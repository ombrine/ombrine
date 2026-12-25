package vjb

import (
	"math"
	"time"
)

// Timing: frame arrival jitter, decode time and render time (libwebrtc's
// VCMTiming and jitter estimator, simplified to percentiles).
//
// Each complete frame without retransmitted packets gives an offset
// arrival - ts/clock; the minimum over minWindow is the reference (the
// fastest frame). A frame's relative delay is its offset above that
// minimum; the jitter estimate is the 97th percentile of the last
// histFrames relative delays (1 ms buckets). The target playout delay is
// jitter + decode time (95th percentile of reported decode durations) +
// render delay, bounded by the playout-delay extension, plus the lip-sync
// offset. The applied delay moves toward the target by at most
// maxDelayChangePerSecond, so rendering stays smooth.

const (
	histFrames              = 300
	jitterPercentile        = 97
	histBuckets             = 1000 // 1 ms each; larger delays land in the last
	minWindow               = 10 * time.Second
	minDequeCap             = 1024
	decodeSamples           = 64
	defaultDecodeTime       = 5 * time.Millisecond
	defaultRenderDelay      = 10 * time.Millisecond
	maxDelayChangePerSecond = 100 * time.Millisecond
	maxTargetDelay          = 10 * time.Second
)

type offSample struct {
	at  time.Time
	off int64
}

type timing struct {
	clock    int64 // RTP clock rate
	epoch    time.Time
	baseTS   int64
	hasEpoch bool

	dq         [minDequeCap]offSample
	head, size int

	ring [histFrames]uint16
	rn   int
	rpos int
	hist [histBuckets]uint16
	dec  [decodeSamples]time.Duration
	dn   int
	dpos int

	renderDelay time.Duration
	minPlayout  time.Duration // playout-delay extension (-1: unset)
	maxPlayout  time.Duration
	syncOffset  time.Duration
	current     time.Duration // applied delay
	lastUpdate  time.Time
	haveCurrent bool
}

func (t *timing) init(clock int, renderDelay time.Duration) {
	t.clock = int64(clock)
	t.renderDelay = renderDelay
	t.minPlayout, t.maxPlayout = -1, -1
}

func (t *timing) tsNanos(ts int64) int64 {
	// Split quotient and remainder and saturate on extreme values so signed
	// int64 arithmetic never overflows or wraps back positive.
	const (
		sec     = int64(time.Second)
		maxSecs = math.MaxInt64 / sec
		minSecs = math.MinInt64 / sec
	)
	q := ts / t.clock
	r := ts % t.clock
	if q > maxSecs {
		return math.MaxInt64
	}
	if q < minSecs {
		return math.MinInt64
	}
	hi := q * sec
	lo := r * sec / t.clock
	if lo > 0 && hi > math.MaxInt64-lo {
		return math.MaxInt64
	}
	if lo < 0 && hi < math.MinInt64-lo {
		return math.MinInt64
	}
	return hi + lo
}

func (t *timing) timingDelta(ts int64) (int64, bool) {
	maxDelta := (math.MaxInt64 / 4 / int64(time.Second)) * t.clock
	dt := ts - t.baseTS
	if (ts > t.baseTS && dt < 0) || (ts < t.baseTS && dt > 0) || dt > maxDelta || dt < -maxDelta {
		return 0, false
	}
	return dt, true
}

// onFrame records a complete frame's arrival.
func (t *timing) onFrame(at time.Time, ts int64, retransmitted bool) {
	if !t.hasEpoch {
		t.epoch, t.baseTS, t.hasEpoch = at, ts, true
	} else if _, ok := t.timingDelta(ts); !ok {
		t.epoch, t.baseTS = at, ts
		t.head, t.size = 0, 0
	}
	off := int64(at.Sub(t.epoch)) - t.tsNanos(ts-t.baseTS)
	for t.size > 0 && at.Sub(t.dq[t.head].at) > minWindow {
		t.head = (t.head + 1) % minDequeCap
		t.size--
	}
	for t.size > 0 {
		back := (t.head + t.size - 1) % minDequeCap
		if t.dq[back].off < off {
			break
		}
		t.size--
	}
	if t.size == minDequeCap {
		t.head = (t.head + 1) % minDequeCap
		t.size--
	}
	t.dq[(t.head+t.size)%minDequeCap] = offSample{at, off}
	t.size++
	if retransmitted {
		return // NACK round trips are not network jitter
	}
	rel := (off - t.dq[t.head].off) / int64(time.Millisecond)
	b := uint16(min(max(rel, 0), histBuckets-1))
	if t.rn == histFrames {
		t.hist[t.ring[t.rpos]]--
	} else {
		t.rn++
	}
	t.ring[t.rpos] = b
	t.hist[b]++
	t.rpos = (t.rpos + 1) % histFrames
}

// jitter returns the 97th percentile of relative frame delay.
func (t *timing) jitter() time.Duration {
	if t.rn == 0 {
		return 0
	}
	want := (t.rn*jitterPercentile + 99) / 100
	n := 0
	for i, c := range t.hist {
		n += int(c)
		if n >= want {
			return time.Duration(i+1) * time.Millisecond
		}
	}
	return histBuckets * time.Millisecond
}

func (t *timing) addDecodeTime(d time.Duration) {
	if d < 0 || d > 10*time.Second {
		return
	}
	t.dec[t.dpos] = d
	t.dpos = (t.dpos + 1) % decodeSamples
	t.dn = min(t.dn+1, decodeSamples)
}

// decodeTime returns the 95th percentile of the recent decode durations.
func (t *timing) decodeTime() time.Duration {
	if t.dn == 0 {
		return defaultDecodeTime
	}
	var tmp [decodeSamples]time.Duration
	copy(tmp[:], t.dec[:t.dn])
	s := tmp[:t.dn]
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s[min(len(s)-1, len(s)*95/100)]
}

// target returns the delay the stream should have.
func (t *timing) target() time.Duration {
	d := t.jitter() + t.decodeTime() + t.renderDelay
	if t.minPlayout >= 0 {
		d = max(d, t.minPlayout)
	}
	if t.maxPlayout >= 0 {
		d = min(d, t.maxPlayout)
	}
	return min(d+t.syncOffset, maxTargetDelay)
}

// update moves the applied delay toward the target.
func (t *timing) update(now time.Time) time.Duration {
	tg := t.target()
	if !t.haveCurrent {
		t.current, t.lastUpdate, t.haveCurrent = tg, now, true
		return t.current
	}
	el := now.Sub(t.lastUpdate)
	if el < 0 {
		el = 0
	}
	t.lastUpdate = now
	step := time.Duration(int64(el) * int64(maxDelayChangePerSecond) / int64(time.Second))
	switch {
	case tg > t.current:
		t.current = min(tg, t.current+step)
	case tg < t.current:
		t.current = max(tg, t.current-step)
	}
	return t.current
}

// expected returns when a frame with timestamp ts arrives at the fastest
// observed delay.
func (t *timing) expected(ts int64) (time.Time, bool) {
	if t.size == 0 {
		return time.Time{}, false
	}
	dt, ok := t.timingDelta(ts)
	if !ok {
		return time.Time{}, false
	}
	return t.epoch.Add(time.Duration(t.dq[t.head].off + t.tsNanos(dt))), true
}

// renderTime returns when a frame with timestamp ts should be shown.
func (t *timing) renderTime(now time.Time, ts int64) time.Time {
	if t.maxPlayout == 0 {
		return now // playout-delay max 0: render as soon as decoded
	}
	exp, ok := t.expected(ts)
	if !ok {
		return now
	}
	rt := exp.Add(t.current)
	// Clamp renderTime relative to now so hostile or discontinuous RTP
	// timestamp jumps cannot stall playout hours in the future.
	if maxAt := now.Add(maxTargetDelay); rt.After(maxAt) {
		return maxAt
	}
	return rt
}
