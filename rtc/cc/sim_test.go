package cc

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc/rtcp"
	"browser/rtc/rtp"
)

// The scenarios below run a sender (Controller + Pacer + an encoder model)
// and a receiver (FeedbackGenerator, or RemoteEstimator for REMB) over a
// vnet bottleneck on the virtual clock, and compare convergence, back-off,
// fairness, stability and queuing delay with the acceptance numbers of the
// design (seat 5), which describe libwebrtc/Chromium's behaviour.

const (
	simOverhead   = 12 + 8 + 10 + 28 // RTP header + extensions + SRTP tag + IP/UDP
	simPacketSize = 1200
	simAudioBps   = 32_000
	simStep       = time.Millisecond
)

type simSample struct {
	at       time.Duration
	target   int64
	goodput  float64 // bits/s delivered in the last sample interval
	delayP95 time.Duration
}

type simFlow struct {
	name                 string
	ctl                  *Controller
	pacer                *Pacer
	fbgen                *FeedbackGenerator
	remote               *RemoteEstimator // REMB mode
	remb                 bool
	twSeq                uint16
	target               Target
	start                time.Duration // flow start offset
	stop                 time.Duration // 0: never
	nextPoll             time.Time
	nextFrame, nextAudio time.Time
	nextPace             time.Time
	nextFB               time.Time
	rng                  *rand.Rand
	frameNo              int
	epoch                time.Time
	maxBps               int64

	// stats
	samples   []simSample
	delivered int
	delays    []time.Duration
	allDelays []time.Duration
	sentMedia int
	sentPad   int
	paceLog   []paceEvent
	logPacing bool
}

type paceEvent struct {
	at    time.Time
	bytes int
	rate  int64
}

type sim struct {
	t      *testing.T
	clk    *vnet.Clock
	fwd    *vnet.Hop
	rev    *vnet.Hop
	flows  []*simFlow
	base   time.Duration // propagation delay forward
	events []simEvent
}

type simEvent struct {
	at time.Duration
	fn func()
}

func newSim(t *testing.T, fwd, rev vnet.LinkConfig, seed uint64) *sim {
	clk := vnet.NewClock(time.Time{})
	return &sim{t: t, clk: clk, fwd: vnet.NewHop(clk, fwd, seed), rev: vnet.NewHop(clk, rev, seed+7), base: fwd.Delay}
}

func (s *sim) addFlow(name string, start time.Duration, startBps, maxBps int64, remb bool) *simFlow {
	f := &simFlow{
		name:   name,
		ctl:    NewController(Config{StartBps: startBps, MaxBps: maxBps}),
		pacer:  NewPacer(PacerConfig{}),
		fbgen:  NewFeedbackGenerator(2, 1),
		remb:   remb,
		start:  start,
		rng:    rand.New(rand.NewPCG(uint64(len(s.flows))+1, 99)),
		maxBps: maxBps,
	}
	if remb {
		f.remote = NewRemoteEstimator(DefaultMinBps, maxBps)
	}
	s.flows = append(s.flows, f)
	return f
}

func (s *sim) at(d time.Duration, fn func()) { s.events = append(s.events, simEvent{d, fn}) }

func (s *sim) setCap(bps int64) {
	c := s.fwd.Config()
	c.BandwidthBps = bps
	s.fwd.SetConfig(c)
}

func (s *sim) run(dur time.Duration) {
	start := s.clk.Now()
	sort.SliceStable(s.events, func(i, j int) bool { return s.events[i].at < s.events[j].at })
	ev := 0
	sampleEvery := 100 * time.Millisecond
	nextSample := start.Add(sampleEvery)
	for el := time.Duration(0); el <= dur; el += simStep {
		now := start.Add(el)
		s.clk.AdvanceTo(now)
		for ev < len(s.events) && s.events[ev].at <= el {
			s.events[ev].fn()
			ev++
		}
		for _, f := range s.flows {
			if el < f.start || (f.stop > 0 && el >= f.stop) {
				continue
			}
			s.step(f, now)
		}
		if !now.Before(nextSample) {
			for _, f := range s.flows {
				if el < f.start {
					continue
				}
				sm := simSample{at: el, target: f.target.Bps, goodput: float64(f.delivered*8) / sampleEvery.Seconds()}
				if len(f.delays) > 0 {
					sort.Slice(f.delays, func(i, j int) bool { return f.delays[i] < f.delays[j] })
					sm.delayP95 = f.delays[len(f.delays)*95/100]
				}
				f.samples = append(f.samples, sm)
				f.delivered = 0
				f.delays = f.delays[:0]
			}
			nextSample = nextSample.Add(sampleEvery)
		}
	}
}

func (s *sim) step(f *simFlow, now time.Time) {
	if f.epoch.IsZero() {
		f.epoch = now
		f.nextPoll, f.nextFrame, f.nextAudio, f.nextPace, f.nextFB = now, now, now, now, now
	}
	if !now.Before(f.nextPoll) {
		var probes []Probe
		f.target, probes, f.nextPoll = f.ctl.Poll(now)
		f.pacer.SetRates(f.target.PacingBps, 0)
		for _, p := range probes {
			f.pacer.AddProbe(now, p)
		}
	}
	// Encoder model: 30 fps video at the target minus audio, frame sizes
	// +-20 %, a key frame (x4) every 300 frames; 20 ms audio packets.
	for !now.Before(f.nextAudio) {
		f.pacer.Enqueue(now, PacedPacket{Priority: PriorityAudio, Size: simAudioBps / 50 / 8})
		f.nextAudio = f.nextAudio.Add(20 * time.Millisecond)
	}
	for !now.Before(f.nextFrame) {
		// The target includes packet overhead (as libwebrtc's does): the
		// encoder gets what is left after audio and per-packet overhead.
		avail := float64(f.target.Bps) - (simAudioBps + 50*simOverhead*8)
		vbps := int64((avail - 30*simOverhead*8) / (1 + float64(simOverhead)/simPacketSize))
		if vbps < 20_000 {
			vbps = 20_000
		}
		size := float64(vbps) / 30 / 8 * (0.8 + 0.4*f.rng.Float64())
		if f.frameNo%300 == 0 && f.frameNo > 0 {
			size *= 4
		}
		f.frameNo++
		for size > 0 {
			n := int(math.Min(size, simPacketSize))
			if n < 50 {
				n = 50
			}
			f.pacer.Enqueue(now, PacedPacket{Priority: PriorityVideo, Size: n})
			size -= float64(n)
		}
		f.nextFrame = f.nextFrame.Add(time.Second / 30)
	}
	if !now.Before(f.nextPace) {
		f.nextPace = f.pacer.Process(now, func(p PacedPacket, info PaceInfo) {
			s.send(f, now, p, info)
		})
	}
	if !f.remb && !now.Before(f.nextFB) {
		var fbs []*rtcp.TransportCC
		fbs, f.nextFB = f.fbgen.Poll(now)
		for _, fb := range fbs {
			b, err := rtcp.Marshal(nil, fb)
			if err != nil {
				s.t.Fatalf("feedback marshal: %v", err)
			}
			s.rev.Send(len(b)+28, func() {
				_ = rtcp.Unmarshal(b, func(p rtcp.Packet) {
					if tcc, ok := p.(*rtcp.TransportCC); ok {
						f.ctl.OnTransportFeedback(s.clk.Now(), tcc)
					}
				})
			})
		}
	}
	if f.remb && !now.Before(f.nextFB) {
		var bps uint64
		var send bool
		bps, _, send, f.nextFB = f.remote.Poll(now)
		if send {
			b, _ := rtcp.Marshal(nil, &rtcp.REMB{Bitrate: bps, SSRCs: []uint32{1}})
			s.rev.Send(len(b)+28, func() {
				_ = rtcp.Unmarshal(b, func(p rtcp.Packet) {
					if r, ok := p.(*rtcp.REMB); ok {
						f.ctl.OnREMB(s.clk.Now(), r.Bitrate)
					}
				})
			})
		}
	}
}

func (s *sim) send(f *simFlow, now time.Time, p PacedPacket, info PaceInfo) {
	size := p.Size + simOverhead
	seq := f.twSeq
	f.twSeq++
	f.ctl.OnPacketSent(now, seq, size, SendInfo{Probe: info.ProbeID > 0, ProbeID: info.ProbeID, Audio: p.Priority == PriorityAudio})
	if info.Padding {
		f.sentPad += size
	} else {
		f.sentMedia += size
	}
	if f.logPacing {
		f.paceLog = append(f.paceLog, paceEvent{now, size, f.target.PacingBps})
	}
	abs := rtp.AbsSendTime(now.Sub(f.epoch))
	sent := now
	s.fwd.Send(size, func() {
		at := s.clk.Now()
		f.delivered += size
		d := at.Sub(sent) - s.base
		f.delays = append(f.delays, d)
		f.allDelays = append(f.allDelays, d)
		if f.remb {
			f.remote.OnPacket(at, abs, size, 1)
		} else {
			f.fbgen.OnPacket(at, seq)
		}
	})
}

// convergence returns the first time after which the target stays within
// tol of want until the end (or -1).
// The target is averaged over 3 s (30 samples): GCC's estimate is a
// saw-tooth around the capacity (back-off to 0.85 x the acknowledged rate,
// then a slow additive climb, a period of several seconds), and the
// criteria are about where it settles, not about single 100 ms samples.
func (f *simFlow) mean3s(i int) float64 {
	var sum float64
	n := 0
	for j := i; j >= 0 && j > i-30; j-- {
		sum += float64(f.samples[j].target)
		n++
	}
	return sum / float64(n)
}

// convergence returns the first time >= from at which the 3 s mean target
// is within tol of want (or -1), and the largest relative deviation of the
// 3 s mean from want after that (until to).
func (f *simFlow) convergence(want, tol float64, from, to time.Duration) (time.Duration, float64) {
	at := time.Duration(-1)
	worst := 0.0
	for i, s := range f.samples {
		if s.at < from || s.at > to {
			continue
		}
		dev := math.Abs(f.mean3s(i)-want) / want
		if at < 0 {
			if dev <= tol {
				at = s.at
			}
			continue
		}
		if s.at-at >= 3*time.Second && dev > worst {
			worst = dev
		}
	}
	return at, worst
}

// firstBelow returns the first sample time >= from with target <= v.
func (f *simFlow) firstBelow(v float64, from time.Duration) time.Duration {
	for _, s := range f.samples {
		if s.at >= from && float64(s.target) <= v {
			return s.at
		}
	}
	return -1
}

func (f *simFlow) stats(from, to time.Duration) (mean, minV, maxV float64, p95 time.Duration) {
	minV = math.Inf(1)
	n := 0
	var ds []time.Duration
	for _, s := range f.samples {
		if s.at < from || s.at > to {
			continue
		}
		v := float64(s.target)
		mean += v
		minV = math.Min(minV, v)
		maxV = math.Max(maxV, v)
		n++
		ds = append(ds, s.delayP95)
	}
	if n == 0 {
		return 0, 0, 0, 0
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	return mean / float64(n), minV, maxV, ds[len(ds)/2]
}

func (f *simFlow) meanGoodput(from, to time.Duration) float64 {
	var sum float64
	n := 0
	for _, s := range f.samples {
		if s.at >= from && s.at <= to {
			sum += s.goodput
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func delayPercentile(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	c := append([]time.Duration(nil), ds...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	return c[len(c)*p/100]
}

func (f *simFlow) trace(every time.Duration) string {
	var b strings.Builder
	last := time.Duration(-every)
	for _, s := range f.samples {
		if s.at-last >= every {
			fmt.Fprintf(&b, "%5.1fs %6.0fk (q95 %3dms) ", s.at.Seconds(), float64(s.target)/1000, s.delayP95.Milliseconds())
			last = s.at
		}
	}
	return b.String()
}

func bottleneck(bps int64, delay time.Duration) vnet.LinkConfig {
	// Queue of 300 ms at the bottleneck rate (at least 20 packets), a
	// typical drop-tail router buffer.
	q := int(bps * 3 / 10 / 8)
	if q < 20*1300 {
		q = 20 * 1300
	}
	return vnet.LinkConfig{Delay: delay, BandwidthBps: bps, QueueBytes: q}
}

func TestSimConvergence(t *testing.T) {
	// 1 Mb/s from Chromium's 300 kb/s start (ramp up); 300 kb/s from a
	// 1 Mb/s start (ramp down, e.g. after a network switch).
	for _, tc := range []struct{ capBps, startBps int64 }{{1_000_000, DefaultStartBps}, {300_000, 1_000_000}} {
		capBps := tc.capBps
		t.Run(fmt.Sprintf("%dk", capBps/1000), func(t *testing.T) {
			s := newSim(t, bottleneck(capBps, 25*time.Millisecond), vnet.LinkConfig{Delay: 25 * time.Millisecond}, 1)
			f := s.addFlow("a", 0, tc.startBps, 2_500_000, false)
			s.run(40 * time.Second)
			conv, worst := f.convergence(float64(capBps), 0.15, 0, 40*time.Second)
			mean, mn, mx, q := f.stats(15*time.Second, 40*time.Second)
			all := delayPercentile(f.allDelays[len(f.allDelays)/3:], 95)
			t.Logf("cap %dk: 3 s mean within 15%% at %v (largest 3 s deviation afterwards %.0f%%); steady mean %.0fk min %.0fk max %.0fk (%.0f%% of cap), median q95 %v, overall q95 %v",
				capBps/1000, conv, worst*100, mean/1000, mn/1000, mx/1000, 100*mean/float64(capBps), q, all)
			t.Logf("trace: %s", f.trace(time.Second))
			if conv < 0 || conv > 10*time.Second {
				t.Errorf("did not converge within 15%% of %d in 10 s (at %v)", capBps, conv)
			}
			if mean < 0.85*float64(capBps) || mean > 1.05*float64(capBps) {
				t.Errorf("steady mean %.0f outside 85-105%% of the bottleneck", mean)
			}
			if worst > 0.25 {
				t.Errorf("3 s mean strayed %.0f%% from the bottleneck after converging", worst*100)
			}
			if all > 250*time.Millisecond {
				t.Errorf("steady-state queuing delay p95 %v", all)
			}
		})
	}
}

func TestSimCapacityDrop(t *testing.T) {
	s := newSim(t, bottleneck(2_000_000, 25*time.Millisecond), vnet.LinkConfig{Delay: 25 * time.Millisecond}, 2)
	f := s.addFlow("a", 0, DefaultStartBps, 5_000_000, false)
	s.at(30*time.Second, func() { s.setCap(1_000_000) })
	s.at(60*time.Second, func() { s.setCap(2_000_000) })
	s.run(100 * time.Second)
	back := f.firstBelow(1_000_000*1.15, 30*time.Second) - 30*time.Second
	rec, _ := f.convergence(2_000_000, 0.15, 60*time.Second, 100*time.Second)
	before, _, _, _ := f.stats(20*time.Second, 30*time.Second)
	during, mn, mx, q := f.stats(35*time.Second, 60*time.Second)
	after, _, _, _ := f.stats(90*time.Second, 100*time.Second)
	t.Logf("2M->1M at 30 s: backed off below 1.15M after %v; during: mean %.0fk [%.0fk..%.0fk] q95 %v; before %.0fk; after recovery to 2M: within 15%% from %v (mean %.0fk)",
		back, during/1000, mn/1000, mx/1000, q, before/1000, rec, after/1000)
	t.Logf("trace: %s", f.trace(2*time.Second))
	if back < 0 || back > time.Second {
		t.Errorf("back-off after a 50%% capacity drop took %v (want <= 1 s)", back)
	}
	if rec < 0 || rec-60*time.Second > 30*time.Second {
		t.Errorf("did not recover to within 15%% of 2 Mb/s within 30 s (from %v)", rec)
	}
}

func TestSimFairness(t *testing.T) {
	s := newSim(t, bottleneck(2_000_000, 25*time.Millisecond), vnet.LinkConfig{Delay: 25 * time.Millisecond}, 3)
	a := s.addFlow("a", 0, DefaultStartBps, 5_000_000, false)
	b := s.addFlow("b", 10*time.Second, DefaultStartBps, 5_000_000, false)
	s.run(120 * time.Second)
	ga, gb := a.meanGoodput(60*time.Second, 120*time.Second), b.meanGoodput(60*time.Second, 120*time.Second)
	ma, _, _, _ := a.stats(60*time.Second, 120*time.Second)
	mb, _, _, _ := b.stats(60*time.Second, 120*time.Second)
	ratio := math.Max(ga, gb) / math.Max(1, math.Min(ga, gb))
	t.Logf("two flows on 2 Mb/s: goodput a %.0fk b %.0fk (ratio %.2f, sum %.0f%% of cap); targets a %.0fk b %.0fk",
		ga/1000, gb/1000, ratio, 100*(ga+gb)/2_000_000, ma/1000, mb/1000)
	t.Logf("a: %s", a.trace(5*time.Second))
	t.Logf("b: %s", b.trace(5*time.Second))
	if ratio > 2 {
		t.Errorf("unfair: ratio %.2f > 2", ratio)
	}
}

func TestSimCleanLinkStable(t *testing.T) {
	// Unconstrained path: the target climbs to the maximum and stays.
	s := newSim(t, vnet.LinkConfig{Delay: 20 * time.Millisecond}, vnet.LinkConfig{Delay: 20 * time.Millisecond}, 4)
	f := s.addFlow("a", 0, DefaultStartBps, 2_000_000, false)
	s.run(40 * time.Second)
	mean, mn, mx, _ := f.stats(20*time.Second, 40*time.Second)
	t.Logf("unconstrained, max 2M: steady mean %.0fk min %.0fk max %.0fk", mean/1000, mn/1000, mx/1000)
	if (mx-mn)/mean > 0.2 {
		t.Errorf("oscillation %.0f%% > 20%% on a clean link", 100*(mx-mn)/mean)
	}
	if mean < 0.9*2_000_000 {
		t.Errorf("did not reach the maximum: %.0f", mean)
	}
	// Clean but capped (no loss, no jitter): the GCC saw-tooth stays narrow.
	s2 := newSim(t, bottleneck(1_500_000, 20*time.Millisecond), vnet.LinkConfig{Delay: 20 * time.Millisecond}, 5)
	f2 := s2.addFlow("a", 0, DefaultStartBps, 5_000_000, false)
	s2.run(60 * time.Second)
	mean, mn, mx, q := f2.stats(30*time.Second, 60*time.Second)
	t.Logf("clean 1.5M cap: steady mean %.0fk min %.0fk max %.0fk (peak-to-peak %.0f%%, amplitude +-%.0f%% of mean), q95 %v",
		mean/1000, mn/1000, mx/1000, 100*(mx-mn)/mean, 50*(mx-mn)/mean, q)
	if (mx-mn)/2/mean > 0.2 {
		t.Errorf("saw-tooth amplitude %.0f%% on a clean capped link", 50*(mx-mn)/mean)
	}
}

func TestSimRandomLoss(t *testing.T) {
	for _, tc := range []struct {
		loss   float64
		minPct float64 // minimum steady target as a fraction of the 2 Mb/s cap
		maxPct float64
	}{
		{0.05, 0.6, 1.2}, // 2-10 %: loss-based holds, delay-based governs
		{0.20, 0, 0.6},   // > 10 %: loss-based backs off
	} {
		t.Run(fmt.Sprintf("loss%.0f", tc.loss*100), func(t *testing.T) {
			cfg := bottleneck(2_000_000, 25*time.Millisecond)
			cfg.Loss = tc.loss
			s := newSim(t, cfg, vnet.LinkConfig{Delay: 25 * time.Millisecond}, 6)
			f := s.addFlow("a", 0, DefaultStartBps, 5_000_000, false)
			s.run(40 * time.Second)
			mean, mn, mx, _ := f.stats(20*time.Second, 40*time.Second)
			t.Logf("%.0f%% loss on 2M: steady mean %.0fk [%.0fk..%.0fk], loss fraction %.2f", tc.loss*100, mean/1000, mn/1000, mx/1000, f.target.LossFraction)
			if mean < tc.minPct*2_000_000 || mean > tc.maxPct*2_000_000 {
				t.Errorf("steady mean %.0f outside [%.0f, %.0f]", mean, tc.minPct*2_000_000, tc.maxPct*2_000_000)
			}
		})
	}
}

func TestSimJitter(t *testing.T) {
	cfg := bottleneck(1_000_000, 25*time.Millisecond)
	cfg.Jitter = 10 * time.Millisecond
	s := newSim(t, cfg, vnet.LinkConfig{Delay: 25 * time.Millisecond, Jitter: 5 * time.Millisecond}, 8)
	f := s.addFlow("a", 0, DefaultStartBps, 5_000_000, false)
	s.run(40 * time.Second)
	mean, mn, mx, q := f.stats(20*time.Second, 40*time.Second)
	t.Logf("1M with 10 ms jitter: steady mean %.0fk [%.0fk..%.0fk] q95 %v", mean/1000, mn/1000, mx/1000, q)
	if mean < 0.5*1_000_000 || mean > 1.2*1_000_000 {
		t.Errorf("steady mean %.0f under jitter", mean)
	}
}

func TestSimREMB(t *testing.T) {
	s := newSim(t, bottleneck(1_000_000, 25*time.Millisecond), vnet.LinkConfig{Delay: 25 * time.Millisecond}, 9)
	f := s.addFlow("a", 0, DefaultStartBps, 3_000_000, true)
	s.run(60 * time.Second)
	mean, mn, mx, q := f.stats(30*time.Second, 60*time.Second)
	t.Logf("REMB only (abs-send-time), 1M cap: steady mean %.0fk [%.0fk..%.0fk] q95 %v", mean/1000, mn/1000, mx/1000, q)
	t.Logf("trace: %s", f.trace(2*time.Second))
	if mean < 0.6*1_000_000 || mean > 1.2*1_000_000 {
		t.Errorf("REMB-driven mean %.0f", mean)
	}
}

func TestSimPacerBudget(t *testing.T) {
	s := newSim(t, bottleneck(1_000_000, 25*time.Millisecond), vnet.LinkConfig{Delay: 25 * time.Millisecond}, 10)
	f := s.addFlow("a", 0, DefaultStartBps, 2_500_000, false)
	f.logPacing = true
	s.run(20 * time.Second)
	// Over every 100 ms window (outside probing), bytes released stay
	// within rate x window + one burst (5 ms) + one packet + audio.
	worst := 0.0
	ev := f.paceLog
	for i := range ev {
		if ev[i].at.Sub(ev[0].at) < 5*time.Second {
			continue
		}
		bytes := 0
		j := i
		for ; j < len(ev) && ev[j].at.Sub(ev[i].at) < 100*time.Millisecond; j++ {
			bytes += ev[j].bytes
		}
		rate := float64(ev[i].rate) / 8
		allowed := rate*0.1 + rate*0.005 + 1300 + 2*simAudioBps/8*0.1
		if r := float64(bytes) / allowed; r > worst {
			worst = r
		}
	}
	t.Logf("pacer: worst 100 ms window used %.0f%% of rate x window + one burst", worst*100)
	if worst > 1.0 {
		t.Errorf("pacer exceeded its budget by more than one burst (%.2f)", worst)
	}
}
