package neteq

import "time"

// Delay estimation (NetEq's DelayManager, relative-arrival-delay flavour).
//
// Every primary packet gives an offset off = arrival - ts/48 kHz. The
// fastest packet of the last minWindow defines the reference (minimum
// offset): it is the network's base delay plus the sender/receiver clock
// offset, both unknown and irrelevant. A packet's relative delay is
// off - min, i.e. how much later than the fastest packet it arrived. The
// histogram of relative delays (bucketWidth buckets, exponential
// forgetting) gives the quantile the jitter buffer must absorb.

const (
	bucketWidth   = 5 * time.Millisecond
	numBuckets    = 400 // 2 s of relative delay; larger values land in the last bucket
	forgetFactor  = 0.997
	delayQuantile = 0.95
	minWindow     = 4 * time.Second
	minDequeCap   = 2048 // entries in the sliding-minimum deque (> minWindow / 2.5 ms)
)

type offSample struct {
	at  time.Time
	off int64 // ns
}

type delayManager struct {
	epoch    time.Time
	hasEpoch bool
	hist     [numBuckets]float64
	n        int

	// Sliding minimum over minWindow: a monotonic deque in a ring.
	dq         [minDequeCap]offSample
	head, size int

	lastRel time.Duration
}

func (d *delayManager) reset() {
	*d = delayManager{}
}

// tsNanos converts a 48 kHz sample position to nanoseconds.
func tsNanos(ts int64) int64 { return ts * 62500 / 3 }

// update records a packet that arrived at at with 48 kHz timestamp ts and
// returns its relative delay.
func (d *delayManager) update(at time.Time, ts int64) time.Duration {
	if !d.hasEpoch {
		d.epoch, d.hasEpoch = at, true
	}
	off := int64(at.Sub(d.epoch)) - tsNanos(ts)
	// Expire old minima.
	for d.size > 0 && at.Sub(d.dq[d.head].at) > minWindow {
		d.head = (d.head + 1) % minDequeCap
		d.size--
	}
	// Pop larger-or-equal offsets from the back.
	for d.size > 0 {
		back := (d.head + d.size - 1) % minDequeCap
		if d.dq[back].off < off {
			break
		}
		d.size--
	}
	if d.size == minDequeCap { // cannot happen with sane packet rates; drop the oldest
		d.head = (d.head + 1) % minDequeCap
		d.size--
	}
	d.dq[(d.head+d.size)%minDequeCap] = offSample{at, off}
	d.size++

	rel := time.Duration(off - d.dq[d.head].off)
	d.lastRel = rel
	b := int(rel / bucketWidth)
	if b >= numBuckets {
		b = numBuckets - 1
	}
	if b < 0 {
		b = 0
	}
	d.n++
	f := forgetFactor
	if start := 1 - 1/float64(d.n); start < f {
		f = start
	}
	for i := range d.hist {
		d.hist[i] *= f
	}
	d.hist[b] += 1 - f
	return rel
}

// minOffset returns the reference offset (ns since epoch) and whether one
// exists.
func (d *delayManager) minOffset() (int64, bool) {
	if d.size == 0 {
		return 0, false
	}
	return d.dq[d.head].off, true
}

// expectedArrival returns when a packet with 48 kHz timestamp ts would
// arrive at the fastest observed network delay.
func (d *delayManager) expectedArrival(ts int64) (time.Time, bool) {
	m, ok := d.minOffset()
	if !ok {
		return time.Time{}, false
	}
	return d.epoch.Add(time.Duration(m + tsNanos(ts))), true
}

// quantile returns the delayQuantile of the relative delay histogram (the
// upper edge of the bucket that reaches it).
func (d *delayManager) quantile() time.Duration {
	if d.n == 0 {
		return 0
	}
	var sum float64
	for i, p := range d.hist {
		sum += p
		if sum >= delayQuantile {
			return time.Duration(i+1) * bucketWidth
		}
	}
	return numBuckets * bucketWidth
}
