package pc_test

import (
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc/pc"
	"browser/rtc/pc/pctest"
)

func probeFake(kind mstream.Kind, send bool) []string {
	if kind == mstream.Audio {
		return []string{pc.TestAudioCodec}
	}
	return []string{pc.TestVideoCodec}
}

func setupFake() {
	pc.AddTestCodecs()
	fake.Register()
	fake.RegisterAudio()
}

type mediaCall struct {
	w      *world
	a, b   *peer
	vs     *fake.VideoSource
	as     *fake.AudioSource
	sink   *fake.FrameSink
	audioB *pc.Receiver
	pipe   *pctest.Pipe
}

func newMediaCall(t *testing.T, link vnet.LinkConfig) *mediaCall {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, pipe := pctest.NewTransportPair(clk, link, 7)
	w := &world{clk: clk, ta: ta, tb: tb}
	m := &mediaCall{w: w, a: w.peer(t, ta, probeFake), b: w.peer(t, tb, probeFake), pipe: pipe}
	m.vs = fake.NewVideoSource(clk, 320, 240, 30)
	m.as = fake.NewAudioSource(clk, 48000)
	_, err := m.a.AddTrack(mstream.NewTrack(m.as), "s")
	must(t, err)
	_, err = m.a.AddTrack(mstream.NewTrack(m.vs), "s")
	must(t, err)
	_, ans := negotiate(t, m.a, m.b)
	if p := parse(t, ans); p.Media[0].Rejected() || p.Media[1].Rejected() {
		t.Fatalf("fake codecs not negotiated:\n%s", ans)
	}
	if len(m.b.o.tracks) != 2 {
		t.Fatalf("ontrack %d", len(m.b.o.tracks))
	}
	m.sink = &fake.FrameSink{}
	for _, tr := range m.b.o.tracks {
		switch tr.Kind() {
		case mstream.Video:
			tr.Receiver().Track().AddVideoSink(m.sink)
		case mstream.Audio:
			m.audioB = tr.Receiver()
		}
	}
	m.vs.Start()
	m.as.Start()
	return m
}

// run advances the virtual clock, pulling remote audio every 10 ms like
// the render loop; it returns the 10 ms blocks that carried sound.
func (m *mediaCall) run(d time.Duration) (audible int) {
	out := make([]float32, 960)
	for el := time.Duration(0); el < d; el += 10 * time.Millisecond {
		m.w.clk.Advance(10 * time.Millisecond)
		if m.audioB.ReadAudio(m.w.clk.Now(), out) {
			for _, v := range out {
				if v > 0.01 || v < -0.01 {
					audible++
					break
				}
			}
		}
	}
	return audible
}

func TestMediaLoopbackClean(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	audible := m.run(3 * time.Second)
	if n := m.sink.Count(); n < 75 {
		t.Fatalf("video frames received %d of ~90", n)
	}
	mk := m.sink.MarkerList()
	for i := 1; i < len(mk); i++ {
		if mk[i] <= mk[i-1] {
			t.Fatalf("markers out of order at %d: %v", i, mk[:i+1])
		}
	}
	if audible < 250 {
		t.Fatalf("audible 10 ms blocks %d of ~300", audible)
	}
	if m.audioB.Track().Muted() {
		t.Fatal("remote audio track still muted")
	}
}

func TestMediaLoopbackLossNACK(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 30 * time.Millisecond, Loss: 0.05})
	m.run(5 * time.Second)
	mk := m.sink.MarkerList()
	n := len(mk)
	gaps := 0
	for i := 1; i < n; i++ {
		if mk[i] != mk[i-1]+1 {
			gaps++
		}
	}
	if n < 120 {
		t.Fatalf("video frames received %d of ~150 at 5%% loss", n)
	}
	if gaps > n/10 {
		t.Fatalf("%d gaps in %d frames: NACK/RTX not repairing", gaps, n)
	}
}

func TestMediaLoopbackJitterReorder(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond, Jitter: 15 * time.Millisecond,
		Reorder: 0.05, Duplicate: 0.02, Loss: 0.02})
	audible := m.run(5 * time.Second)
	mk := m.sink.MarkerList()
	if len(mk) < 120 {
		t.Fatalf("video frames %d of ~150", len(mk))
	}
	for i := 1; i < len(mk); i++ {
		if mk[i] <= mk[i-1] {
			t.Fatalf("frames out of order at %d", i)
		}
	}
	if audible < 400 {
		t.Fatalf("audible blocks %d of ~500", audible)
	}
}

// TestMediaCongestionControl: transport-cc feedback drives the send
// target and the encoder rate. On a 400 kb/s bottleneck the target
// settles below the capacity and the queue stops overflowing; on an open
// link it ramps up from the 300 kb/s start towards the streams' maximum.
func TestMediaCongestionControl(t *testing.T) {
	t.Run("bottleneck", func(t *testing.T) {
		m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond, BandwidthBps: 400_000, QueueBytes: 40_000})
		m.run(20 * time.Second)
		st0 := m.pipe.A.Stats()
		n0 := m.sink.Count()
		m.run(10 * time.Second)
		st1 := m.pipe.A.Stats()
		target := m.a.CCTargetBps()
		delivered := int64(st1.Bytes-st0.Bytes) * 8 / 10
		t.Logf("target %d b/s, delivered %d b/s, queue drops %d (last 10 s), frames %d", target, delivered, st1.QueueDropped-st0.QueueDropped, m.sink.Count()-n0)
		if target <= 0 || target > 400_000 {
			t.Errorf("target %d b/s on a 400 kb/s link", target)
		}
		if target < 150_000 {
			t.Errorf("target %d b/s: backed off too far", target)
		}
		if drops := st1.QueueDropped - st0.QueueDropped; drops > 30 {
			t.Errorf("%d queue drops in the last 10 s: not adapting", drops)
		}
		if f := m.sink.Count() - n0; f < 200 {
			t.Errorf("%d frames in 10 s", f)
		}
	})
	t.Run("open", func(t *testing.T) {
		m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
		m.run(2 * time.Second)
		early := m.a.CCTargetBps()
		m.run(28 * time.Second)
		target := m.a.CCTargetBps()
		t.Logf("target %d b/s after 2 s, %d b/s after 30 s", early, target)
		if early < 600_000 {
			t.Errorf("target %d b/s after 2 s: the start probes did not lift it", early)
		}
		if target < 450_000 {
			t.Errorf("target %d b/s after 30 s on an open link (start 300k, max ~630k)", target)
		}
	})
}

// TestReplaceTrack: replaceTrack(null) stops sending at once (the camera
// must not keep streaming), and replaceTrack(other) sends the other
// track's frames without renegotiation.
func TestReplaceTrack(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 10 * time.Millisecond}, 5)
	w := &world{clk: clk, ta: ta, tb: tb}
	a, b := w.peer(t, ta, probeFake), w.peer(t, tb, probeFake)
	v1 := fake.NewVideoSource(clk, 160, 120, 30)
	s, err := a.AddTrack(mstream.NewTrack(v1), "s")
	must(t, err)
	off := offer(t, a)
	must(t, setLocal(a, "offer", off))
	must(t, setRemote(b, "offer", off))
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	sink := &fake.FrameSink{}
	b.o.tracks[0].Receiver().Track().AddVideoSink(sink)
	v1.Start()
	run := func(d time.Duration) {
		for el := time.Duration(0); el < d; el += 10 * time.Millisecond {
			clk.Advance(10 * time.Millisecond)
		}
	}
	run(2 * time.Second)
	if sink.Count() < 30 {
		t.Fatalf("decoded %d frames before replaceTrack", sink.Count())
	}
	replace := func(tr *mstream.Track) {
		t.Helper()
		var rerr error
		called := false
		s.ReplaceTrack(tr, func(e error) { rerr, called = e, true })
		if !called || rerr != nil {
			t.Fatalf("replaceTrack: called %v, err %v", called, rerr)
		}
	}
	replace(nil)
	run(500 * time.Millisecond) // in flight
	n := sink.Count()
	run(2 * time.Second)
	if d := sink.Count() - n; d > 0 {
		t.Errorf("replaceTrack(null): %d more frames decoded", d)
	}
	v2 := fake.NewVideoSource(clk, 320, 240, 30)
	replace(mstream.NewTrack(v2))
	v2.Start()
	run(time.Second)
	n = sink.Count()
	run(2 * time.Second)
	if d := sink.Count() - n; d < 30 {
		t.Errorf("replaceTrack(other): %d frames in 2 s", d)
	}
	if sink.Last == nil || sink.Last.Width != 320 {
		t.Errorf("receiver decodes %v, want the 320 px track", sink.Last)
	}
}
