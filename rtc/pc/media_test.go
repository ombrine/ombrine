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
