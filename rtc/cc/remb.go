package cc

import (
	"time"

	"browser/rtc/rtp"
)

// Receive-side estimation for peers without transport-cc: the
// abs-send-time extension gives the send times, the same inter-arrival /
// trendline / AIMD chain estimates the bottleneck, and the result goes back
// as REMB (once a second, or at once when it drops by more than 3 %, as
// libwebrtc's RemoteBitrateEstimatorAbsSendTime and RembThrottler do).

const (
	rembInterval      = time.Second
	rembMinInterval   = 200 * time.Millisecond
	rembDecreaseFrac  = 0.97
	rembRateWindow    = time.Second
	rembMaxSSRCs      = 16
	rembStreamTimeout = 2 * time.Second
)

// rateCounter measures a byte rate over a sliding window with 50 ms
// buckets (bounded memory).
type rateCounter struct {
	buckets [20]int
	start   time.Time // start of bucket 0's slot
	idx     int
	total   int
	began   time.Time
}

func (r *rateCounter) add(now time.Time, bytes int) {
	r.advance(now)
	r.buckets[r.idx] += bytes
	r.total += bytes
}

func (r *rateCounter) advance(now time.Time) {
	const slot = rembRateWindow / 20
	if r.start.IsZero() {
		r.start = now
		r.began = now
		return
	}
	for now.Sub(r.start) >= slot {
		r.start = r.start.Add(slot)
		r.idx = (r.idx + 1) % len(r.buckets)
		r.total -= r.buckets[r.idx]
		r.buckets[r.idx] = 0
		if now.Sub(r.start) > rembRateWindow {
			// Long gap: reset.
			r.buckets = [20]int{}
			r.total = 0
			r.start = now
		}
	}
}

func (r *rateCounter) bps(now time.Time) float64 {
	r.advance(now)
	span := now.Sub(r.began)
	if span < rembRateWindow/2 {
		return 0
	}
	if span > rembRateWindow {
		span = rembRateWindow
	}
	return float64(r.total) * 8 / span.Seconds()
}

// RemoteEstimator is the receive-side estimator (REMB generation).
type RemoteEstimator struct {
	minBps, maxBps float64
	ia             interArrival
	tl             trendline
	rate           aimd
	incoming       rateCounter
	sendUnwrap     int64
	lastAbs        uint32
	haveAbs        bool
	lastPacket     time.Time
	ssrcs          []uint32
	lastREMB       time.Time
	lastSentBps    float64
	estimate       float64
}

// NewRemoteEstimator creates a receive-side estimator.
func NewRemoteEstimator(minBps, maxBps int64) *RemoteEstimator {
	if minBps <= 0 {
		minBps = DefaultMinBps
	}
	if maxBps <= 0 {
		maxBps = 20_000_000
	}
	r := &RemoteEstimator{minBps: float64(minBps), maxBps: float64(maxBps), tl: newTrendline(), rate: newAIMD(float64(minBps), float64(maxBps))}
	return r
}

// SetRTT updates the round-trip time used by the rate control.
func (r *RemoteEstimator) SetRTT(rtt time.Duration) {
	if rtt > 0 {
		r.rate.rtt = rtt
	}
}

// OnPacket records an arriving packet with its abs-send-time value.
func (r *RemoteEstimator) OnPacket(now time.Time, absSendTime uint32, size int, ssrc uint32) {
	absSendTime &= 0xFFFFFF
	if r.lastPacket.IsZero() || now.Sub(r.lastPacket) > rembStreamTimeout {
		r.ia.reset()
		r.tl = newTrendline()
		r.haveAbs = false
		r.ssrcs = r.ssrcs[:0]
	}
	r.lastPacket = now
	known := false
	for _, s := range r.ssrcs {
		if s == ssrc {
			known = true
		}
	}
	if !known && len(r.ssrcs) < rembMaxSSRCs {
		r.ssrcs = append(r.ssrcs, ssrc)
	}
	if !r.haveAbs {
		r.haveAbs = true
		r.sendUnwrap = int64(absSendTime)
	} else {
		d := int64(absSendTime-r.lastAbs) & 0xFFFFFF
		if d >= 1<<23 {
			d -= 1 << 24
		}
		r.sendUnwrap += d
	}
	r.lastAbs = absSendTime
	r.incoming.add(now, size)
	// Split whole seconds and fractional ticks so sendUnwrap*1e9 never overflows int64.
	send := time.Duration((r.sendUnwrap>>18)*int64(time.Second) + ((r.sendUnwrap&0x3FFFF)*int64(time.Second))>>18)
	arr := time.Duration(now.UnixNano())
	sd, ad, _, ok := r.ia.compute(send, arr, now, size)
	prev := r.tl.hypothesis
	if ok {
		r.tl.update(float64(ad)/1e6, float64(sd)/1e6, float64(arr)/1e6)
	}
	incoming := r.incoming.bps(now)
	if incoming <= 0 {
		return
	}
	if !r.rate.valid() && r.tl.hypothesis != UsageOverusing {
		r.rate.update(r.tl.hypothesis, incoming, now)
		if r.rate.valid() {
			r.estimate = r.rate.current
		}
		return
	}
	if r.tl.hypothesis == UsageOverusing {
		if prev != UsageOverusing || r.rate.timeToReduceFurther(now, incoming) {
			r.estimate = r.rate.update(UsageOverusing, incoming, now)
		}
		return
	}
	r.estimate = r.rate.update(r.tl.hypothesis, incoming, now)
}

// Estimate returns the current estimate (0 before one exists).
func (r *RemoteEstimator) Estimate() float64 { return r.estimate }

// Poll reports whether a REMB is due, with its bitrate and the SSRCs it
// applies to (the slice is the estimator's: copy to keep).
func (r *RemoteEstimator) Poll(now time.Time) (bps uint64, ssrcs []uint32, send bool, next time.Time) {
	next = now.Add(rembMinInterval)
	if r.estimate <= 0 || len(r.ssrcs) == 0 {
		return 0, nil, false, next
	}
	since := now.Sub(r.lastREMB)
	due := r.lastREMB.IsZero() || since >= rembInterval ||
		(since >= rembMinInterval && r.estimate < rembDecreaseFrac*r.lastSentBps)
	if !due {
		return 0, nil, false, next
	}
	r.lastREMB = now
	r.lastSentBps = r.estimate
	return uint64(r.estimate), r.ssrcs, true, next
}

// AbsSendTimeAt returns the abs-send-time value for a send time (helper
// for senders: rtp.AbsSendTime of the time since an epoch).
func AbsSendTimeAt(now, epoch time.Time) uint32 { return rtp.AbsSendTime(now.Sub(epoch)) }
