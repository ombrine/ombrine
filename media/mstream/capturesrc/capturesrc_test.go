package capturesrc

import (
	"math"
	"sync"
	"testing"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/platform"
	"browser/platform/headless"
)

var t0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func fakeSet(t *testing.T) (*headless.CaptureSet, *headless.ManualClock) {
	t.Helper()
	clk := headless.NewManualClock(t0)
	s, err := headless.NewCaptureSet(headless.CaptureOptions{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	restore := platform.SetCaptureBackend(s)
	t.Cleanup(restore)
	return s, clk
}

type frames struct {
	mu     sync.Mutex
	sizes  [][2]int
	marks  []uint16
	lumaY0 []byte
	times  []time.Time
}

func (f *frames) OnFrame(v *video.Frame, captured time.Time) {
	m, _, _ := headless.ReadMarker(v.Y, v.YStride, v.Width, v.Height)
	f.mu.Lock()
	f.sizes = append(f.sizes, [2]int{v.Width, v.Height})
	f.marks = append(f.marks, m)
	f.lumaY0 = append(f.lumaY0, v.Y[v.YStride*(v.Height/2)+v.Width/2])
	f.times = append(f.times, captured)
	f.mu.Unlock()
}

func (f *frames) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sizes)
}

func parse(t *testing.T, m map[string]any) mstream.Constraints {
	t.Helper()
	c, _, err := mstream.ParseConstraints(mstream.ValueOf(m))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOpenCameraTrackAdapts(t *testing.T) {
	set, clk := fakeSet(t)
	c := parse(t, map[string]any{"width": map[string]any{"exact": 320.0}, "frameRate": 15.0})
	tracks, err := Open(Request{Video: true, VideoConstraints: c})
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 1 {
		t.Fatalf("%d tracks", len(tracks))
	}
	tr := tracks[0]
	st := tr.Settings()
	// native 320x240@15 exists on the synthetic camera: picked without scaling
	if st.Width != 320 || st.Height != 240 || st.FrameRate != 15 || st.ResizeMode != "none" || st.DeviceID != headless.FakeCameraID {
		t.Fatalf("settings %+v", st)
	}
	if tr.Label() != "fake_device_0" {
		t.Fatalf("label %q", tr.Label())
	}
	// clone with a smaller exact size: crop-and-scale from the same source
	cl := tr.Clone()
	if err := cl.ApplyConstraints(parse(t, map[string]any{"width": map[string]any{"exact": 160.0}, "height": map[string]any{"exact": 90.0}})); err != nil {
		t.Fatal(err)
	}
	var a, b frames
	tr.AddVideoSink(&a)
	cl.AddVideoSink(&b)
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(time.Second)
	clk.WaitSleepers(1, 5*time.Second)
	// frames 0..15 of the first second; frame 0 may come out before the
	// sinks were added (the camera starts at Open)
	if a.n() < 15 || a.n() > 16 || b.n() < 15 || b.n() > 16 {
		t.Fatalf("frames %d %d, want 16 (15) each", a.n(), b.n())
	}
	for i := range b.sizes {
		if b.sizes[i] != [2]int{160, 90} {
			t.Fatalf("clone frame %d size %v", i, b.sizes[i])
		}
	}
	first := 16 - a.n()
	for i := range a.sizes {
		if a.sizes[i] != [2]int{320, 240} {
			t.Fatalf("frame %d size %v", i, a.sizes[i])
		}
		if a.marks[i] != uint16(first+i) {
			t.Fatalf("frame %d marker %d", i, a.marks[i])
		}
	}
	// disabled: black frames of the same size
	cl.SetEnabled(false)
	clk.Advance(200 * time.Millisecond)
	clk.WaitSleepers(1, 5*time.Second)
	b.mu.Lock()
	last := b.lumaY0[len(b.lumaY0)-1]
	sz := b.sizes[len(b.sizes)-1]
	b.mu.Unlock()
	if last != 0 || sz != [2]int{160, 90} {
		t.Fatalf("disabled frame luma %d size %v", last, sz)
	}
	// stopping one track keeps the device; the last one closes it
	tr.Stop()
	if set.OpenCount(headless.FakeCameraID) != 1 {
		t.Fatal("device closed with a live clone")
	}
	cl.Stop()
	if set.OpenCount(headless.FakeCameraID) != 0 {
		t.Fatal("device still open after the last track stopped")
	}
	if !tr.StoppedLocally() || tr.ReadyState() != mstream.Ended {
		t.Fatal("stop state")
	}
}

func TestCameraDecimationAndUnplug(t *testing.T) {
	set, clk := fakeSet(t)
	tracks, err := Open(Request{Video: true, VideoConstraints: parse(t, map[string]any{
		"width": 640.0, "height": 480.0, "frameRate": map[string]any{"max": 10.0}})})
	if err != nil {
		t.Fatal(err)
	}
	tr := tracks[0]
	if st := tr.Settings(); st.FrameRate != 10 || st.Width != 640 {
		t.Fatalf("settings %+v", st)
	}
	var f frames
	tr.AddVideoSink(&f)
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(2 * time.Second)
	clk.WaitSleepers(1, 5*time.Second)
	// the native 640x480@15 mode is decimated to 10 fps
	if n := f.n(); n < 19 || n > 22 {
		t.Fatalf("%d frames in 2 s at max 10 fps", n)
	}
	ended := make(chan struct{})
	tr.OnEnded(func() { close(ended) })
	set.Unplug(headless.FakeCameraID)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("track did not end after unplug")
	}
	if tr.StoppedLocally() {
		t.Fatal("unplug reported as a local stop")
	}
}

func TestOpenErrors(t *testing.T) {
	set, _ := fakeSet(t)
	if _, err := Open(Request{Video: true, VideoConstraints: parse(t, map[string]any{"width": map[string]any{"min": 5000.0}})}); err == nil || err.Name != "OverconstrainedError" || err.Constraint != "width" {
		t.Fatalf("got %v", err)
	}
	set.Deny(platform.VideoInput, true)
	if _, err := Open(Request{Video: true}); err == nil || err.Name != "NotAllowedError" {
		t.Fatalf("denied: got %v", err)
	}
	set.Deny(platform.VideoInput, false)
	set.Unplug(headless.FakeCameraID)
	if _, err := Open(Request{Audio: true, Video: true}); err == nil || err.Name != "NotFoundError" {
		t.Fatalf("unplugged: got %v", err)
	}
	if set.OpenCount(headless.FakeMicID) != 0 {
		t.Fatal("microphone left open after a failed request")
	}
}

type collector struct {
	mu      sync.Mutex
	samples []float32
	rate    int
}

func (c *collector) OnAudio(ch *mstream.AudioChunk) {
	c.mu.Lock()
	c.samples = append(c.samples, ch.Data...)
	c.rate = ch.SampleRate
	c.mu.Unlock()
}

func TestMicrophoneTone(t *testing.T) {
	set, clk := fakeSet(t)
	tracks, err := Open(Request{Audio: true})
	if err != nil {
		t.Fatal(err)
	}
	tr := tracks[0]
	st := tr.Settings()
	if !st.EchoCancellation || st.SampleRate != 48000 || st.ChannelCount != 1 || st.DeviceID != headless.FakeMicID {
		t.Fatalf("settings %+v", st)
	}
	var c collector
	tr.AddAudioSink(&c)
	clk.WaitSleepers(1, 5*time.Second)
	for i := 0; i < 50; i++ {
		clk.Advance(10 * time.Millisecond)
		clk.WaitSleepers(1, 5*time.Second)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.samples) >= 24000 })
	c.mu.Lock()
	s := append([]float32(nil), c.samples[2400:24000]...) // skip the first 50 ms burst
	c.mu.Unlock()
	if f := zeroCrossFreq(s, 48000); math.Abs(f-440) > 5 {
		t.Fatalf("tone at %.1f Hz", f)
	}
	tr.SetEnabled(false)
	n0 := len(c.samples)
	for i := 0; i < 5; i++ {
		clk.Advance(10 * time.Millisecond)
		clk.WaitSleepers(1, 5*time.Second)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.samples) >= n0+1920 })
	c.mu.Lock()
	for _, v := range c.samples[n0+480 : n0+1920] {
		if v != 0 {
			c.mu.Unlock()
			t.Fatal("disabled track not silent")
		}
	}
	c.mu.Unlock()
	tr.Stop()
	waitFor(t, func() bool { return set.OpenCount(headless.FakeMicID) == 0 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func zeroCrossFreq(s []float32, rate int) float64 {
	n := 0
	for i := 1; i < len(s); i++ {
		if (s[i-1] < 0) != (s[i] < 0) {
			n++
		}
	}
	return float64(n) / 2 / (float64(len(s)) / float64(rate))
}

// TestEngineSources: the engine picks the device and makes tracks with
// mstream.NewTrack; the selection still applies.
func TestEngineSources(t *testing.T) {
	set, _ := fakeSet(t)
	devs, err := platform.Devices()
	if err != nil {
		t.Fatal(err)
	}
	var cam, mic platform.DeviceInfo
	for _, d := range devs {
		switch d.Kind {
		case platform.VideoInput:
			cam = d
		case platform.AudioInput:
			mic = d
		}
	}
	var s Sources
	src, err := s.Camera(cam, parse(t, map[string]any{"width": map[string]any{"exact": 160.0}, "height": map[string]any{"exact": 90.0}}))
	if err != nil {
		t.Fatal(err)
	}
	tr := mstream.NewTrack(src)
	st := tr.Settings()
	if st.Width != 160 || st.Height != 90 || st.ResizeMode != mstream.ResizeCropAndScale || len(tr.Constraints().Basic) != 2 {
		t.Fatalf("camera track settings %+v constraints %+v", st, tr.Constraints())
	}
	if _, err := s.Camera(cam, parse(t, map[string]any{"width": map[string]any{"min": 9999.0}})); err == nil {
		t.Fatal("overconstrained camera opened")
	} else if oe, ok := err.(*mstream.OverconstrainedError); !ok || oe.Constraint != "width" {
		t.Fatalf("error %v", err)
	}
	asrc, err := s.Microphone(mic, parse(t, map[string]any{"echoCancellation": false}))
	if err != nil {
		t.Fatal(err)
	}
	at := mstream.NewTrack(asrc)
	if as := at.Settings(); as.EchoCancellation || as.SampleRate <= 0 {
		t.Fatalf("mic settings %+v", as)
	}
	tr.Stop()
	at.Stop()
	if set.OpenCount(headless.FakeCameraID) != 0 || set.OpenCount(headless.FakeMicID) != 0 {
		t.Fatal("devices still open")
	}
}
