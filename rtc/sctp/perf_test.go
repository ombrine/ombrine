package sctp

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

// TestInterleavingAvoidsHeadOfLine: with I-DATA a small message on
// another stream overtakes a large one still being sent; without it, it
// waits behind the large message.
func TestInterleavingAvoidsHeadOfLine(t *testing.T) {
	for _, il := range []bool{false, true} {
		// 2 Mb/s: a 256 KiB message takes about a second.
		p := newPair(t, vnet.LinkConfig{Delay: 10 * time.Millisecond, BandwidthBps: 2_000_000, QueueBytes: 256 << 10}, 50,
			func(side int, c *Config) { c.EnableInterleaving = il })
		p.connect(t)
		_ = p.A.a.Send(1, 53, payload(1, 0, 262144), SendOptions{MaxRetransmits: -1})
		p.run(t, nil, 50*time.Millisecond)
		_ = p.A.a.Send(2, 51, payload(2, 0, 100), SendOptions{MaxRetransmits: -1})
		var order []uint16
		p.B.onEvent = func(ev Event) {
			if ev.Kind == EventMessage {
				order = append(order, ev.Stream)
			}
		}
		if err := p.run(t, func() bool { return len(order) == 2 }, time.Minute); err != nil {
			t.Fatal(err)
		}
		if il && order[0] != 2 || !il && order[0] != 1 {
			t.Fatalf("il=%v: delivery order %v", il, order)
		}
	}
}

// TestThroughput moves 100 MiB over an unimpaired link and reports the
// CPU-bound rate (wall clock) and the virtual-time rate.
func TestThroughput(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	for _, il := range []bool{false, true} {
		p := newPair(t, vnet.LinkConfig{Delay: 200 * time.Microsecond}, 51, func(side int, c *Config) { c.EnableInterleaving = il })
		p.A.check, p.B.check = false, false
		p.connect(t)
		const total = 100 << 20
		const size = 65536
		sent, got := 0, 0
		msg := make([]byte, size)
		p.A.onPoll = func(time.Time) {
			for sent < total {
				if p.A.a.Send(1, 53, msg, SendOptions{MaxRetransmits: -1}) != nil {
					return
				}
				sent += size
			}
		}
		p.B.onEvent = func(ev Event) {
			if ev.Kind == EventMessage {
				got += len(ev.Data)
			}
		}
		start, vstart := time.Now(), p.clk.Now()
		if err := p.run(t, func() bool { return got == total }, time.Hour); err != nil {
			t.Fatal(err)
		}
		wall, virt := time.Since(start), p.clk.Now().Sub(vstart)
		mbps := float64(total) * 8 / wall.Seconds() / 1e6
		t.Logf("il=%v: 100 MiB in %v wall (%.0f Mb/s CPU-bound, both ends on one core), %v virtual (%.0f Mb/s)",
			il, wall.Round(time.Millisecond), mbps, virt.Round(time.Millisecond), float64(total)*8/virt.Seconds()/1e6)
		if mbps < 50 {
			t.Errorf("throughput %.0f Mb/s below 50", mbps)
		}
	}
}

func BenchmarkTransfer(b *testing.B) {
	p := newPair(b, vnet.LinkConfig{Delay: 100 * time.Microsecond}, 52, nil)
	p.A.check, p.B.check = false, false
	p.connect(b)
	msg := make([]byte, 16384)
	got := 0
	p.B.onEvent = func(ev Event) {
		if ev.Kind == EventMessage {
			got++
		}
	}
	b.SetBytes(int64(len(msg)))
	b.ReportAllocs()
	b.ResetTimer()
	sent := 0
	p.A.onPoll = func(time.Time) {
		for sent < b.N && p.A.a.Send(1, 53, msg, SendOptions{MaxRetransmits: -1}) == nil {
			sent++
		}
	}
	if err := p.run(b, func() bool { return got == b.N }, 24*time.Hour); err != nil {
		b.Fatal(err)
	}
}
