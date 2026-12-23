package vjb

import (
	"bytes"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/rtp"
)

func checkOrder(t *testing.T, got []int) {
	t.Helper()
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Fatalf("frame %d delivered after %d (index %d)", got[i], got[i-1], i)
		}
	}
}

func TestInOrderAssembly(t *testing.T) {
	s := New(Config{Depacketizer: testDepacketizer{}})
	snd := newSender()
	now := time.Unix(0, 0)
	var frames [][]byte
	for i := 0; i < 50; i++ {
		var want []byte
		for _, p := range snd.nextFrame() {
			want = append(want, p.payload[testHdr:]...)
			s.Insert(now, &p.h, p.payload, false)
		}
		frames = append(frames, want)
		now = now.Add(33 * time.Millisecond)
	}
	got := 0
	for i := 0; i < 200; i++ {
		f, _ := s.NextFrame(now.Add(time.Duration(i) * 10 * time.Millisecond))
		if f == nil {
			continue
		}
		if !bytes.Equal(f.Sample.Data, frames[got]) {
			t.Fatalf("frame %d: data mismatch (%d vs %d bytes)", got, len(f.Sample.Data), len(frames[got]))
		}
		if (got == 0) != f.Sample.Key {
			t.Errorf("frame %d key=%v", got, f.Sample.Key)
		}
		got++
	}
	if got != 50 {
		t.Fatalf("delivered %d of 50", got)
	}
	fb, _ := s.Poll(now)
	if len(fb.Nack) != 0 || fb.KeyFrameRequest {
		t.Errorf("feedback on a clean stream: %+v", fb)
	}
	st := s.Stats()
	if st.FramesReceived != 50 || st.KeyFramesReceived != 1 || st.PacketsLost != 0 {
		t.Errorf("stats %+v", st)
	}
}

func TestReorderDuplicate(t *testing.T) {
	c := newCallSim(vnet.LinkConfig{Delay: 20 * time.Millisecond, Jitter: 25 * time.Millisecond, Duplicate: 0.05, Reorder: 0.05}, 1, Config{})
	c.run(10 * time.Second)
	checkOrder(t, c.delivered)
	st := c.rx.Stats()
	t.Logf("delivered %d frames, nacks %d, plis %d, dup %d, jitter %v, delay %v, freezes %d", len(c.delivered), c.nacks, len(c.plis), st.PacketsDuplicated, st.Jitter, st.CurrentDelay, st.FreezeCount)
	if len(c.delivered) < 290 {
		t.Errorf("delivered %d of ~300 frames", len(c.delivered))
	}
	if len(c.plis) != 0 {
		t.Errorf("%d key frame requests without loss", len(c.plis))
	}
	if st.PacketsDuplicated == 0 {
		t.Errorf("no duplicates seen")
	}
	if st.FreezeCount != 0 {
		t.Errorf("%d freezes", st.FreezeCount)
	}
}

func TestLossWithNack(t *testing.T) {
	c := newCallSim(vnet.LinkConfig{Delay: 25 * time.Millisecond, Jitter: 10 * time.Millisecond, Loss: 0.05}, 2, Config{})
	c.rx.SetRTT(55 * time.Millisecond)
	c.run(20 * time.Second)
	checkOrder(t, c.delivered)
	st := c.rx.Stats()
	t.Logf("delivered %d frames, nack packets %d (%d seqs), plis %d %v, lost %d, freezes %d (%v), delay %v",
		len(c.delivered), st.NackCount, st.NackedPackets, len(c.plis), c.plis, st.PacketsLost, st.FreezeCount, st.TotalFreezesDuration, st.CurrentDelay)
	if len(c.delivered) < 590 {
		t.Errorf("delivered %d of ~600 frames: NACK did not repair 5%% loss", len(c.delivered))
	}
	if st.NackCount == 0 {
		t.Errorf("no NACKs")
	}
	// 2 % loss acceptance: recovery without a visible freeze over 300 ms.
	if st.TotalFreezesDuration > 300*time.Millisecond {
		t.Errorf("freezes %v", st.TotalFreezesDuration)
	}
}

func TestLostKeyFrameOnePLIPerSecond(t *testing.T) {
	c := newCallSim(vnet.LinkConfig{Delay: 20 * time.Millisecond}, 3, Config{})
	c.dropFrame = func(frame int, rtx bool) bool { return frame == 0 } // first key frame and its retransmissions
	c.ignorePLIFor = 3 * time.Second                                   // PLIs at ~0.25, 1.25, 2.25 s go unanswered
	c.run(8 * time.Second)
	t.Logf("PLIs at %v", c.plis)
	if len(c.plis) != 4 {
		t.Fatalf("%d key frame requests, want 4 (one per second while unanswered)", len(c.plis))
	}
	for i := 1; i < len(c.plis); i++ {
		if d := c.plis[i].Sub(c.plis[i-1]); d < time.Second || d > 1100*time.Millisecond {
			t.Errorf("PLI interval %v", d)
		}
	}
	if len(c.delivered) == 0 || c.delivered[0] < 80 {
		t.Fatalf("decoding did not resume at the requested key frame: %v", c.delivered[:min(5, len(c.delivered))])
	}
	checkOrder(t, c.delivered)
}

func TestTemporalLayers(t *testing.T) {
	c := newCallSim(vnet.LinkConfig{Delay: 20 * time.Millisecond}, 4, Config{})
	c.snd.layers = 3
	// An SFU drops the top layer: TL0 and TL1 frames keep decoding.
	c.dropFrame = func(frame int, rtx bool) bool { return frame > 0 && frame%4 != 0 && frame%2 == 1 }
	c.run(5 * time.Second)
	checkOrder(t, c.delivered)
	tl0 := 0
	for _, n := range c.delivered {
		if n%4 == 0 {
			tl0++
		}
	}
	t.Logf("delivered %d frames (%d TL0), plis %d", len(c.delivered), tl0, len(c.plis))
	if tl0 < 36 {
		t.Errorf("only %d TL0 frames delivered after dropping TL2", tl0)
	}
	if len(c.plis) != 0 {
		t.Errorf("%d key frame requests: losing a droppable layer must not stall", len(c.plis))
	}
}

func TestJitterDelay(t *testing.T) {
	for _, j := range []time.Duration{0, 20 * time.Millisecond, 50 * time.Millisecond} {
		c := newCallSim(vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: j}, 5, Config{})
		c.run(15 * time.Second)
		st := c.rx.Stats()
		late := 0
		for i, rt := range c.renderTimes {
			if c.deliverTimes[i].Sub(c.start) < 2*time.Second {
				continue // warm-up: the jitter histogram is still filling
			}
			// Decoding (3 ms) must finish before the frame goes to the sinks
			// (render delay 10 ms before its render time).
			if c.deliverTimes[i].Add(3 * time.Millisecond).After(rt.Add(-9 * time.Millisecond)) {
				late++
			}
		}
		var gd time.Duration
		for _, d := range c.glassDelay[len(c.glassDelay)/2:] {
			gd += d
		}
		gd /= time.Duration(len(c.glassDelay) - len(c.glassDelay)/2)
		t.Logf("jitter %v: estimate %v, applied delay %v (budget 10-40 ms + network), capture->render %v, late %d/%d, freezes %d",
			j, st.Jitter, st.CurrentDelay, gd, late, len(c.renderTimes), st.FreezeCount)
		if st.CurrentDelay > j+40*time.Millisecond {
			t.Errorf("jitter %v: delay %v", j, st.CurrentDelay)
		}
		if late > len(c.renderTimes)*4/100 {
			t.Errorf("jitter %v: %d frames past their render time", j, late)
		}
	}
}

func TestPlayoutDelayExtension(t *testing.T) {
	s := New(Config{Depacketizer: testDepacketizer{}, PlayoutDelayExtID: 5})
	snd := newSender()
	now := time.Unix(0, 0)
	for _, p := range snd.nextFrame() {
		h := p.h
		h.Ext = []rtp.Extension{{ID: 5, Value: []byte{0, 0, 0}}} // min 0, max 0
		s.Insert(now, &h, p.payload, false)
	}
	f, _ := s.NextFrame(now)
	if f == nil || !f.RenderTime.Equal(now) {
		t.Fatalf("playout-delay 0/0 must render immediately: %+v", f)
	}
}

func TestNackListOverflowAndBufferFlush(t *testing.T) {
	lim := rtc.Limits{MaxNACKList: 100, MaxPacketBufferPackets: 64, MaxFrameBufferFrames: 8}
	s := New(Config{Depacketizer: testDepacketizer{}, Limits: lim})
	snd := newSender()
	now := time.Unix(0, 0)
	for _, p := range snd.nextFrame() {
		s.Insert(now, &p.h, p.payload, false)
	}
	// A sequence jump beyond the NACK list.
	snd.seq += 500
	for _, p := range snd.nextFrame() {
		s.Insert(now, &p.h, p.payload, false)
	}
	fb, _ := s.Poll(now)
	if !fb.KeyFrameRequest || len(fb.Nack) != 0 {
		t.Fatalf("after a 500-packet jump: %+v", fb)
	}
	// Frames never pulled: the frame buffer overflows and flushes.
	for i := 0; i < 20; i++ {
		for _, p := range snd.nextFrame() {
			s.Insert(now, &p.h, p.payload, false)
		}
	}
	st := s.Stats()
	if st.BufferFlushes == 0 {
		t.Errorf("no flush: %+v", st)
	}
	s.mu.Lock()
	n := len(s.frames)
	s.mu.Unlock()
	if n > 8 {
		t.Errorf("%d frames buffered", n)
	}
}

func TestRawDepacketizerFallback(t *testing.T) {
	s := New(Config{Codec: "x-unknown"})
	now := time.Unix(0, 0)
	for i := 0; i < 10; i++ {
		for k := 0; k < 3; k++ {
			h := rtp.Header{SequenceNumber: uint16(i*3 + k), Timestamp: uint32(i * 3000), Marker: k == 2}
			s.Insert(now, &h, []byte{byte(i), byte(k)}, false)
		}
	}
	n := 0
	for i := 0; i < 20; i++ {
		if f, _ := s.NextFrame(now.Add(time.Second)); f != nil {
			if len(f.Sample.Data) != 6 || f.Sample.Data[0] != byte(n) {
				t.Fatalf("frame %d: %x", n, f.Sample.Data)
			}
			n++
		}
	}
	if n != 10 {
		t.Fatalf("delivered %d of 10", n)
	}
}

func TestZeroAllocSteadyState(t *testing.T) {
	s := New(Config{Depacketizer: testDepacketizer{}})
	snd := newSender()
	var frames [][]sentPacket
	for i := 0; i < 500; i++ {
		frames = append(frames, snd.nextFrame())
	}
	now := time.Unix(0, 0)
	i := 0
	var h rtp.Header
	step := func() {
		for _, p := range frames[i] {
			h = p.h
			s.Insert(now, &h, p.payload, false)
		}
		s.Poll(now)
		if f, _ := s.NextFrame(now.Add(200 * time.Millisecond)); f != nil {
			s.Release(f)
		}
		now = now.Add(33 * time.Millisecond)
		i++
	}
	for j := 0; j < 100; j++ {
		step()
	}
	// The Frame struct itself is the only per-frame allocation.
	if a := testing.AllocsPerRun(300, step); a > 1 {
		t.Errorf("%.1f allocations per frame", a)
	}
}

func BenchmarkSteadyState(b *testing.B) {
	s := New(Config{Depacketizer: testDepacketizer{}})
	snd := newSender()
	frames := make([][]sentPacket, b.N+100)
	for i := range frames {
		frames[i] = snd.nextFrame()
	}
	now := time.Unix(0, 0)
	var h rtp.Header
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, p := range frames[i] {
			h = p.h
			s.Insert(now, &h, p.payload, false)
		}
		s.Poll(now)
		if f, _ := s.NextFrame(now.Add(200 * time.Millisecond)); f != nil {
			s.Release(f)
		}
		now = now.Add(33 * time.Millisecond)
	}
}
