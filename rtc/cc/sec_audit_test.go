package cc

import (
	"math"
	"testing"
	"time"
)

// TestSecREMBNoAbsSendTimeOverflow verifies that RemoteEstimator does not
// overflow int64 when unwrapping abs-send-time over long sessions or large
// forward jumps.
func TestSecREMBNoAbsSendTimeOverflow(t *testing.T) {
	r := NewRemoteEstimator(30_000, 5_000_000)
	now := time.Unix(1000, 0)
	var abs uint32
	// Advance abs-send-time by 0x7FFFFF (~32s) 1200 times so sendUnwrap > 1e10
	// (exceeding math.MaxInt64 / 1e9).
	for i := 0; i < 1200; i++ {
		r.OnPacket(now, abs, 1000, 1)
		abs = (abs + 0x7FFFFF) & 0xFFFFFF
		now = now.Add(5 * time.Millisecond)
	}
	// Now feed normal packets spaced by 20ms send time with 30ms arrival time.
	// Before the fix, send wrapped negative so interArrival dropped every packet
	// (leaving r.ia.cur.lastSystem stale); with the fix it keeps tracking.
	for i := 0; i < 30; i++ {
		abs = (abs + 5243) & 0xFFFFFF // +20ms in 6.18 fixed point
		now = now.Add(30 * time.Millisecond)
		r.OnPacket(now, abs, 1000, 1)
	}
	if !r.ia.cur.lastSystem.Equal(now) {
		t.Fatalf("RemoteEstimator blinded after abs-send-time overflow: lastSystem=%v, want %v", r.ia.cur.lastSystem, now)
	}
}

// TestSecAckRateNoNaNPropagation verifies that zero-byte acknowledged windows
// or extreme rate ratios cannot poison ackRate or Controller.Poll with NaN /
// math.MinInt64.
func TestSecAckRateNoNaNPropagation(t *testing.T) {
	a := newAckRate()
	// First window produces sample == 0 (sets a.estimate = 0).
	a.update(0, 0, false)
	a.update(ackInitialWindow, 0, false)
	// Second window divides by a.estimate (0) if unguarded.
	a.update(ackInitialWindow+ackWindow, 0, false)
	a.update(ackInitialWindow+2*ackWindow, 1200, false)
	if math.IsNaN(a.estimate) || math.IsInf(a.estimate, 0) {
		t.Fatalf("ackRate.estimate poisoned: %v", a.estimate)
	}

	// Verify aimd.clamp and lossBased.setTarget also reject NaN.
	d := newAIMD(30_000, 2_000_000)
	if v := d.clamp(math.NaN()); math.IsNaN(v) || v < 30_000 {
		t.Fatalf("aimd.clamp leaked NaN: %v", v)
	}
	lb := newLossBased(300_000, 30_000, 2_000_000)
	lb.setTarget(math.NaN())
	if math.IsNaN(lb.current) || lb.current < 30_000 {
		t.Fatalf("lossBased.setTarget leaked NaN: %v", lb.current)
	}
}
