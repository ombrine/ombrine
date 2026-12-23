package engine

import (
	"sync"
	"testing"
	"time"

	"browser/media/mstream"
	"browser/platform"
	"browser/webapi"
)

// fakeOut is a platform.AudioStream that records what it plays.
type fakeOut struct {
	mu      sync.Mutex
	cfg     platform.AudioConfig
	frames  int64
	fail    error // Write returns it once set
	paused  bool
	closed  bool
	done    chan struct{}
	writes  int
	closeMu sync.Once
}

func newFakeOut(c platform.AudioConfig) *fakeOut { return &fakeOut{cfg: c, done: make(chan struct{})} }

func (o *fakeOut) Write(p []float32) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return 0, platform.ErrAudioClosed
	}
	if o.fail != nil {
		return 0, o.fail
	}
	o.writes++
	o.frames += int64(len(p) / max(1, o.cfg.Channels))
	return len(p), nil
}
func (o *fakeOut) Writable() int { return 4800 }
func (o *fakeOut) Position() (int64, time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.frames, time.Now()
}
func (o *fakeOut) Latency() time.Duration { return 0 }
func (o *fakeOut) Pause() error {
	o.mu.Lock()
	o.paused = true
	o.mu.Unlock()
	return nil
}
func (o *fakeOut) Resume() error {
	o.mu.Lock()
	o.paused = false
	o.mu.Unlock()
	return nil
}
func (o *fakeOut) Flush() error { return nil }
func (o *fakeOut) Drain() error { return nil }
func (o *fakeOut) Close() error {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.closeMu.Do(func() { close(o.done) })
	return nil
}
func (o *fakeOut) Done() <-chan struct{}        { return o.done }
func (o *fakeOut) Err() error                   { return nil }
func (o *fakeOut) Config() platform.AudioConfig { return o.cfg }

func (o *fakeOut) count() (writes int, closed, paused bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.writes, o.closed, o.paused
}

// fakeVoice is a capture's voice output (platform.VoiceOutputter).
type fakeVoice struct {
	mu   sync.Mutex
	outs []*fakeOut
}

func (v *fakeVoice) OpenVoiceOutput(c platform.AudioConfig) (platform.AudioStream, error) {
	o := newFakeOut(c)
	v.mu.Lock()
	v.outs = append(v.outs, o)
	v.mu.Unlock()
	return o, nil
}

func (v *fakeVoice) last() *fakeOut {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.outs) == 0 {
		return nil
	}
	return v.outs[len(v.outs)-1]
}

// registerVoice registers vo as an open VoiceProcessingIO capture (as
// openCallInput does) and returns its unregistration.
func registerVoice(t *testing.T, vo platform.VoiceOutputter) func() {
	t.Helper()
	in := &callInput{vo: vo}
	callAudio.mu.Lock()
	callAudio.voice = append(callAudio.voice, in)
	callAudio.mu.Unlock()
	callAudio.gen.Add(1)
	return func() {
		callAudio.mu.Lock()
		for i, x := range callAudio.voice {
			if x == in {
				callAudio.voice = append(callAudio.voice[:i:i], callAudio.voice[i+1:]...)
				break
			}
		}
		callAudio.mu.Unlock()
		callAudio.gen.Add(1)
	}
}

// TestCallStreamFollowsVoiceOutput: a page output stream moves to the
// voice output of a VoiceProcessingIO capture when one opens (so the OS
// cancels the echo of call audio), back to a normal output when the
// voice output ends with its capture, keeping Position monotonic, the
// pause state and its own Done.
func TestCallStreamFollowsVoiceOutput(t *testing.T) {
	var normals []*fakeOut
	var nmu sync.Mutex
	old := openNormalAudio
	openNormalAudio = func(c platform.AudioConfig) (platform.AudioStream, error, error) {
		o := newFakeOut(c)
		nmu.Lock()
		normals = append(normals, o)
		nmu.Unlock()
		return o, nil, nil
	}
	t.Cleanup(func() { openNormalAudio = old })
	lastNormal := func() *fakeOut {
		nmu.Lock()
		defer nmu.Unlock()
		return normals[len(normals)-1]
	}

	s, warn, err := openPageAudio(platform.AudioConfig{SampleRate: 48000, Channels: 2})
	if err != nil || warn != nil {
		t.Fatal(err, warn)
	}
	defer s.Close()
	buf := make([]float32, 960) // 10 ms
	write := func() {
		t.Helper()
		if n, err := s.Write(buf); n != len(buf) || err != nil {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	write()
	first := lastNormal()
	if w, _, _ := first.count(); w != 1 {
		t.Fatalf("normal output writes %d", w)
	}
	_ = s.Pause()
	vo := &fakeVoice{}
	unregister := registerVoice(t, vo)
	write()
	v := vo.last()
	if v == nil {
		t.Fatal("no voice output opened")
	}
	if w, _, p := v.count(); w != 1 || !p {
		t.Errorf("voice output: writes %d paused %v", w, p)
	}
	time.Sleep(10 * time.Millisecond)
	if _, closed, _ := first.count(); !closed {
		t.Error("normal output not closed after the move")
	}
	if f, _ := s.Position(); f != 960 {
		t.Errorf("position %d frames, want 960", f)
	}
	_ = s.Resume()
	// the capture closes: its voice output fails
	unregister()
	v.mu.Lock()
	v.fail = platform.ErrAudioLost
	v.mu.Unlock()
	_ = v.Close()
	write()
	back := lastNormal()
	if back == first {
		t.Fatal("no new normal output after the voice output ended")
	}
	if w, _, p := back.count(); w != 1 || p {
		t.Errorf("normal output again: writes %d paused %v", w, p)
	}
	if f, _ := s.Position(); f != 3*480 {
		t.Errorf("position %d frames, want %d", f, 3*480)
	}
	select {
	case <-s.Done():
		t.Fatal("stream ended with the voice output")
	default:
	}
	_ = s.Close()
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed")
	}
	if _, err := s.Write(buf); err == nil {
		t.Error("write after Close")
	}
}

// TestGetUserMediaProcessedMic: an audio request with the default
// constraints (echo cancellation on) runs through the process audio
// engine and reports the selection's label and processing settings;
// echoCancellation false stays with the unprocessed capture source.
func TestGetUserMediaProcessedMic(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, false, func(c *Config) { c.OnPermissionRequest = AutoAcceptPermissions })
	cp.load(srv.URL + "/")
	r := waitRes(t, cp.gum(webapi.CaptureRequest{Audio: true}))
	if len(r.Tracks) != 1 {
		t.Fatalf("audio: %+v", r)
	}
	tr := r.Tracks[0]
	st := tr.Settings()
	if !st.EchoCancellation || !st.NoiseSuppression || !st.AutoGainControl || st.SampleRate != 48000 || st.DeviceID == "" || tr.Label() == "" {
		t.Errorf("processed settings %+v label %q", st, tr.Label())
	}
	if !rtcAudioEngine().WantsReference() {
		t.Error("no echo reference wanted with a processed microphone")
	}
	got := make(chan struct{}, 1)
	sink := audioSinkFunc(func(c *mstream.AudioChunk) {
		select {
		case got <- struct{}{}:
		default:
		}
	})
	tr.AddAudioSink(sink)
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("no audio from the processed microphone")
	}
	tr.RemoveAudioSink(sink)
	cp.StopCapture()
	deadline := time.Now().Add(2 * time.Second)
	for rtcAudioEngine().WantsReference() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rtcAudioEngine().WantsReference() {
		t.Error("microphone still open after StopCapture")
	}
	off := false
	noEC := mstream.Constraints{Basic: mstream.ConstraintSet{"echoCancellation": {ExactBool: &off}}}
	r = waitRes(t, cp.gum(webapi.CaptureRequest{Audio: true, AudioConstraints: noEC}))
	if len(r.Tracks) != 1 {
		t.Fatalf("audio without processing: %+v", r)
	}
	if st := r.Tracks[0].Settings(); st.EchoCancellation {
		t.Errorf("unprocessed settings %+v", st)
	}
	if rtcAudioEngine().WantsReference() {
		t.Error("unprocessed capture went through the engine")
	}
	cp.StopCapture()
}

type audioSinkFunc func(*mstream.AudioChunk)

func (f audioSinkFunc) OnAudio(c *mstream.AudioChunk) { f(c) }
