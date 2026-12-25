package vjb

import (
	"math"
	"testing"
	"time"

	"browser/rtc/rtp"
)

// TestSecTimestampNoInt64OverflowAndRenderClamped verifies that large
// unwrapped RTP timestamps (reachable in 5 packets via 0x7FFFFFFF jumps) do
// not overflow int64 in tsNanos/PTS/span and cannot wedge renderTime hours in
// the future.
func TestSecTimestampNoInt64OverflowAndRenderClamped(t *testing.T) {
	s := New(Config{Depacketizer: testDepacketizer{}, ClockRate: 90000})
	now := time.Unix(1000, 0)

	// Advance 32-bit RTP timestamp by 0x7FFFFFFF per frame so unwrapped ts
	// exceeds math.MaxInt64 / 1e9 (~9.22e9) in 5 frames; drain each frame as
	// it arrives so MaxFrameBufferDuration does not flush the stream.
	var ts uint32 = 1000
	delivered := 0
	for i := uint16(1); i <= 6; i++ {
		p := []byte{1 | 2 | 4, 0, 0, 0, 0, 0xaa} // start|end|key
		h := rtp.Header{SequenceNumber: i, Timestamp: ts, Marker: true}
		s.Insert(now, &h, p, false)
		for step := 0; step < 30; step++ {
			f, wait := s.NextFrame(now)
			if f != nil {
				delivered++
				if f.Sample.PTS < 0 {
					t.Fatalf("frame %d has negative wrapped PTS: %v", delivered, f.Sample.PTS)
				}
				if f.RenderTime.Sub(now) > maxTargetDelay+time.Second {
					t.Fatalf("frame %d RenderTime too far in future: %v ahead", delivered, f.RenderTime.Sub(now))
				}
				break
			}
			if wait > maxTargetDelay+time.Second {
				t.Fatalf("NextFrame wait unbounded: %v", wait)
			}
			now = now.Add(min(wait, 200*time.Millisecond))
		}
		ts += 0x7FFFFFFF
		now = now.Add(33 * time.Millisecond)
	}
	if delivered < 6 {
		t.Fatalf("only %d of 6 frames delivered (jitter buffer stalled after timestamp jump)", delivered)
	}
}

// TestSecTsNanosSaturatesAndNoDoubleWrap verifies that tsNanos saturates rather
// than overflowing signed int64 even under sustained timestamp jumps exceeding
// math.MaxInt64/1e9 seconds (which previously wrapped negative and then back to
// a small positive span bypassing MaxFrameBufferDuration).
func TestSecTsNanosSaturatesAndNoDoubleWrap(t *testing.T) {
	var tm timing
	tm.init(90000, defaultRenderDelay)

	const maxSecs = math.MaxInt64 / int64(time.Second)
	singleWrapTS := (maxSecs + 100) * 90000
	if got := tm.tsNanos(singleWrapTS); got != math.MaxInt64 {
		t.Fatalf("tsNanos(singleWrapTS) = %d, want math.MaxInt64", got)
	}
	// Double wrap previously overflowed 2^64 back into a small positive int64.
	doubleWrapTS := (2*maxSecs + 10) * 90000
	if got := tm.tsNanos(doubleWrapTS); got != math.MaxInt64 {
		t.Fatalf("tsNanos(doubleWrapTS) = %d, want math.MaxInt64", got)
	}
	if got := tm.tsNanos(math.MaxInt64); got != math.MaxInt64 {
		t.Fatalf("tsNanos(MaxInt64) = %d, want math.MaxInt64", got)
	}
	if got := tm.tsNanos(math.MinInt64); got != math.MinInt64 {
		t.Fatalf("tsNanos(MinInt64) = %d, want math.MinInt64", got)
	}

	// Verify Stream.assembleLocked flushes instead of accepting a huge double-wrapped
	// timestamp span between two buffered frames.
	s := New(Config{Depacketizer: testDepacketizer{}, ClockRate: 90000})
	now := time.Unix(1000, 0)
	p := []byte{1 | 2 | 4, 0, 0, 0, 0, 0xaa} // start|end|key
	h1 := rtp.Header{SequenceNumber: 1, Timestamp: 1000, Marker: true}
	s.Insert(now, &h1, p, false)
	// Fast-forward tsU to simulate ~773k crafted 0x7FFFFFFF timestamp jumps so
	// maxTS - minTS crosses 2*maxSecs*90000.
	s.mu.Lock()
	s.tsU.last = doubleWrapTS
	s.mu.Unlock()
	h2 := rtp.Header{SequenceNumber: 2, Timestamp: uint32(doubleWrapTS + 3000), Marker: true}
	s.Insert(now.Add(33*time.Millisecond), &h2, p, false)
	if st := s.Stats(); st.BufferFlushes == 0 {
		t.Fatalf("double-wrapped timestamp span bypassed MaxFrameBufferDuration without flushing")
	}
}
