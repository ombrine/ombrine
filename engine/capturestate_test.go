package engine

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/media/mstream"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
	"browser/webapi"
)

// Tests of capturestate.go and tabaudio.go: permission change events,
// revocation, the blocked state, shared cameras, parallel microphones,
// the capture autoplay exception and tab capture settings and audio.

func (cp *capPage) permState(name string) (s string) {
	cp.do(func(d *Doc) { s = webHost{d.ds.h}.PermissionState(name) })
	return
}

// watchPerms counts PermissionWatcher calls of the top document.
func (cp *capPage) watchPerms() *atomic.Int32 {
	var n atomic.Int32
	cp.do(func(d *Doc) { webHost{d.ds.h}.WatchPermissions(func() { n.Add(1) }) })
	return &n
}

func waitPermCalls(t *testing.T, n *atomic.Int32, min int32, what string) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for n.Load() < min {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d watcher calls, want >= %d", what, n.Load(), min)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitEnded(t *testing.T, tracks []*mstream.Track) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for _, tr := range tracks {
		for tr.ReadyState() != mstream.Ended {
			if time.Now().After(deadline) {
				t.Fatal("track still live")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// TestCapturePermissionChanges: permissions.query states follow the
// decisions (prompt, granted after Allow, denied after Block) and the
// watchers run on each change, also for changes made in the settings.
func TestCapturePermissionChanges(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ps := cp.cfg.Profile.Prefs()
	n := cp.watchPerms()
	if a, b := cp.permState("camera"), cp.permState("microphone"); a != "prompt" || b != "prompt" {
		t.Fatalf("before asking: %q %q", a, b)
	}
	ch := cp.gum(camReq)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	waitRes(t, ch)
	waitPermCalls(t, n, 1, "allow this time")
	if a, b := cp.permState("camera"), cp.permState("microphone"); a != "granted" || b != "prompt" {
		t.Fatalf("after Allow: %q %q", a, b)
	}
	// a setting changed elsewhere (about:settings) reaches the page
	c0 := n.Load()
	if err := SetMediaPermission(ps, srv.URL, PermissionMicrophone, profile.ToggleBlock); err != nil {
		t.Fatal(err)
	}
	waitPermCalls(t, n, c0+1, "settings block")
	if s := cp.permState("microphone"); s != "denied" {
		t.Fatalf("after Block: %q", s)
	}
	// an unchanged value notifies nobody
	c1 := n.Load()
	_ = SetMediaPermission(ps, srv.URL, PermissionMicrophone, profile.ToggleBlock)
	time.Sleep(50 * time.Millisecond)
	if n.Load() != c1 {
		t.Fatal("unchanged setting notified")
	}
	if err := ClearMediaPermissions(ps, srv.URL); err != nil {
		t.Fatal(err)
	}
	waitPermCalls(t, n, c1+1, "reset")
	if s := cp.permState("microphone"); s != "prompt" {
		t.Fatalf("after reset: %q", s)
	}
}

// TestCaptureRevokeEndsCapture: resetting or blocking a remembered
// "allow" ends the running capture of that kind (Chromium) and the next
// request asks again.
func TestCaptureRevokeEndsCapture(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ps := cp.cfg.Profile.Prefs()
	ch := cp.gum(webapi.CaptureRequest{Video: true, Audio: true})
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true, Remember: true})
	r := waitRes(t, ch)
	if len(r.Tracks) != 2 {
		t.Fatalf("result %+v", r)
	}
	cp.waitState("camera+mic", func(s CaptureState) bool { return s.Camera && s.Microphone })
	// blocking the camera ends only the camera
	if err := SetMediaPermission(ps, srv.URL, PermissionCamera, profile.ToggleBlock); err != nil {
		t.Fatal(err)
	}
	cp.waitState("mic only", func(s CaptureState) bool { return !s.Camera && s.Microphone })
	waitOpen(t, set, headless.FakeCameraID, 0)
	for _, tr := range r.Tracks {
		if want := tr.Kind() == mstream.Video; (tr.ReadyState() == mstream.Ended) != want {
			t.Fatalf("%v track state %v", tr.Kind(), tr.ReadyState())
		}
	}
	// reset (back to ask) ends the rest
	if err := ClearMediaPermissions(ps, srv.URL); err != nil {
		t.Fatal(err)
	}
	cp.waitState("none", func(s CaptureState) bool { return !s.Microphone })
	waitEnded(t, r.Tracks)
	cp.gum(webapi.CaptureRequest{Audio: true, UserGesture: true})
	cp.pr.next(t, 1)
}

// TestCaptureBlockedState: a refused request leaves the page's blocked
// state for the address bar until the block is lifted.
func TestCaptureBlockedState(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ps := cp.cfg.Profile.Prefs()
	ch := cp.gum(camReq)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: false, Remember: true})
	if r := waitRes(t, ch); r.ErrName != "NotAllowedError" {
		t.Fatalf("%+v", r)
	}
	cp.waitState("camera blocked", func(s CaptureState) bool {
		return s.CameraBlocked && !s.MicrophoneBlocked && s.BlockedOrigin == srv.URL && !s.Any()
	})
	// a stored block refused without a prompt also shows it
	if err := SetMediaPermission(ps, srv.URL, PermissionMicrophone, profile.ToggleBlock); err != nil {
		t.Fatal(err)
	}
	waitRes(t, cp.gum(webapi.CaptureRequest{Audio: true, UserGesture: true}))
	cp.waitState("both blocked", func(s CaptureState) bool { return s.CameraBlocked && s.MicrophoneBlocked })
	// undoing (what the icon's menu does) clears it
	_ = SetMediaPermission(ps, srv.URL, PermissionCamera, profile.ToggleDefault)
	cp.waitState("camera unblocked", func(s CaptureState) bool { return !s.CameraBlocked && s.MicrophoneBlocked })
	cp.load(srv.URL + "/")
	cp.waitState("cleared by navigation", func(s CaptureState) bool { return !s.CameraBlocked && !s.MicrophoneBlocked })
}

// TestCaptureParallelMicsIndicator: two parallel microphone captures,
// both stopped, leave no microphone indicator (the engine microphone did
// not report its end).
func TestCaptureParallelMicsIndicator(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	a := cp.gum(webapi.CaptureRequest{Audio: true})
	b := cp.gum(webapi.CaptureRequest{Audio: true})
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	ra, rb := waitRes(t, a), waitRes(t, b)
	if len(ra.Tracks) != 1 || len(rb.Tracks) != 1 {
		t.Fatalf("results %+v %+v", ra, rb)
	}
	cp.waitState("mic", func(s CaptureState) bool { return s.Microphone })
	ra.Tracks[0].Stop()
	time.Sleep(20 * time.Millisecond)
	if !cp.CaptureState().Microphone {
		t.Fatal("indicator off while one capture runs")
	}
	rb.Tracks[0].Stop()
	cp.waitState("no mic", func(s CaptureState) bool { return !s.Microphone })
	if n := cp.capt.sessionCount(); n != 0 {
		t.Fatalf("%d sessions left", n)
	}
}

// TestCaptureSecondCameraShared: a second getUserMedia while the camera
// is open succeeds and shares the device (Chromium), with its own size.
func TestCaptureSecondCameraShared(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(camReq)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	r1 := waitRes(t, ch)
	c, _, err := mstream.ParseConstraints(mstream.ValueOf(map[string]any{"width": 320.0, "height": 240.0}))
	if err != nil {
		t.Fatal(err)
	}
	r2 := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true, VideoConstraints: c}))
	if r2.ErrName != "" || len(r2.Tracks) != 1 {
		t.Fatalf("second request: %+v", r2)
	}
	if st := r2.Tracks[0].Settings(); st.Width != 320 || st.Height != 240 {
		t.Fatalf("second track %+v", st)
	}
	waitOpen(t, set, headless.FakeCameraID, 1)
	r1.Tracks[0].Stop()
	time.Sleep(20 * time.Millisecond)
	if !cp.CaptureState().Camera || r2.Tracks[0].ReadyState() != mstream.Live {
		t.Fatal("stopping the first capture ended the second")
	}
	r2.Tracks[0].Stop()
	waitOpen(t, set, headless.FakeCameraID, 0)
	cp.waitState("none", func(s CaptureState) bool { return !s.Any() })
}

// TestCaptureAutoplayException: a document capturing the microphone may
// start audio without a gesture.
func TestCaptureAutoplayException(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	capturing := func() (b bool) {
		cp.do(func(d *Doc) { b = webHost{d.ds.h}.CapturingMedia() })
		return
	}
	if capturing() {
		t.Fatal("capturing before any request")
	}
	ch := cp.gum(webapi.CaptureRequest{Audio: true})
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	r := waitRes(t, ch)
	if !capturing() {
		t.Fatal("not capturing with a live microphone")
	}
	r.Tracks[0].Stop()
	cp.waitState("none", func(s CaptureState) bool { return !s.Any() })
	if capturing() {
		t.Fatal("still capturing after stop")
	}
}

// TestDisplayCaptureTabSettingsAudio: the tab track reports its size at
// once, and "Share tab audio" adds an audio track carrying what the page
// plays.
func TestDisplayCaptureTabSettingsAudio(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<title>Tab</title><p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := make(chan webapi.CaptureResult, 1)
	cp.do(func(d *Doc) {
		d.ds.notifyActivation()
		webHost{d.ds.h}.RequestDisplayCapture(webapi.DisplayRequest{Video: true, Audio: true}, func(r webapi.CaptureResult) { ch <- r })
	})
	req, decide := cp.pr.next(t, 0)
	if !req.DisplayAudio || req.Displays[0].Kind != "browser" {
		t.Fatalf("request %+v", req)
	}
	decide(PermissionDecision{Allow: true, DisplaySource: req.Displays[0].Token, ShareAudio: true})
	r := waitRes(t, ch)
	if len(r.Tracks) != 2 || r.Tracks[0].Kind() != mstream.Audio || r.Tracks[1].Kind() != mstream.Video {
		t.Fatalf("tracks %+v", r.Tracks)
	}
	vs := r.Tracks[1].Settings()
	if vs.Width <= 0 || vs.Height <= 0 || vs.AspectRatio <= 0 || vs.DeviceID == "" {
		t.Fatalf("tab video settings %+v", vs)
	}
	as := r.Tracks[0].Settings()
	if as.SampleRate != 48000 || as.ChannelCount != 2 {
		t.Fatalf("tab audio settings %+v", as)
	}
	// what the page writes to an output stream reaches the track
	sink := &chunkSink{}
	r.Tracks[0].AddAudioSink(sink)
	var out *tabAudioTap
	cp.do(func(d *Doc) {
		s := d.ds.p.tapAudio(nullStream{}, 48000, 1)
		out, _ = s.(*tabAudioTap)
	})
	if out == nil {
		t.Fatal("no tap")
	}
	tone := make([]float32, 480)
	for i := range tone {
		tone[i] = 0.5
	}
	deadline := time.Now().Add(testTimeout)
	for sink.peak() < 0.4 {
		if time.Now().After(deadline) {
			t.Fatal("tab audio did not carry the page's output")
		}
		out.Write(tone)
		time.Sleep(5 * time.Millisecond)
	}
	out.Close()
	cp.StopDisplayCapture()
	waitEnded(t, r.Tracks)
	if cp.capt.tabAudio.active.Load() != 0 {
		t.Fatal("tab audio source still active")
	}
}

// TestAutoAcceptPrefersScreen: the fake UI shares a screen when one is
// offered (Chromium; a headless tab paints no frames).
func TestAutoAcceptPrefersScreen(t *testing.T) {
	var got PermissionDecision
	AutoAcceptPermissions(PermissionRequest{Display: true, Displays: []DisplayChoice{{Token: "tab", Kind: "browser"}, {Token: "scr", Kind: "monitor"}}},
		func(d PermissionDecision) { got = d })
	if got.DisplaySource != "scr" {
		t.Fatalf("picked %q", got.DisplaySource)
	}
	AutoAcceptPermissions(PermissionRequest{Display: true, Displays: []DisplayChoice{{Token: "tab", Kind: "browser"}}},
		func(d PermissionDecision) { got = d })
	if got.DisplaySource != "tab" {
		t.Fatalf("picked %q", got.DisplaySource)
	}
}

// chunkSink records the loudest sample it received.
type chunkSink struct {
	mu  sync.Mutex
	max float32
}

func (c *chunkSink) OnAudio(ch *mstream.AudioChunk) {
	c.mu.Lock()
	for _, v := range ch.Data {
		c.max = max(c.max, v)
	}
	c.mu.Unlock()
}

func (c *chunkSink) peak() float32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.max
}

// nullStream is an output stream that accepts everything.
type nullStream struct{}

func (nullStream) Write(p []float32) (int, error) { return len(p), nil }
func (nullStream) Writable() int                  { return 1 << 20 }
func (nullStream) Position() (int64, time.Time)   { return 0, time.Now() }
func (nullStream) Latency() time.Duration         { return 0 }
func (nullStream) Pause() error                   { return nil }
func (nullStream) Resume() error                  { return nil }
func (nullStream) Flush() error                   { return nil }
func (nullStream) Drain() error                   { return nil }
func (nullStream) Close() error                   { return nil }
func (nullStream) Done() <-chan struct{}          { return nil }
func (nullStream) Err() error                     { return nil }
func (nullStream) Config() platform.AudioConfig {
	return platform.AudioConfig{SampleRate: 48000, Channels: 1}
}

// hangBackend is a capture backend whose device list never comes.
type hangBackend struct {
	*headless.CaptureSet
	release chan struct{}
}

func (b *hangBackend) Devices() ([]platform.DeviceInfo, error) {
	<-b.release
	return nil, nil
}

// TestEnumerateDevicesSettles: enumerateDevices() resolves even when
// the OS device service hangs (Discord waits for it and gives up after
// 40 s), and with no capture backend at all.
func TestEnumerateDevicesSettles(t *testing.T) {
	set := fakeCapture(t)
	hb := &hangBackend{CaptureSet: set, release: make(chan struct{})}
	defer close(hb.release)
	restore := platform.SetCaptureBackend(hb)
	defer restore()
	enumState.mu.Lock()
	enumState.last, enumState.have = nil, false // no list from earlier tests
	enumState.mu.Unlock()
	old := enumerateTimeout
	enumerateTimeout = 150 * time.Millisecond
	defer func() { enumerateTimeout = old }()
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	enum := func() chan []webapi.DeviceEntry {
		ch := make(chan []webapi.DeviceEntry, 1)
		cp.do(func(d *Doc) { webHost{d.ds.h}.Devices(func(e []webapi.DeviceEntry) { ch <- e }) })
		return ch
	}
	for i := 0; i < 3; i++ { // later calls join the hanging enumeration
		select {
		case <-enum():
		case <-time.After(testTimeout):
			t.Fatal("enumerateDevices never settled with a hanging backend")
		}
	}
	// getUserMedia settles too (no device known: NotFoundError)
	if r := waitRes(t, cp.gum(camReq)); r.ErrName == "" && len(r.Tracks) == 0 {
		t.Fatalf("gum %+v", r)
	}
	// no capture backend: an empty list at once
	restore2 := platform.SetCaptureBackend(noDevices{})
	defer restore2()
	hb.release <- struct{}{} // let the hanging enumeration end
	select {
	case e := <-enum():
		for _, d := range e {
			if d.Label != "" || d.DeviceID != "" {
				t.Fatalf("labels before permission: %+v", e)
			}
		}
	case <-time.After(testTimeout):
		t.Fatal("enumerateDevices never settled without devices")
	}
}

// noDevices is a capture backend without any device.
type noDevices struct{}

func (noDevices) Devices() ([]platform.DeviceInfo, error)              { return nil, nil }
func (noDevices) WatchDevices(func()) func()                           { return func() {} }
func (noDevices) RequestOSCapturePermission(platform.DeviceKind) error { return nil }
func (noDevices) OpenCamera(string, platform.VideoFormat) (platform.VideoCapture, error) {
	return nil, platform.ErrDeviceNotFound
}
func (noDevices) OpenAudioInput(platform.AudioCaptureConfig) (platform.AudioCapture, error) {
	return nil, platform.ErrDeviceNotFound
}
func (noDevices) ScreenCapture(platform.Window) (platform.ScreenCapturer, error) {
	return nil, platform.ErrNoCapture
}
