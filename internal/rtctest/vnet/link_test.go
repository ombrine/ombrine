package vnet

import (
	"math"
	"testing"
	"time"
)

func within(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.4f, want %.4f +- %.4f", name, got, want, tol)
	}
}

func TestHopLossDuplicate(t *testing.T) {
	c := NewClock(time.Time{})
	h := NewHop(c, LinkConfig{Delay: 10 * time.Millisecond, Loss: 0.1, Duplicate: 0.05}, 42)
	delivered := 0
	const n = 10000
	for i := 0; i < n; i++ {
		h.Send(100, func() { delivered++ })
		c.Advance(time.Millisecond)
	}
	c.Advance(time.Second)
	s := h.Stats()
	within(t, "loss", float64(s.Lost)/n, 0.1, 0.01)
	within(t, "dup", float64(s.Duplicated)/float64(n-s.Lost), 0.05, 0.01)
	if uint64(delivered) != s.Delivered || s.Delivered != n-s.Lost+s.Duplicated {
		t.Fatalf("delivered %d stats %+v", delivered, s)
	}
	if s.Sent != n || s.Bytes != 100*s.Delivered {
		t.Fatalf("stats %+v", s)
	}
}

func TestHopJitterAndReorder(t *testing.T) {
	c := NewClock(time.Time{})
	h := NewHop(c, LinkConfig{Delay: 20 * time.Millisecond, Jitter: 10 * time.Millisecond}, 7)
	const n = 10000
	var sum time.Duration
	minD, maxD := time.Hour, time.Duration(0)
	for i := 0; i < n; i++ {
		sent := c.Now()
		h.Send(10, func() {
			d := c.Now().Sub(sent)
			sum += d
			minD, maxD = min(minD, d), max(maxD, d)
		})
		c.Advance(time.Millisecond)
	}
	c.Advance(time.Second)
	if minD < 20*time.Millisecond || maxD >= 30*time.Millisecond {
		t.Fatalf("delay range [%v, %v]", minD, maxD)
	}
	within(t, "mean delay ms", float64(sum)/n/1e6, 25, 0.3)

	// Explicit reordering: about 10 % of packets held back 10 ms.
	c2 := NewClock(time.Time{})
	r := NewHop(c2, LinkConfig{Delay: 5 * time.Millisecond, Reorder: 0.1, ReorderDelay: 10 * time.Millisecond}, 9)
	last, late := -1, 0
	var arrivals []int
	for i := 0; i < n; i++ {
		i := i
		r.Send(10, func() {
			arrivals = append(arrivals, i)
			if i < last {
				late++
			}
			last = max(last, i)
		})
		c2.Advance(time.Millisecond)
	}
	c2.Advance(time.Second)
	if len(arrivals) != n {
		t.Fatalf("arrivals %d", len(arrivals))
	}
	within(t, "late fraction", float64(late)/n, 0.1, 0.015)
}

func TestHopBandwidthQueue(t *testing.T) {
	const capBps = 1_000_000
	run := func(offeredBps int) (rate float64, s LinkStats) {
		c := NewClock(time.Time{})
		h := NewHop(c, LinkConfig{Delay: 10 * time.Millisecond, BandwidthBps: capBps, QueueBytes: 64 << 10}, 1)
		var bytes int
		start := Epoch.Add(time.Second)
		end := Epoch.Add(10 * time.Second)
		interval := time.Duration(int64(1000*8) * int64(time.Second) / int64(offeredBps))
		for c.Now().Before(Epoch.Add(11 * time.Second)) {
			h.Send(1000, func() {
				if now := c.Now(); !now.Before(start) && now.Before(end) {
					bytes += 1000
				}
			})
			c.Advance(interval)
		}
		c.Advance(time.Second)
		return float64(bytes*8) / 9, h.Stats()
	}
	rate, s := run(2 * capBps)
	within(t, "overdriven throughput / cap", rate/capBps, 1, 0.02)
	if s.QueueDropped == 0 {
		t.Fatal("no drop-tail drops when overdriven")
	}
	rate, s = run(capBps / 2)
	within(t, "underdriven throughput / offered", rate/(capBps/2), 1, 0.02)
	if s.QueueDropped != 0 {
		t.Fatalf("queue drops when underdriven: %+v", s)
	}
}

func TestHopMTU(t *testing.T) {
	c := NewClock(time.Time{})
	h := NewHop(c, LinkConfig{MTU: 1200}, 1)
	n := 0
	if h.Send(1300, func() { n++ }) {
		t.Fatal("oversized datagram accepted")
	}
	if !h.Send(1200, func() { n++ }) {
		t.Fatal("MTU-sized datagram dropped")
	}
	c.Advance(time.Millisecond)
	if n != 1 || h.Stats().MTUDropped != 1 {
		t.Fatalf("n=%d stats %+v", n, h.Stats())
	}
}
