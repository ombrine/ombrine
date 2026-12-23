// Package audiobuf holds the portable parts of the native audio output
// backends (platform/windows WASAPI, platform/darwin AudioQueue): the
// sample ring buffer that Write fills and the device thread drains, the
// timeline that maps a device clock (which also counts the silence a
// backend plays on underrun) to frames of real audio played, and small
// format helpers. Everything here is pure Go and tested on every OS.
package audiobuf

import (
	"math/bits"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// Latency bounds applied to AudioConfig.TargetLatency.
const (
	DefaultLatency = 100 * time.Millisecond
	MinLatency     = 20 * time.Millisecond
	MaxLatency     = 2 * time.Second
)

// ClampLatency returns the target latency to use for d (0 = default).
func ClampLatency(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return DefaultLatency
	case d < MinLatency:
		return MinLatency
	case d > MaxLatency:
		return MaxLatency
	}
	return d
}

// Frames converts a duration to a frame count at rate (rounded down, at
// least 1).
func Frames(d time.Duration, rate int) int {
	n := int(int64(d) * int64(rate) / int64(time.Second))
	return max(n, 1)
}

// Duration converts a frame count at rate to a duration.
func Duration(frames int64, rate int) time.Duration {
	if rate <= 0 || frames <= 0 {
		return 0
	}
	return time.Duration(frames * int64(time.Second) / int64(rate))
}

// ChannelMask returns the WAVE channel mask for c: c.ChannelMask when it
// names exactly c.Channels speakers within the 18 defined WAVE positions,
// otherwise the default for c.Channels.
func ChannelMask(c ptypes.AudioConfig) uint32 {
	m := c.ChannelMask
	if m != 0 && m < 1<<18 && bits.OnesCount32(m) == c.Channels {
		return m
	}
	return ptypes.DefaultChannelMask(c.Channels)
}

// ClockFrames converts a device clock reading pos in units of freq per
// second to frames at rate: pos*rate/freq without overflow (saturating).
func ClockFrames(pos, freq uint64, rate int) int64 {
	if freq == 0 || rate <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(pos, uint64(rate))
	if hi >= freq {
		return 1<<63 - 1
	}
	q, _ := bits.Div64(hi, lo, freq)
	if q > 1<<63-1 {
		return 1<<63 - 1
	}
	return int64(q)
}

// Ring is a bounded FIFO of interleaved float32 samples shared by the
// writer (AudioStream.Write, which blocks while it is full) and the
// device side (Read, which never blocks). It also carries the stream's
// terminal state: once closed, writers and waiters return its error.
type Ring struct {
	mu   sync.Mutex
	cond sync.Cond
	ch   int
	buf  []float32
	r, n int   // read index and filled length, in samples
	err  error // non-nil once closed
	done chan struct{}
}

// NewRing returns a ring holding frames frames of channels samples.
func NewRing(channels, frames int) *Ring {
	channels = max(channels, 1)
	frames = max(frames, 1)
	q := &Ring{ch: channels, buf: make([]float32, channels*frames), done: make(chan struct{})}
	q.cond.L = &q.mu
	return q
}

// Channels returns the number of interleaved channels.
func (q *Ring) Channels() int { return q.ch }

// Capacity returns the ring size in frames.
func (q *Ring) Capacity() int { return len(q.buf) / q.ch }

// Write appends p (a whole number of frames), blocking while the ring is
// full, until all of p is queued or the ring is closed. n counts samples
// consumed.
func (q *Ring) Write(p []float32) (n int, err error) {
	if len(p)%q.ch != 0 {
		return 0, ptypes.ErrAudioFormat
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.err != nil {
			return n, q.err
		}
		if n == len(p) {
			return n, nil
		}
		space := len(q.buf) - q.n
		if space == 0 {
			q.cond.Wait()
			continue
		}
		k := min(space, len(p)-n)
		w := q.r + q.n
		if w >= len(q.buf) {
			w -= len(q.buf)
		}
		c := copy(q.buf[w:], p[n:n+k])
		copy(q.buf, p[n+c:n+k])
		q.n += k
		n += k
	}
}

// Read moves up to len(dst) samples (rounded down to whole frames) into
// dst and returns the number of samples copied. It never blocks.
func (q *Ring) Read(dst []float32) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	k := min(q.n, len(dst)-len(dst)%q.ch)
	if k <= 0 {
		return 0
	}
	c := copy(dst[:k], q.buf[q.r:])
	copy(dst[c:k], q.buf)
	q.r += k
	if q.r >= len(q.buf) {
		q.r -= len(q.buf)
	}
	q.n -= k
	if q.n == 0 {
		q.r = 0
	}
	q.cond.Broadcast()
	return k
}

// Buffered returns the number of queued frames.
func (q *Ring) Buffered() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n / q.ch
}

// Writable returns the number of frames Write would accept without
// blocking (0 once closed).
func (q *Ring) Writable() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return 0
	}
	return (len(q.buf) - q.n) / q.ch
}

// Discard drops every queued sample and returns the number of frames
// dropped.
func (q *Ring) Discard() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := q.n / q.ch
	q.r, q.n = 0, 0
	q.cond.Broadcast()
	return n
}

// Close ends the ring with err (which must be non-nil): blocked and
// future writers and waiters return it and Done is closed. Only the
// first call has an effect; it reports whether this call closed the
// ring.
func (q *Ring) Close(err error) bool {
	if err == nil {
		err = ptypes.ErrAudioClosed
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return false
	}
	q.err = err
	close(q.done)
	q.cond.Broadcast()
	return true
}

// Err returns the error the ring was closed with, nil while open.
func (q *Ring) Err() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.err
}

// Done is closed when the ring is closed.
func (q *Ring) Done() <-chan struct{} { return q.done }

// WaitEmpty blocks until the ring holds no samples or is closed; it
// returns the close error, if any.
func (q *Ring) WaitEmpty() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.n > 0 && q.err == nil {
		q.cond.Wait()
	}
	return q.err
}

// maxSegs bounds the timeline's history; positions older than the kept
// history resolve to the oldest kept segment's start.
const maxSegs = 64

// seg is one submission run: real frames of audio followed by
// total-real frames of silence, starting at device frame start.
type seg struct {
	start, real, total int64
	realBase           int64 // real frames submitted before start
}

// Timeline maps device frame positions to real frames played. A backend
// calls Submit for every chunk it hands to the device (real audio first,
// then any silence padding it adds on underrun) and Played with the
// device's current position in the same frame units. Not goroutine-safe:
// callers serialise access (device thread or a mutex).
type Timeline struct {
	segs []seg
	pos  int64 // device frames submitted since the origin
	real int64 // real frames submitted, including those before Reset
	last int64 // last Played result (keeps Played monotonic)
}

// Submit records a chunk of total frames whose first real frames are
// audio and the rest silence.
func (t *Timeline) Submit(total, real int) {
	if total <= 0 {
		return
	}
	real = min(max(real, 0), total)
	if n := len(t.segs); n > 0 && real > 0 {
		if l := &t.segs[n-1]; l.real == l.total {
			l.real += int64(real)
			l.total += int64(total)
			t.pos += int64(total)
			t.real += int64(real)
			return
		}
	}
	if n := len(t.segs); n > 0 && real == 0 {
		// Silence after silence (or after a real run) extends the
		// previous segment's silent tail.
		l := &t.segs[n-1]
		l.total += int64(total)
		t.pos += int64(total)
		return
	}
	if len(t.segs) == maxSegs {
		copy(t.segs, t.segs[1:])
		t.segs = t.segs[:maxSegs-1]
	}
	t.segs = append(t.segs, seg{start: t.pos, real: int64(real), total: int64(total), realBase: t.real})
	t.pos += int64(total)
	t.real += int64(real)
}

// Played returns the number of real frames played when the device has
// consumed devPos frames since the origin. The result never decreases.
func (t *Timeline) Played(devPos int64) int64 {
	var p int64
	switch {
	case devPos >= t.pos:
		p = t.real
	case len(t.segs) == 0:
		p = t.real
	default:
		i := len(t.segs) - 1
		for i > 0 && t.segs[i].start > devPos {
			i--
		}
		s := t.segs[i]
		off := max(devPos-s.start, 0)
		p = s.realBase + min(off, s.real)
	}
	if p < t.last {
		p = t.last
	}
	t.last = p
	return p
}

// Reset starts a new origin (the device position restarted at 0, e.g.
// after IAudioClient::Reset) with played real frames played so far;
// submitted, unplayed frames are forgotten.
func (t *Timeline) Reset(played int64) {
	played = max(played, t.last)
	t.segs = t.segs[:0]
	t.pos = 0
	t.real = played
	t.last = played
}

// Submitted returns the device frames submitted since the origin.
func (t *Timeline) Submitted() int64 { return t.pos }

// SubmittedReal returns the total real frames submitted (monotonic).
func (t *Timeline) SubmittedReal() int64 { return t.real }
