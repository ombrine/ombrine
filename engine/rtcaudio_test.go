package engine

import (
	"fmt"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/media/mstream"
	"browser/platform"
	"browser/profile"
	"browser/rtc"
	"browser/webapi"
)

// fakeOut is a platform.AudioStream that records what it plays.
type fakeOut struct {
	mu      sync.Mutex
	cfg     platform.AudioConfig
	frames  int64
	lag     int64 // frames written but not yet played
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
	return max(o.frames-o.lag, 0), time.Now()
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

// isolateStreams gives the test its own page-stream registry, so streams
// left open by other tests (pages never closed) are not moved by its
// captures; they are registered again afterwards.
func isolateStreams(t *testing.T) {
	callAudio.mu.Lock()
	saved := callAudio.streams
	callAudio.streams = nil
	callAudio.mu.Unlock()
	t.Cleanup(func() {
		for s := range saved {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				continue
			}
			callAudio.mu.Lock()
			if callAudio.streams == nil {
				callAudio.streams = map[*callStream]struct{}{}
			}
			callAudio.streams[s] = struct{}{}
			callAudio.mu.Unlock()
		}
	})
}

// registerVoice registers vo as an open VoiceProcessingIO capture (as
// openCallInput does) and returns its unregistration (as callInput.Close
// does before closing the capture).
func registerVoice(t *testing.T, vo platform.VoiceOutputter) func() {
	t.Helper()
	in := &callInput{vo: vo}
	addVoice(in)
	return func() { removeVoice(in) }
}

// TestCallStreamFollowsVoiceOutput: a page output stream moves to the
// voice output of a VoiceProcessingIO capture when one opens (so the OS
// cancels the echo of call audio), back to a normal output when the
// voice output ends with its capture, keeping Position monotonic, the
// pause state and its own Done.
func TestCallStreamFollowsVoiceOutput(t *testing.T) {
	watchdog(t, 30*time.Second)
	isolateStreams(t)
	// The checks look at this stream's own outputs (callStream.cur), not
	// at the last output the fakes opened: pages left open by earlier
	// tests can open page streams meanwhile (media elements, audio
	// contexts), which get outputs from the same fakes.
	normals := fakeNormals(t)

	s, warn, err := openPageAudio(platform.AudioConfig{SampleRate: 48000, Channels: 2})
	if err != nil || warn != nil {
		t.Fatal(err, warn)
	}
	defer s.Close()
	cs := s.(*callStream)
	own := func() *fakeOut {
		t.Helper()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		o, ok := cs.cur.(*fakeOut)
		if !ok {
			t.Fatalf("stream output %T, want a fake", cs.cur)
		}
		return o
	}
	buf := make([]float32, 960) // 10 ms
	write := func() {
		t.Helper()
		if n, err := s.Write(buf); n != len(buf) || err != nil {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	write()
	first := own()
	if !slices.Contains(normals(), first) {
		t.Fatal("first output is not a normal output")
	}
	if w, _, _ := first.count(); w != 1 {
		t.Fatalf("normal output writes %d", w)
	}
	_ = s.Pause()
	vo := &fakeVoice{}
	unregister := registerVoice(t, vo)
	write()
	v := own()
	vo.mu.Lock()
	isVoice := slices.Contains(vo.outs, v)
	vo.mu.Unlock()
	if !isVoice {
		t.Fatal("stream not moved to the voice output")
	}
	if w, _, p := v.count(); w != 1 || !p {
		t.Errorf("voice output: writes %d paused %v", w, p)
	}
	select { // the replaced output is closed in the background
	case <-first.Done():
	case <-time.After(10 * time.Second):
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
	back := own()
	if back == first || !slices.Contains(normals(), back) {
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
	watchdog(t, 60*time.Second)
	fakeCapture(t) // the microphone is the fake capture backend's tone: no audio device
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, false, func(c *Config) { c.OnPermissionRequest = AutoAcceptPermissions })
	t.Cleanup(cp.StopCapture) // before the fake backend goes (cleanups run last-in first-out)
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
	sink := &audioSinkFunc{func(c *mstream.AudioChunk) {
		select {
		case got <- struct{}{}:
		default:
		}
	}}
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

// audioSinkFunc is a comparable (pointer) audio sink.
type audioSinkFunc struct{ f func(*mstream.AudioChunk) }

func (s *audioSinkFunc) OnAudio(c *mstream.AudioChunk) { s.f(c) }

// watchdog fails the whole test binary with every goroutine's stack when
// t (cleanups included) runs longer than d, instead of a silent hang
// until go test's 10 minute timeout.
func watchdog(t *testing.T, d time.Duration) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		select {
		case <-done:
		case <-time.After(d):
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic(fmt.Sprintf("%s still running after %v\n%s", t.Name(), d, buf[:n]))
		}
	}()
}

// fakeNormals replaces openNormalAudio for a test.
func fakeNormals(t *testing.T) func() []*fakeOut {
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
	return func() []*fakeOut {
		nmu.Lock()
		defer nmu.Unlock()
		return append([]*fakeOut(nil), normals...)
	}
}

// TestCallStreamSwitchKeepsUnplayed: audio written to the old stream but
// not played yet is carried over to the new one at a switch, so Position
// keeps counting the content written (a media clock does not fall
// behind); without the kept tail it is counted as played (skipped).
func TestCallStreamSwitchKeepsUnplayed(t *testing.T) {
	watchdog(t, 30*time.Second)
	isolateStreams(t)
	for _, keep := range []bool{true, false} {
		old := keepTail
		keepTail = keep
		normals := fakeNormals(t)
		s, _, err := openPageAudio(platform.AudioConfig{SampleRate: 48000, Channels: 2})
		if err != nil {
			t.Fatal(err)
		}
		// The stream's own outputs (callStream.cur), not the fakes'
		// last: leftover pages' streams can open outputs meanwhile.
		cs := s.(*callStream)
		n0, ok := cs.current().(*fakeOut)
		if !ok || !slices.Contains(normals(), n0) {
			t.Fatalf("stream output %T, want a normal fake", cs.current())
		}
		n0.mu.Lock()
		n0.lag = 1440 // 30 ms queued in the device
		n0.mu.Unlock()
		buf := make([]float32, 960)
		for i := range buf {
			buf[i] = float32(i)
		}
		for i := 0; i < 10; i++ {
			if _, err := s.Write(buf); err != nil {
				t.Fatal(err)
			}
		}
		vo := &fakeVoice{}
		unregister := registerVoice(t, vo)
		if _, err := s.Write(buf); err != nil {
			t.Fatal(err)
		}
		v, ok := cs.current().(*fakeOut)
		vo.mu.Lock()
		onVoice := ok && slices.Contains(vo.outs, v)
		vo.mu.Unlock()
		if !onVoice {
			t.Fatalf("keep %v: stream not moved to the voice output", keep)
		}
		v.mu.Lock()
		got := v.frames
		v.mu.Unlock()
		want := int64(480)
		if keep {
			want += 1440
		}
		if got != want {
			t.Errorf("keep %v: voice output got %d frames, want %d", keep, got, want)
		}
		if f, _ := s.Position(); f != 11*480 {
			t.Errorf("keep %v: position %d after the switch, want %d (all content written)", keep, f, 11*480)
		}
		unregister()
		_ = s.Close()
		keepTail = old
	}
}

// TestCallStreamTwoVoiceCaptures: a page stream stays on the voice output
// of its capture while another capture opens, moves to the other
// capture's voice output (not a normal output) when its own closes, and
// keeps a voice output through a format error.
func TestCallStreamTwoVoiceCaptures(t *testing.T) {
	watchdog(t, 30*time.Second)
	isolateStreams(t)
	fakeNormals(t) // a normal output would not be one of the voice fakes
	vo1, vo2 := &fakeVoice{}, &fakeVoice{}
	un1 := registerVoice(t, vo1)
	s, _, err := openPageAudio(platform.AudioConfig{SampleRate: 48000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The checks look at the stream's own output (callStream.cur), not at
	// the fakes' last: leftover pages' streams can open outputs meanwhile.
	cs := s.(*callStream)
	ownIn := func(vo *fakeVoice) *fakeOut {
		o, ok := cs.current().(*fakeOut)
		vo.mu.Lock()
		defer vo.mu.Unlock()
		if !ok || !slices.Contains(vo.outs, o) {
			return nil
		}
		return o
	}
	buf := make([]float32, 480)
	if _, err := s.Write(buf); err != nil {
		t.Fatal(err)
	}
	un2 := registerVoice(t, vo2)
	defer un2()
	if _, err := s.Write(buf); err != nil {
		t.Fatal(err)
	}
	v1 := ownIn(vo1)
	if v1 == nil {
		t.Fatal("moved off the first capture's voice output while it is open")
	}
	// the first capture closes: its voice output fails
	un1()
	v1.mu.Lock()
	v1.fail = platform.ErrAudioLost
	v1.mu.Unlock()
	if _, err := s.Write(buf); err != nil {
		t.Fatal(err)
	}
	v2 := ownIn(vo2)
	if v2 == nil {
		t.Fatal("after the first capture closed: not on the second capture's voice output")
	}
	// a format error is the caller's: the voice output stays
	v2.mu.Lock()
	v2.fail = platform.ErrAudioFormat
	v2.mu.Unlock()
	if _, err := s.Write(buf); err == nil {
		t.Error("format error not returned")
	}
	if _, closed, _ := v2.count(); closed || ownIn(vo2) != v2 {
		t.Errorf("format error: voice output closed %v, stream still on it %v", closed, ownIn(vo2) == v2)
	}
	if f, _ := s.Position(); f != 3*480 {
		t.Errorf("position %d, want %d", f, 3*480)
	}
}

// blockOut is a normal output whose Write blocks until it is closed.
type blockOut struct {
	*fakeOut
	entered chan struct{}
}

func (o *blockOut) Write(p []float32) (int, error) {
	close(o.entered)
	<-o.done
	return 0, platform.ErrAudioClosed
}

// TestCallStreamsMoveAtOnce: opening a VoiceProcessingIO capture moves
// every page stream onto a voice output at once, also paused and idle
// ones (no ordinary output stays open during the call); a stream opened
// during the call gets a voice output; before the capture closes, the
// streams that play move back to normal outputs, a paused one only when
// it resumes (no output is opened for a stream that plays nothing).
//
// The checks look at each stream's own output (callStream.cur), checked to
// be one the fakes opened, not at how many outputs the fakes opened: pages
// left open by earlier tests can open page streams meanwhile, which get
// outputs from the same fakes.
func TestCallStreamsMoveAtOnce(t *testing.T) {
	watchdog(t, 30*time.Second)
	isolateStreams(t)
	normals := fakeNormals(t)
	vo := &fakeVoice{}
	cfg := platform.AudioConfig{SampleRate: 48000, Channels: 2}
	open := func() *callStream {
		t.Helper()
		s, _, err := openPageAudio(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s.(*callStream)
	}
	own := func(s *callStream) *fakeOut {
		t.Helper()
		o, ok := s.current().(*fakeOut)
		if !ok {
			t.Fatalf("stream output %T, want a fake", s.current())
		}
		return o
	}
	isNormal := func(o *fakeOut) bool { return slices.Contains(normals(), o) }
	isVoice := func(o *fakeOut) bool {
		vo.mu.Lock()
		defer vo.mu.Unlock()
		return slices.Contains(vo.outs, o)
	}
	voOf := func(s *callStream) platform.VoiceOutputter {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.vo
	}
	buf := make([]float32, 960)
	playing, paused, idle := open(), open(), open()
	defer playing.Close()
	defer paused.Close()
	defer idle.Close()
	playing.Write(buf)
	paused.Write(buf)
	paused.Pause()
	streams := []*callStream{playing, paused, idle}
	var before []*fakeOut
	for i, s := range streams {
		o := own(s)
		if !isNormal(o) || slices.Contains(before, o) {
			t.Fatalf("stream %d: not on a normal output of its own", i)
		}
		before = append(before, o)
	}
	unregister := registerVoice(t, vo)
	for i, n := range before { // the old outputs close in the background
		select {
		case <-n.Done():
		case <-time.After(10 * time.Second):
			t.Errorf("normal output %d still open during the call", i)
		}
	}
	var voices []*fakeOut
	for i, s := range streams {
		o := own(s)
		if !isVoice(o) || slices.Contains(voices, o) {
			t.Fatalf("stream %d: not on a voice output of its own after the capture opened", i)
		}
		voices = append(voices, o)
	}
	if _, _, p := own(paused).count(); !p {
		t.Error("the paused stream's voice output is not paused")
	}
	late := open()
	defer late.Close()
	if o := own(late); !isVoice(o) || slices.Contains(voices, o) {
		t.Fatalf("stream opened during the call: on a voice output of its own %v", isVoice(o))
	}
	// the capture closes: the playing streams move back first
	unregister()
	for i, s := range []*callStream{playing, idle, late} {
		if o := own(s); !isNormal(o) || slices.Contains(before, o) || voOf(s) != nil {
			t.Fatalf("stream %d after the call: on a new normal output %v", i, isNormal(o) && !slices.Contains(before, o))
		}
	}
	if _, onVoice := voOf(paused).(*fakeVoice); !onVoice || !isVoice(own(paused)) {
		t.Fatal("the paused stream left its voice output before playing again")
	}
	paused.Resume()
	if o := own(paused); !isNormal(o) || slices.Contains(before, o) || voOf(paused) != nil {
		t.Fatalf("after Resume: on a new normal output %v, on voice %v", isNormal(o), voOf(paused) != nil)
	}
	if _, err := playing.Write(buf); err != nil {
		t.Fatal(err)
	}
	if f, _ := playing.Position(); f != 2*480 {
		t.Errorf("position %d, want %d", f, 2*480)
	}
}

// TestCallStreamBlockedWriteFollows: a Write blocked on a normal output
// when a capture opens continues on the voice output (the move closes the
// old output) instead of failing. It follows the stream's own outputs:
// streams of pages left open by earlier tests can open outputs from the
// same fakes meanwhile.
func TestCallStreamBlockedWriteFollows(t *testing.T) {
	watchdog(t, 30*time.Second)
	isolateStreams(t)
	old := openNormalAudio
	openNormalAudio = func(c platform.AudioConfig) (platform.AudioStream, error, error) {
		return &blockOut{fakeOut: newFakeOut(c), entered: make(chan struct{})}, nil, nil
	}
	t.Cleanup(func() { openNormalAudio = old })
	s, _, err := openPageAudio(platform.AudioConfig{SampleRate: 48000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cs := s.(*callStream)
	b, ok := cs.current().(*blockOut)
	if !ok {
		t.Fatalf("stream output %T, want a blocking fake", cs.current())
	}
	type res struct {
		n   int
		err error
	}
	got := make(chan res, 1)
	go func() {
		n, err := s.Write(make([]float32, 480))
		got <- res{n, err}
	}()
	<-b.entered
	vo := &fakeVoice{}
	defer registerVoice(t, vo)()
	r := <-got
	if r.n != 480 || r.err != nil {
		t.Fatalf("blocked write returned %d, %v", r.n, r.err)
	}
	v, ok := cs.current().(*fakeOut)
	vo.mu.Lock()
	onVoice := ok && slices.Contains(vo.outs, v)
	vo.mu.Unlock()
	if !onVoice {
		t.Fatal("no voice output")
	}
	if w, _, _ := v.count(); w != 1 {
		t.Fatalf("voice output writes %d", w)
	}
}

// TestRTCPrefsDefaultAndOverride: WebRTC is on for a profile that never
// used the switch; the settings form stores the switch only once it is
// used (saving another setting keeps following the default); the
// command-line override changes Enabled only.
func TestRTCPrefsDefaultAndOverride(t *testing.T) {
	ps := profile.OpenInMemory().Prefs()
	c := &SettingsContext{Prefs: ps}
	if r := rtc.ParsePrefs(ps.Extra(rtc.PrefsKey)); !r.Enabled {
		t.Fatal("WebRTC off in a new profile")
	}
	// another setting saved with the switch untouched (still checked)
	mediaSettingsAction(c, url.Values{"op": {"rtc"}, "enabled": {"on"}, "iph": {rtc.IPHandlingPublicInterfaceOnly}})
	if raw := string(ps.Extra(rtc.PrefsKey)); strings.Contains(raw, "enabled") {
		t.Errorf("switch stored without being used: %s", raw)
	}
	// the switch turned off
	mediaSettingsAction(c, url.Values{"op": {"rtc"}, "iph": {rtc.IPHandlingPublicInterfaceOnly}})
	r := rtc.ParsePrefs(ps.Extra(rtc.PrefsKey))
	if r.Enabled || !r.EnabledChosen || r.IPHandling != rtc.IPHandlingPublicInterfaceOnly {
		t.Errorf("after turning it off: %+v", r)
	}
	// -webrtc forces it on and keeps the profile's other settings
	on := true
	SetRTCEnabledOverride(&on)
	defer SetRTCEnabledOverride(nil)
	p := &Page{} // no profile: the process defaults
	SetDefaultRTCPrefs(rtc.Prefs{IPHandling: rtc.IPHandlingDisableNonProxiedUDP})
	defer SetDefaultRTCPrefs(rtc.DefaultPrefs())
	if got := p.rtcPrefs(); !got.Enabled || got.IPHandling != rtc.IPHandlingDisableNonProxiedUDP {
		t.Errorf("override: %+v", got)
	}
}
