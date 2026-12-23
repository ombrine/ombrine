package neteq

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/codec/audio"
	"browser/rtc/rtp"
)

func logResult(t *testing.T, name string, r simResult) {
	t.Helper()
	t.Logf("%-14s sent=%d lost=%.2f%% conceal=%.2f%% meanDelay=%v maxDelay=%v jbDelay=%v netP95=%v target=%v accel=%d pexp=%d removed=%d inserted=%d fec=%d dtx=%d clicks=%d worstStep=%.2f discarded=%d muted=%d",
		name, r.Sent, 100*r.LossRatio, 100*r.ConcealRatio, r.MeanDelay, r.MaxDelay, r.MeanJBDelay, r.JitterP95,
		r.Stats.TargetDelay, r.Stats.Accelerates, r.Stats.PreemptiveExpands, r.Stats.RemovedSamples, r.Stats.InsertedSamples,
		r.Stats.FECSamples, r.Stats.DTXSamples, r.Clicks, r.PhaseErrMax, r.Stats.PacketsDiscarded, r.Muted)
}

func TestCleanNetwork(t *testing.T) {
	r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond}, Duration: 20 * time.Second})
	logResult(t, "clean", r)
	if r.Stats.ConcealedSamples != 0 {
		t.Errorf("concealed %d samples on a clean network", r.Stats.ConcealedSamples)
	}
	if r.MeanDelay < 15*time.Millisecond || r.MaxDelay > 40*time.Millisecond {
		t.Errorf("delay mean %v max %v, want within the 20-40 ms budget", r.MeanDelay, r.MaxDelay)
	}
	if r.Clicks != 0 {
		t.Errorf("%d clicks (worst step %.2fx)", r.Clicks, r.PhaseErrMax)
	}
}

func TestJitter20ms(t *testing.T) {
	r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 20 * time.Millisecond}, Duration: 30 * time.Second, Seed: 3})
	logResult(t, "jitter20", r)
	if r.ConcealRatio > 0.01 {
		t.Errorf("concealment %.2f%% with 20 ms jitter", 100*r.ConcealRatio)
	}
	if r.MeanDelay > r.JitterP95+20*time.Millisecond {
		t.Errorf("mean delay %v more than 20 ms above the 95th-percentile jitter %v", r.MeanDelay, r.JitterP95)
	}
	if r.Clicks != 0 {
		t.Errorf("%d clicks (worst step %.2fx): time stretching broke phase continuity", r.Clicks, r.PhaseErrMax)
	}
}

func TestRandomLoss(t *testing.T) {
	for _, conceal := range []bool{false, true} {
		r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond, Loss: 0.05}, Duration: 30 * time.Second, Seed: 5, Conceal: conceal})
		logResult(t, map[bool]string{false: "loss5/own", true: "loss5/plc"}[conceal], r)
		if d := r.ConcealRatio - r.LossRatio; d < -0.015 || d > 0.015 {
			t.Errorf("conceal=%v: concealment %.2f%% vs loss %.2f%%", conceal, 100*r.ConcealRatio, 100*r.LossRatio)
		}
		if !conceal && r.Clicks != 0 {
			// The fallback expander repeats the pitch period and fades;
			// the merge cross-fades back: a tone must not click.
			t.Errorf("fallback expand: %d clicks (worst step %.2fx)", r.Clicks, r.PhaseErrMax)
		}
		if r.MeanDelay > 45*time.Millisecond {
			t.Errorf("mean delay %v under random loss", r.MeanDelay)
		}
	}
}

func TestBurstLoss(t *testing.T) {
	r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 10 * time.Millisecond}, Duration: 30 * time.Second, Seed: 9,
		Burst: true, BurstP: 0.02, BurstR: 0.3})
	logResult(t, "burst", r)
	if d := r.ConcealRatio - r.LossRatio; d < -0.02 || d > 0.03 {
		t.Errorf("concealment %.2f%% vs loss %.2f%%", 100*r.ConcealRatio, 100*r.LossRatio)
	}
	if r.MeanDelay > 60*time.Millisecond {
		t.Errorf("mean delay %v", r.MeanDelay)
	}
}

func TestClockDrift(t *testing.T) {
	for _, ppm := range []float64{100, -100, 1000, -1000} {
		r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 5 * time.Millisecond}, Duration: 60 * time.Second, Seed: 11, DriftPPM: ppm})
		logResult(t, "drift", r)
		if r.MaxDelay > 60*time.Millisecond {
			t.Errorf("%v ppm: delay grew to %v", ppm, r.MaxDelay)
		}
		if r.ConcealRatio > 0.01 {
			t.Errorf("%v ppm: concealment %.2f%%", ppm, 100*r.ConcealRatio)
		}
		if r.Clicks != 0 {
			t.Errorf("%v ppm: %d clicks", ppm, r.Clicks)
		}
	}
}

func TestDTX(t *testing.T) {
	r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 5 * time.Millisecond}, Duration: 20 * time.Second, Seed: 13, DTXEvery: 50, Conceal: true})
	logResult(t, "dtx", r)
	if r.Stats.DTXSamples == 0 {
		t.Errorf("no comfort noise during DTX")
	}
	if r.ConcealRatio > 0.01 {
		t.Errorf("DTX counted as concealment: %.2f%%", 100*r.ConcealRatio)
	}
}

func TestReorderAndDuplicate(t *testing.T) {
	r := simulate(simConfig{Link: vnet.LinkConfig{Delay: 30 * time.Millisecond, Reorder: 0.1, ReorderDelay: 15 * time.Millisecond, Duplicate: 0.1}, Duration: 20 * time.Second, Seed: 17})
	logResult(t, "reorder+dup", r)
	if r.Stats.PacketsDuplicated == 0 {
		t.Errorf("duplicates not detected")
	}
	if r.ConcealRatio > 0.01 {
		t.Errorf("concealment %.2f%% with reordering only", 100*r.ConcealRatio)
	}
}

func TestStartupAndMute(t *testing.T) {
	s := New(Config{Decoder: func(uint8) audio.Decoder { return newToneDecoder(2) }})
	out := make([]float32, 2*frame10)
	now := time.Unix(0, 0)
	if !s.GetAudio(now, out) {
		t.Fatal("not muted before the first packet")
	}
	// Bad output sizes are rejected, not panicking.
	s.GetAudio(now, make([]float32, 7))
	s.GetAudio(now, nil)
	var b [6]byte
	for i := 0; i < 10; i++ {
		h := rtp.Header{PayloadType: 111, SequenceNumber: uint16(i), Timestamp: uint32(i * 960)}
		s.Insert(now.Add(time.Duration(i)*20*time.Millisecond), &h, tonePayload(b[:], h.Timestamp, 960))
	}
	muted := 0
	for i := 0; i < 300; i++ {
		if s.GetAudio(now.Add(time.Duration(i)*10*time.Millisecond), out) {
			muted++
		}
	}
	st := s.Stats()
	if st.TotalSamples == 0 || st.ConcealedSamples == 0 {
		t.Fatalf("stats %+v", st)
	}
	if muted < 150 {
		t.Errorf("muted %d of 300 chunks after the stream stopped", muted)
	}
}

func TestRED(t *testing.T) {
	var blocks [maxREDBlocks]redBlock
	// Two redundant blocks (lengths 3 and 2) and a primary.
	pl := []byte{
		0x80 | 111, 0x0F, 0x00 | 0, 3, // offset 0x3C0>>...
		0x80 | 111, 0x07, 0x80 | 0, 2,
		111,
		1, 2, 3, 4, 5, 6, 7,
	}
	n, ok := parseRED(pl, &blocks)
	if !ok || n != 3 {
		t.Fatalf("parseRED = %d, %v", n, ok)
	}
	if string(blocks[0].data) != "\x01\x02\x03" || string(blocks[1].data) != "\x04\x05" || string(blocks[2].data) != "\x06\x07" {
		t.Errorf("blocks %+v", blocks[:3])
	}
	if blocks[0].tsOffset != 0x0F<<6 || blocks[1].tsOffset != 0x07<<6|0x20 {
		t.Errorf("offsets %d %d", blocks[0].tsOffset, blocks[1].tsOffset)
	}
	for _, bad := range [][]byte{nil, {0x80}, {0x80, 1, 2, 200, 111}, {0x80, 1, 3, 0xff, 111, 1}} {
		if _, ok := parseRED(bad, &blocks); ok {
			t.Errorf("parseRED(%x) accepted", bad)
		}
	}

	// RED stream with 20% loss: the redundancy fills every single loss.
	clk := vnet.NewClock(time.Unix(0, 0))
	s := New(Config{REDPayloadType: 63, Decoder: func(pt uint8) audio.Decoder {
		if pt == 111 {
			return newToneDecoder(1)
		}
		return nil
	}})
	out := make([]float32, frame10)
	var prev []byte
	for i := 0; i < 500; i++ {
		ts := uint32(i * 960)
		cur := tonePayload(make([]byte, 6), ts, 960)
		var red []byte
		if prev != nil {
			red = append(red, 0x80|111, byte(960>>6), byte(960<<2&0xfc), byte(len(prev)))
		}
		red = append(red, 111)
		red = append(red, prev...)
		red = append(red, cur...)
		prev = cur
		now := clk.Now()
		if i%5 != 2 {
			h := rtp.Header{PayloadType: 63, SequenceNumber: uint16(i), Timestamp: ts}
			s.Insert(now, &h, red)
		}
		s.GetAudio(now, out)
		s.GetAudio(now.Add(10*time.Millisecond), out)
		clk.Advance(20 * time.Millisecond)
	}
	st := s.Stats()
	if st.ConcealedSamples > 2*frame10 {
		t.Errorf("RED did not repair single losses: concealed %d", st.ConcealedSamples)
	}
	if st.PacketsDuplicated == 0 {
		t.Errorf("redundant copies not de-duplicated")
	}
}

func TestOverflowFlush(t *testing.T) {
	s := New(Config{Decoder: func(uint8) audio.Decoder { return newToneDecoder(1) }})
	now := time.Unix(0, 0)
	var b [6]byte
	for i := 0; i < 1000; i++ {
		h := rtp.Header{PayloadType: 111, SequenceNumber: uint16(i), Timestamp: uint32(i * 960)}
		s.Insert(now, &h, tonePayload(b[:], h.Timestamp, 960))
	}
	s.mu.Lock()
	n := len(s.buf)
	s.mu.Unlock()
	if n > 200 {
		t.Fatalf("buffer holds %d packets", n)
	}
	if s.Stats().PacketsDiscarded == 0 {
		t.Errorf("overflow not counted")
	}
}

func TestTimeStretchPrimitives(t *testing.T) {
	// A 200 Hz tone (period 240 frames at 48 kHz).
	x := make([]float32, 2000, 4000)
	for i := range x {
		x[i] = toneSample(200, 0.5, int64(i))
	}
	mono := make([]float32, len(x))
	dec := make([]float32, len(x))
	lag, corr, passive := findPeriod(x[:1440], minLag, maxLag, dec)
	if passive || corr < 0.99 || lag%240 != 0 {
		t.Fatalf("findPeriod = %d %.3f %v", lag, corr, passive)
	}
	_ = mono
	y := append([]float32(nil), x...)
	n := accelerateAt(y, 1, lag)
	if n != len(x)-lag {
		t.Fatalf("accelerate length %d", n)
	}
	if c, w := clicks(y[:n], 200, 0.5); c != 0 {
		t.Errorf("accelerate clicks %d (%.2f)", c, w)
	}
	z := expandAt(append(make([]float32, 0, 4000), x...), 1, lag)
	if len(z) != len(x)+lag {
		t.Fatalf("expand length %d", len(z))
	}
	if c, w := clicks(z, 200, 0.5); c != 0 {
		t.Errorf("expand clicks %d (%.2f)", c, w)
	}
	silence := make([]float32, 1440)
	if _, _, passive := findPeriod(silence, minLag, maxLag, dec); !passive {
		t.Errorf("silence not passive")
	}
}

func TestZeroAllocSteadyState(t *testing.T) {
	dec := newToneDecoder(1)
	s := New(Config{Decoder: func(uint8) audio.Decoder { return dec }})
	now := time.Unix(0, 0)
	out := make([]float32, frame10)
	pl := make([]byte, 6)
	i := 0
	step := func() {
		h := rtp.Header{PayloadType: 111, SequenceNumber: uint16(i), Timestamp: uint32(i * 960)}
		s.Insert(now, &h, tonePayload(pl, h.Timestamp, 960))
		s.GetAudio(now, out)
		now = now.Add(10 * time.Millisecond)
		s.GetAudio(now, out)
		now = now.Add(10 * time.Millisecond)
		_ = s.Stats()
		i++
	}
	for j := 0; j < 200; j++ {
		step()
	}
	if a := testing.AllocsPerRun(500, step); a != 0 {
		t.Errorf("%.1f allocations per packet in steady state", a)
	}
}

func TestPlayoutAndSR(t *testing.T) {
	r := New(Config{Decoder: func(uint8) audio.Decoder { return newToneDecoder(1) }})
	if r.Playout().Valid {
		t.Fatal("valid before start")
	}
	r.OnSenderReport(1<<32, 5000)
	now := time.Unix(0, 0)
	out := make([]float32, frame10)
	pl := make([]byte, 6)
	for i := 0; i < 100; i++ {
		h := rtp.Header{PayloadType: 111, SequenceNumber: uint16(i), Timestamp: uint32(i * 960)}
		r.Insert(now, &h, tonePayload(pl, h.Timestamp, 960))
		r.GetAudio(now, out)
		r.GetAudio(now.Add(10*time.Millisecond), out)
		now = now.Add(20 * time.Millisecond)
	}
	p := r.Playout()
	if !p.Valid || !p.HaveSR || p.SRRTP != 5000 || p.ClockRate != 48000 {
		t.Fatalf("playout %+v", p)
	}
	// About 99*960 minus the playout delay.
	if d := int64(99*960) - int64(p.RTPTimestamp); d < 0 || d > 48*60 {
		t.Errorf("playout ts %d, %d behind the newest", p.RTPTimestamp, d)
	}
}

func TestManyChannelsLargeDelay(t *testing.T) {
	s := New(Config{Decoder: func(uint8) audio.Decoder { return newToneDecoder(2) }})
	s.SetMinimumDelay(time.Second)
	out := make([]float32, 8*frame10)
	now := time.Unix(0, 0)
	var b [6]byte
	for i := 0; i < 200; i++ {
		h := rtp.Header{PayloadType: 111, SequenceNumber: uint16(i), Timestamp: uint32(i * 960)}
		s.Insert(now, &h, tonePayload(b[:], h.Timestamp, 960))
		s.GetAudio(now, out)
		now = now.Add(10 * time.Millisecond)
		s.GetAudio(now, out)
		now = now.Add(10 * time.Millisecond)
	}
	if st := s.Stats(); st.TargetDelay != time.Second || st.CurrentDelay < 500*time.Millisecond {
		t.Errorf("target %v, delay %v", st.TargetDelay, st.CurrentDelay)
	}
}
