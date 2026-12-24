package cc

import (
	"math"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/rtc/rtcp"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestPacerPriorities(t *testing.T) {
	p := NewPacer(PacerConfig{})
	p.SetRates(1_000_000, 0)
	now := t0
	p.Enqueue(now, PacedPacket{Priority: PriorityVideo, Size: 1000, Ref: "v1"})
	p.Enqueue(now, PacedPacket{Priority: PriorityFEC, Size: 1000, Ref: "f1"})
	p.Enqueue(now, PacedPacket{Priority: PriorityRetransmission, Size: 1000, Ref: "r1"})
	p.Enqueue(now, PacedPacket{Priority: PriorityVideo, Size: 1000, Ref: "v2"})
	p.Enqueue(now, PacedPacket{Priority: PriorityAudio, Size: 100, Ref: "a1"})
	var order []string
	for i := 0; i < 50 && len(order) < 5; i++ {
		out, _ := p.Pop(now)
		for _, s := range out {
			order = append(order, s.Packet.Ref.(string))
		}
		now = now.Add(5 * time.Millisecond)
	}
	want := []string{"a1", "r1", "v1", "v2", "f1"}
	for i := range want {
		if i >= len(order) || order[i] != want[i] {
			t.Fatalf("order %v want %v", order, want)
		}
	}
}

func TestPacerRate(t *testing.T) {
	p := NewPacer(PacerConfig{})
	p.SetRates(800_000, 0) // 100 kB/s
	now := t0
	for i := 0; i < 200; i++ {
		p.Enqueue(now, PacedPacket{Priority: PriorityVideo, Size: 1000})
	}
	sent := 0
	for el := time.Duration(0); el < time.Second; el += time.Millisecond {
		out, _ := p.Pop(now.Add(el))
		for _, s := range out {
			sent += s.Packet.Size
		}
	}
	// 1 s at 100 kB/s, plus one 5 ms burst and a packet.
	if sent < 95_000 || sent > 100_000+500+1000 {
		t.Fatalf("sent %d bytes in 1 s at 100 kB/s", sent)
	}
}

func TestPacerQueueTimeLimit(t *testing.T) {
	p := NewPacer(PacerConfig{MaxQueueTime: 500 * time.Millisecond})
	p.SetRates(80_000, 0) // 10 kB/s: 200 kB would take 20 s
	now := t0
	for i := 0; i < 200; i++ {
		p.Enqueue(now, PacedPacket{Priority: PriorityVideo, Size: 1000})
	}
	el := time.Duration(0)
	for ; el < 2*time.Second; el += time.Millisecond {
		p.Pop(now.Add(el))
		if n, _ := p.QueueSize(); n == 0 {
			break
		}
	}
	if el > 600*time.Millisecond {
		t.Fatalf("queue drained after %v, limit 500 ms", el)
	}
}

func TestPacerQueueCap(t *testing.T) {
	p := NewPacer(PacerConfig{MaxQueuePackets: 10})
	p.SetRates(0, 0)
	for i := 0; i < 10; i++ {
		p.Enqueue(t0, PacedPacket{Priority: PriorityVideo, Size: 1000})
	}
	if !p.Enqueue(t0, PacedPacket{Priority: PriorityAudio, Size: 100}) {
		t.Fatal("audio refused while video could be dropped")
	}
	if n, _ := p.QueueSize(); n != 10 || p.Dropped != 1 {
		t.Fatalf("queue %d dropped %d", n, p.Dropped)
	}
	for i := 0; i < 9; i++ {
		p.Enqueue(t0, PacedPacket{Priority: PriorityAudio, Size: 100})
	}
	if p.Enqueue(t0, PacedPacket{Priority: PriorityVideo, Size: 100}) {
		t.Fatal("video accepted into a queue full of audio")
	}
}

func TestPacerProbe(t *testing.T) {
	p := NewPacer(PacerConfig{})
	p.SetRates(300_000, 0)
	now := t0
	pr := Probe{ID: 7, Bps: 2_000_000, Duration: 15 * time.Millisecond}
	p.AddProbe(now, pr)
	var probeBytes, padding int
	var first, last time.Time
	for el := time.Duration(0); el < 200*time.Millisecond; el += time.Millisecond {
		out, _ := p.Pop(now.Add(el))
		for _, s := range out {
			if s.Info.ProbeID == 7 {
				if first.IsZero() {
					first = now.Add(el)
				}
				last = now.Add(el)
				probeBytes += s.Packet.Size
				if s.Info.Padding {
					padding++
				}
			}
		}
	}
	if probeBytes < pr.MinBytes() || padding == 0 {
		t.Fatalf("probe sent %d bytes (min %d), padding packets %d", probeBytes, pr.MinBytes(), padding)
	}
	rate := float64(probeBytes) * 8 / math.Max(last.Sub(first).Seconds(), 0.001)
	if rate < 1_000_000 || rate > 4_000_000 {
		t.Fatalf("probe rate %.0f, target 2M", rate)
	}
	if p.Probing() {
		t.Fatal("probe cluster not finished")
	}
}

func TestFeedbackGenerator(t *testing.T) {
	g := NewFeedbackGenerator(1, 2)
	now := t0
	arrive := []struct {
		seq uint16
		dt  time.Duration
	}{{65534, 0}, {65535, time.Millisecond}, {1, 3 * time.Millisecond}, {2, 10 * time.Second}}
	for _, a := range arrive {
		g.OnPacket(now.Add(a.dt), a.seq)
	}
	fbs, _ := g.Poll(now.Add(10 * time.Second))
	var got []rtcp.TransportCCPacket
	for _, fb := range fbs {
		b, err := rtcp.Marshal(nil, fb)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > 1200 {
			t.Fatalf("feedback %d bytes", len(b))
		}
		got = append(got, fb.Received...)
	}
	// 65534, 65535, 0 (lost), 1, 2 — the 10 s gap splits the packets.
	if len(got) != 5 || got[2].Received || !got[3].Received || got[0].Seq != 65534 || got[4].Seq != 2 || len(fbs) != 2 {
		t.Fatalf("%d feedback packets: %+v", len(fbs), got)
	}
	// A late packet is reported again (with what follows it).
	g = NewFeedbackGenerator(1, 2)
	g.OnPacket(now, 10)
	g.OnPacket(now.Add(time.Millisecond), 11)
	g.OnPacket(now.Add(2*time.Millisecond), 13)
	fbs, _ = g.Poll(now.Add(100 * time.Millisecond))
	if len(fbs) != 1 || len(fbs[0].Received) != 4 || fbs[0].Received[2].Received {
		t.Fatalf("%+v", fbs)
	}
	g.OnPacket(now.Add(110*time.Millisecond), 12)
	g.OnPacket(now.Add(111*time.Millisecond), 15)
	fbs, _ = g.Poll(now.Add(250 * time.Millisecond))
	if len(fbs) != 1 || fbs[0].BaseSeq != 12 || len(fbs[0].Received) != 4 || !fbs[0].Received[0].Received ||
		fbs[0].Received[2].Received || !fbs[0].Received[3].Received {
		t.Fatalf("%+v", fbs[0])
	}
}

func TestFeedbackGeneratorInterval(t *testing.T) {
	g := NewFeedbackGenerator(1, 2)
	g.SetBitrate(50_000)
	if g.interval != fbMaxInterval {
		t.Fatalf("interval at 50 kb/s: %v", g.interval)
	}
	g.SetBitrate(10_000_000)
	if g.interval != fbMinInterval {
		t.Fatalf("interval at 10 Mb/s: %v", g.interval)
	}
}

func TestControllerProbesAtStart(t *testing.T) {
	c := NewController(Config{StartBps: 300_000, MaxBps: 5_000_000})
	_, probes, _ := c.Poll(t0)
	if len(probes) != 2 || probes[0].Bps != 900_000 || probes[1].Bps != 1_800_000 {
		t.Fatalf("initial probes %+v", probes)
	}
	tg, probes, _ := c.Poll(t0.Add(25 * time.Millisecond))
	if len(probes) != 0 || tg.Bps != 300_000 || tg.PacingBps != 750_000 {
		t.Fatalf("%+v %+v", tg, probes)
	}
}

func TestControllerREMBCap(t *testing.T) {
	c := NewController(Config{StartBps: 1_000_000})
	c.OnREMB(t0, 200_000)
	tg, _, _ := c.Poll(t0)
	if tg.Bps != 200_000 {
		t.Fatalf("target %d under a 200k REMB", tg.Bps)
	}
}

func TestControllerRRLoss(t *testing.T) {
	c := NewController(Config{StartBps: 1_000_000})
	now := t0
	c.Poll(now)
	now = now.Add(3 * time.Second) // past the start phase
	rr := &rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 1, HighestSeq: 1000, TotalLost: 0}}}
	c.OnReceiverReport(now, rr, 50*time.Millisecond)
	for i := 1; i <= 10; i++ {
		now = now.Add(time.Second)
		rr.Reports[0].HighestSeq += 100
		rr.Reports[0].TotalLost += 30 // 30 % loss
		c.OnReceiverReport(now, rr, 50*time.Millisecond)
	}
	tg, _, _ := c.Poll(now)
	if tg.Bps > 500_000 || tg.LossFraction < 0.25 || tg.RTT != 50*time.Millisecond {
		t.Fatalf("target %+v after 30%% loss", tg)
	}
}

func TestAllocatorSimulcast(t *testing.T) {
	var a Allocator
	layers := []LayerConfig{
		{MinBps: 30_000, TargetBps: 150_000, MaxBps: 200_000, Active: true},
		{MinBps: 150_000, TargetBps: 500_000, MaxBps: 700_000, Active: true},
		{MinBps: 600_000, TargetBps: 2_000_000, MaxBps: 2_500_000, Active: true},
	}
	a.SetStreams([]StreamConfig{
		{ID: 1, Audio: true, MinBps: 32_000, MaxBps: 64_000},
		{ID: 2, Layers: layers},
	})
	cases := []struct {
		target int64
		want   []int64
	}{
		{100_000, []int64{68_000, 0, 0}},
		{400_000, []int64{150_000, 218_000, 0}},
		{1_500_000, []int64{150_000, 500_000, 818_000}},
		{10_000_000, []int64{150_000, 500_000, 2_500_000}},
	}
	for _, c := range cases {
		al := a.Allocate(c.target)
		got := al.Streams[1].Layers
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("target %d: layers %v want %v", c.target, got, c.want)
				break
			}
		}
		var sum int64
		for _, s := range al.Streams {
			sum += s.Bps
		}
		if sum > c.target && c.target >= 32_000 {
			t.Errorf("target %d: allocated %d", c.target, sum)
		}
	}
	if a.MaxTotal() != 64_000+150_000+500_000+2_500_000 {
		t.Fatalf("max total %d", a.MaxTotal())
	}
}

func TestAllocatorHysteresisAndPriority(t *testing.T) {
	var a Allocator
	l := func() []LayerConfig {
		return []LayerConfig{{MinBps: 50_000, TargetBps: 100_000, MaxBps: 100_000, Active: true},
			{MinBps: 200_000, TargetBps: 400_000, MaxBps: 600_000, Active: true}}
	}
	a.SetStreams([]StreamConfig{{ID: 1, Layers: l(), Screen: true}})
	// 300k: layer 1 fits its 200k min, but screen hysteresis (1.35x) keeps it off.
	if got := a.Allocate(300_000).Streams[0].Layers; got[1] != 0 {
		t.Fatalf("layer enabled without hysteresis: %v", got)
	}
	if got := a.Allocate(400_000).Streams[0].Layers; got[1] == 0 {
		t.Fatalf("layer not enabled at 400k: %v", got)
	}
	// Once enabled it stays at 300k.
	if got := a.Allocate(300_000).Streams[0].Layers; got[1] == 0 {
		t.Fatalf("hysteresis dropped an enabled layer: %v", got)
	}
	// Priority sharing between two single-layer streams.
	var b Allocator
	one := []LayerConfig{{MinBps: 10_000, TargetBps: 5_000_000, MaxBps: 5_000_000, Active: true}}
	b.SetStreams([]StreamConfig{{ID: 1, Layers: one, Priority: 1}, {ID: 2, Layers: one, Priority: 3}})
	al := b.Allocate(1_000_000)
	if r := float64(al.Streams[1].Bps) / float64(al.Streams[0].Bps); r < 2.5 || r > 3.5 {
		t.Fatalf("priority ratio %.2f (%+v)", r, al)
	}
	// Not enough for both minimums: the higher priority keeps running.
	b.SetStreams([]StreamConfig{{ID: 1, Layers: []LayerConfig{{MinBps: 300_000, TargetBps: 300_000, MaxBps: 300_000, Active: true}}, Priority: 1},
		{ID: 2, Layers: []LayerConfig{{MinBps: 300_000, TargetBps: 300_000, MaxBps: 300_000, Active: true}}, Priority: 2}})
	al = b.Allocate(400_000)
	if al.Streams[0].Bps != 0 || al.Streams[1].Bps != 300_000 {
		t.Fatalf("%+v", al)
	}
}

func TestPacketHistory(t *testing.T) {
	h := NewPacketHistory(100)
	now := t0
	h.Put(now, 5, []byte("five"))
	if b, ok := h.Get(now.Add(10*time.Millisecond), 5, 50*time.Millisecond); !ok || string(b) != "five" {
		t.Fatal("get")
	}
	h.MarkRetransmitted(now.Add(10*time.Millisecond), 5)
	if _, ok := h.Get(now.Add(30*time.Millisecond), 5, 50*time.Millisecond); ok {
		t.Fatal("retransmitted twice within one RTT")
	}
	if _, ok := h.Get(now.Add(70*time.Millisecond), 5, 50*time.Millisecond); !ok {
		t.Fatal("refused after one RTT")
	}
	if _, ok := h.Get(now.Add(2*time.Second), 5, 50*time.Millisecond); ok {
		t.Fatal("served a packet older than the history age")
	}
	h.Put(now, 5+128, []byte("x")) // same slot
	if _, ok := h.Get(now, 5, 0); ok {
		t.Fatal("served an overwritten slot")
	}
}

func TestRetransmitLimiter(t *testing.T) {
	var l RetransmitLimiter
	now := t0
	allowed, asked := 0, 0
	for el := time.Duration(0); el < 5*time.Second; el += 10 * time.Millisecond {
		l.OnMedia(now.Add(el), 1250) // 1 Mb/s of media
		// A NACK storm: ask to retransmit 4 packets every 10 ms.
		for i := 0; i < 4; i++ {
			asked++
			if l.Allow(now.Add(el), 1200) {
				allowed++
			}
		}
	}
	frac := float64(allowed*1200) / float64(500*1250)
	if frac > 0.11 || frac < 0.05 {
		t.Fatalf("retransmissions %.1f%% of media (asked %d, allowed %d)", 100*frac, asked, allowed)
	}
}

// FuzzControllerFeedback drives the controller with arbitrary feedback,
// receiver reports and REMBs: it must not panic, and the target stays in
// [min, max].
func FuzzControllerFeedback(f *testing.F) {
	fb := &rtcp.TransportCC{BaseSeq: 0, ReferenceTime: rtcp.TCCRefTick}
	for i := 0; i < 20; i++ {
		fb.Received = append(fb.Received, rtcp.TransportCCPacket{Seq: uint16(i), Received: i%3 != 0, Delta: time.Duration(i) * time.Millisecond})
	}
	seed, _ := rtcp.Marshal(nil, fb, &rtcp.REMB{Bitrate: 500_000}, &rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{HighestSeq: 9}}})
	f.Add(seed, uint16(30))
	f.Fuzz(func(t *testing.T, b []byte, sent uint16) {
		fuzzcheck.Run(t, func() {
			c := NewController(Config{StartBps: 300_000, MinBps: 30_000, MaxBps: 3_000_000})
			now := t0
			for i := 0; i < int(sent%2000); i++ {
				c.OnPacketSent(now, uint16(i), 1200, SendInfo{Probe: i%10 == 0, ProbeID: 1 + i%3})
				now = now.Add(time.Millisecond)
			}
			for round := 0; round < 3; round++ {
				_ = rtcp.Unmarshal(b, func(p rtcp.Packet) {
					switch p := p.(type) {
					case *rtcp.TransportCC:
						c.OnTransportFeedback(now, p)
					case *rtcp.REMB:
						c.OnREMB(now, p.Bitrate)
					case *rtcp.ReceiverReport:
						c.OnReceiverReport(now, p, time.Duration(len(b))*time.Millisecond)
					}
				})
				now = now.Add(100 * time.Millisecond)
				tg, probes, _ := c.Poll(now)
				if tg.Bps < 30_000 || tg.Bps > 3_000_000 {
					t.Fatalf("target %d outside [min, max]", tg.Bps)
				}
				if len(probes) > 8 {
					t.Fatalf("%d probes", len(probes))
				}
			}
		}, b, sent)
	})
}

// FuzzFeedbackGenerator records arbitrary arrivals and checks every
// produced feedback marshals within the size bound.
func FuzzFeedbackGenerator(f *testing.F) {
	f.Add([]byte{0, 1, 0, 2, 0, 5, 1, 0, 0xFF, 0xFF})
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			g := NewFeedbackGenerator(1, 2)
			now := t0
			for i := 0; i+2 <= len(b); i += 2 {
				seq := uint16(b[i])<<8 | uint16(b[i+1])
				now = now.Add(time.Duration(b[i]) * time.Millisecond * 37)
				g.OnPacket(now, seq)
				if i%8 == 0 {
					fbs, _ := g.Poll(now.Add(time.Second))
					now = now.Add(time.Second)
					for _, fb := range fbs {
						out, err := rtcp.Marshal(nil, fb)
						if err != nil {
							t.Fatalf("marshal: %v", err)
						}
						if len(out) > 1200 {
							t.Fatalf("feedback %d bytes", len(out))
						}
					}
				}
			}
		}, b)
	})
}

// TestFeedbackGeneratorLongLossRun: a loss run longer than one packet's
// statuses (a hostile sequence jump, or a long outage) is skipped: the
// next received packet is reported at once, in one feedback packet, not
// crawled towards one lost status per packet.
func TestFeedbackGeneratorLongLossRun(t *testing.T) {
	g := NewFeedbackGenerator(1, 2)
	now := t0
	seq := uint16(1)
	g.OnPacket(now, seq)
	g.Poll(now)
	total, reported := 0, 0
	for i := 1; i <= 30; i++ {
		seq += 4500
		at := now.Add(time.Duration(i) * 100 * time.Millisecond)
		g.OnPacket(at, seq)
		fbs, _ := g.Poll(at.Add(time.Millisecond))
		total += len(fbs)
		for _, fb := range fbs {
			for _, p := range fb.Received {
				if p.Received && p.Seq == seq {
					reported++
				}
			}
		}
	}
	if total > 30 || reported != 30 {
		t.Fatalf("30 packets after 4500-packet gaps: %d feedback packets, %d reported", total, reported)
	}
}

// TestPeriodicALRProbe: while an active layer is left off for lack of
// bandwidth and the sender is application-limited, the probe controller
// probes at twice the estimate every alrProbeInterval, and not at all
// once the allocation is no longer limited or the sender fills the
// estimate.
func TestPeriodicALRProbe(t *testing.T) {
	var p probeController
	now := t0
	p.setBitrates(now, 300_000, 10_000_000)
	p.take()
	p.process(now.Add(2 * time.Second)) // start probes time out
	p.setEstimate(now, 600_000)
	p.onMaxAllocated(now, 3_000_000, false)
	p.limited = true
	now = now.Add(10 * time.Second)
	p.periodicALR(now, false)
	if len(p.take()) != 0 {
		t.Fatal("probed while not application-limited")
	}
	p.periodicALR(now, true)
	pr := p.take()
	if len(pr) != 1 || pr[0].Bps != 1_200_000 {
		t.Fatalf("probes %+v, want one at 1.2 Mb/s", pr)
	}
	p.periodicALR(now.Add(time.Second), true)
	if len(p.take()) != 0 {
		t.Fatal("probed again within the interval")
	}
	p.setEstimate(now, 1_200_000)
	p.periodicALR(now.Add(alrProbeInterval), true)
	if pr := p.take(); len(pr) != 1 || pr[0].Bps != 2_400_000 {
		t.Fatalf("second probe %+v, want 2.4 Mb/s", pr)
	}
	p.limited = false
	p.periodicALR(now.Add(3*alrProbeInterval), true)
	if len(p.take()) != 0 {
		t.Fatal("probed with every layer running")
	}
}
