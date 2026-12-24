package webapi_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"browser/media/mstream"
	"browser/media/mstream/capturesrc"
	"browser/platform"
	"browser/platform/headless"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// capHost is a test CaptureHost over the synthetic capture devices: it
// grants every request (the engine's permission flow is PERM-UI's) and
// opens devices with capturesrc, as the engine does.
type capHost struct {
	*webapitest.Host
	set      *headless.CaptureSet
	mu       sync.Mutex
	denyAll  bool
	requests []webapi.CaptureRequest
	display  []webapi.DisplayRequest
	consumed int
}

func (h *capHost) RequestCapture(req webapi.CaptureRequest, done func(webapi.CaptureResult)) {
	h.mu.Lock()
	h.requests = append(h.requests, req)
	deny := h.denyAll
	h.mu.Unlock()
	var res webapi.CaptureResult
	if deny {
		res = webapi.CaptureResult{ErrName: "NotAllowedError", ErrMessage: "Permission denied"}
	} else {
		tracks, err := capturesrc.Open(capturesrc.Request{Audio: req.Audio, Video: req.Video,
			AudioConstraints: req.AudioConstraints, VideoConstraints: req.VideoConstraints})
		if err != nil {
			res = webapi.CaptureResult{ErrName: err.Name, ErrMessage: err.Message, Constraint: err.Constraint}
		} else {
			res.Tracks = tracks
		}
	}
	h.PostTask("capture", func() { done(res) })
}

func (h *capHost) RequestDisplayCapture(req webapi.DisplayRequest, done func(webapi.CaptureResult)) {
	h.mu.Lock()
	h.display = append(h.display, req)
	if h.Activation { // the engine consumes the activation
		h.consumed++
		h.Activation = false
	}
	h.mu.Unlock()
	var res webapi.CaptureResult
	sc, err := platform.ScreenCapture(nil)
	if err == nil {
		var vc platform.VideoCapture
		if vc, err = sc.Open(headless.FakeScreenID, 30, true); err == nil {
			var src *capturesrc.VideoSource
			src, err = capturesrc.NewVideoSource(vc, mstream.Device{ID: headless.FakeScreenID, Label: "screen:0:0", Display: true}, true)
			if err == nil {
				res.Tracks = []*mstream.Track{mstream.NewTrack(src)}
			}
		}
	}
	if err != nil {
		res = webapi.CaptureResult{ErrName: "NotReadableError", ErrMessage: err.Error()}
	}
	h.PostTask("capture", func() { done(res) })
}

func (h *capHost) Devices(done func([]webapi.DeviceEntry)) {
	infos, _ := platform.Devices()
	var out []webapi.DeviceEntry
	for _, d := range infos {
		out = append(out, webapi.DeviceEntry{DeviceID: "id-" + d.ID, Kind: d.Kind.String(), Label: d.Label, GroupID: "g-" + d.GroupID})
	}
	h.PostTask("capture", func() { done(out) })
}

func (h *capHost) WatchDevices(fn func()) func() {
	return platform.WatchDevices(func() { h.PostTask("capture", fn) })
}

func (h *capHost) PermissionState(string) string { return "granted" }

func (h *capHost) PageDeviceID(id string) string { return "id-" + id }

// newCaptureEnv returns a secure-context window with the Media Capture
// bindings and the synthetic devices (real clock).
func newCaptureEnv(t *testing.T, body string) (*webapitest.Env, *capHost) {
	t.Helper()
	set, err := headless.NewCaptureSet(headless.CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(platform.SetCaptureBackend(set))
	var ch *capHost
	e := webapitest.New(t, "<!doctype html><html><body>"+body+"</body></html>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			ch = &capHost{Host: h, set: set}
			return ch
		},
	})
	t.Cleanup(func() { e.Eval(`window.__stopAll && __stopAll()`) })
	e.Run(`window.__stopAll = () => { for (const s of (window.__streams || [])) s.getTracks().forEach(t => t.stop()); }`)
	return e, ch
}

// await runs an async expression and waits for its result string.
func await(t *testing.T, e *webapitest.Env, expr string) string {
	t.Helper()
	e.Run(`window.__r = undefined; (async () => { try { return String(await (` + expr + `)); } catch (e) { return 'throw ' + e.name + ': ' + e.message + (e.constraint !== undefined ? ' [' + e.constraint + ']' : ''); } })().then(v => window.__r = v);`)
	if !e.WaitJS(5*time.Second, `window.__r !== undefined`) {
		t.Fatalf("timeout: %s", expr)
	}
	return e.String(`window.__r`)
}

func TestMediaStreamInterfaces(t *testing.T) {
	e, _ := newCaptureEnv(t, ``)
	check(t, e,
		`[typeof MediaStream, typeof MediaStreamTrack, typeof MediaStreamTrackEvent, typeof OverconstrainedError, typeof MediaDevices, typeof MediaDeviceInfo, typeof InputDeviceInfo, typeof webkitMediaStream].join()`,
		"function,function,function,function,function,function,function,function",
		`Object.getPrototypeOf(MediaStream.prototype) === EventTarget.prototype && Object.getPrototypeOf(MediaStreamTrack.prototype) === EventTarget.prototype`, "true",
		`Object.getPrototypeOf(OverconstrainedError.prototype) === DOMException.prototype && Object.getPrototypeOf(InputDeviceInfo.prototype) === MediaDeviceInfo.prototype`, "true",
		`var oe = new OverconstrainedError('width', 'msg'); [oe.name, oe.constraint, oe.message, oe instanceof DOMException].join()`, "OverconstrainedError,width,msg,true",
		`navigator.mediaDevices instanceof MediaDevices && navigator.mediaDevices === navigator.mediaDevices`, "true",
		`[typeof navigator.getUserMedia, typeof navigator.webkitGetUserMedia].join()`, "function,function",
		`Object.keys(navigator.mediaDevices.getSupportedConstraints()).length + ',' + navigator.mediaDevices.getSupportedConstraints().resizeMode`, "36,true",
		`var ms = new MediaStream(); [ms.active, ms.getTracks().length, ms.id.length].join()`, "false,0,36",
		waeCatch+`(() => new MediaStream([1]))`, "TypeError",
		waeCatch+`(() => ms.addTrack(null))`, "TypeError",
		waeCatch+`(() => new MediaStreamTrack())`, "TypeError",
		waeCatch+`(() => new MediaStreamTrackEvent('x', {}))`, "TypeError",
	)
	noErrors(t, e)
}

func TestMediaStreamInsecureContext(t *testing.T) {
	set, _ := headless.NewCaptureSet(headless.CaptureOptions{})
	t.Cleanup(platform.SetCaptureBackend(set))
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
		URL:      "http://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { return &capHost{Host: h, set: set} },
	})
	check(t, e,
		`[typeof navigator.mediaDevices, typeof MediaDevices, typeof navigator.getUserMedia, typeof MediaStream].join()`,
		"undefined,undefined,undefined,function")
}

func TestGetUserMedia(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];`)
	got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true, video: {width: {exact: 320}, height: 240}}).then(s => { __streams.push(s); window.s = s;
		const v = s.getVideoTracks()[0], a = s.getAudioTracks()[0];
		return [s.active, s.getTracks().map(t => t.kind).join('+'), v.label, v.readyState, v.enabled, v.muted, JSON.stringify(v.getSettings()), JSON.stringify(v.getConstraints())].join('|'); })`)
	want := `true|audio+video|fake_device_0|live|true|false|{"aspectRatio":1.3333333333333333,"deviceId":"id-fake-camera-0","facingMode":"user","frameRate":30,"groupId":"id-fake-group-0","height":240,"resizeMode":"none","width":320}|{"height":240,"width":{"exact":320}}`
	if got != want {
		t.Errorf("getUserMedia:\n got %s\nwant %s", got, want)
	}
	check(t, e,
		`JSON.stringify(s.getAudioTracks()[0].getSettings())`,
		`{"autoGainControl":true,"channelCount":1,"deviceId":"id-fake-mic-0","echoCancellation":true,"groupId":"id-fake-group-0","latency":0.01,"noiseSuppression":true,"sampleRate":48000,"sampleSize":16,"voiceIsolation":false}`,
		`var caps = s.getVideoTracks()[0].getCapabilities(); [caps.width.max, caps.height.max, caps.resizeMode.join(), caps.deviceId].join()`, "1920,1080,none,crop-and-scale,id-fake-camera-0",
		`s.getVideoTracks()[0].contentHint = 'text'; s.getVideoTracks()[0].contentHint = 'music'; s.getVideoTracks()[0].contentHint`, "text",
	)
	if len(h.requests) != 1 || !h.requests[0].Audio || !h.requests[0].Video {
		t.Fatalf("requests %+v", h.requests)
	}
	// applyConstraints with crop-and-scale, then an impossible one
	if got := await(t, e, `s.getVideoTracks()[0].applyConstraints({width: {exact: 160}, height: {exact: 90}}).then(() => JSON.stringify(s.getVideoTracks()[0].getSettings()))`); !strings.Contains(got, `"height":90,"resizeMode":"crop-and-scale","width":160`) {
		t.Errorf("applyConstraints: %s", got)
	}
	if got := await(t, e, `s.getVideoTracks()[0].applyConstraints({width: {exact: 5000}})`); got != "throw OverconstrainedError:  [width]" {
		t.Errorf("overconstrained apply: %s", got)
	}
	if got := await(t, e, `s.getVideoTracks()[0].applyConstraints({deviceId: {exact: 'id-fake-camera-0'}}).then(() => 'ok')`); got != "ok" {
		t.Errorf("deviceId apply with the page id: %s", got)
	}
	if got := await(t, e, `s.getVideoTracks()[0].applyConstraints({deviceId: {exact: 'fake-camera-0'}}).then(() => 'ok')`); got != "throw OverconstrainedError:  [deviceId]" {
		t.Errorf("deviceId apply with the backend id: %s", got)
	}
	// stop: no ended event, stream goes inactive, devices close
	e.Run(`window.ev = []; s.oninactive = () => ev.push('inactive'); s.getTracks().forEach(t => { t.onended = () => ev.push('ended'); t.stop(); });`)
	if !e.Wait(5*time.Second, func() bool {
		return h.set.OpenCount(headless.FakeCameraID) == 0 && h.set.OpenCount(headless.FakeMicID) == 0
	}) {
		t.Fatal("devices still open after stop")
	}
	e.Wait(100*time.Millisecond, func() bool { return false })
	check(t, e, `[s.active, s.getTracks().map(t => t.readyState).join(), ev.join()].join('|')`, "false|ended,ended|inactive")
	noErrors(t, e)
}

func TestGetUserMediaErrors(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	const pfx = "throw TypeError: Failed to execute 'getUserMedia' on 'MediaDevices': "
	for _, c := range []struct{ expr, want string }{
		{`navigator.mediaDevices.getUserMedia()`, pfx + "At least one of audio and video must be requested"},
		{`navigator.mediaDevices.getUserMedia({})`, pfx + "At least one of audio and video must be requested"},
		{`navigator.mediaDevices.getUserMedia({audio: false, video: false})`, pfx + "At least one of audio and video must be requested"},
		{`navigator.mediaDevices.getUserMedia({video: {zoom: {exact: 2}}})`, pfx + "Mandatory zoom constraints are not supported"},
		{`navigator.mediaDevices.getUserMedia({video: {width: {min: 4000}}})`, "throw OverconstrainedError:  [width]"},
		{`navigator.mediaDevices.getUserMedia({video: {deviceId: {exact: 'nope'}}})`, "throw OverconstrainedError:  [deviceId]"},
		{`navigator.mediaDevices.getUserMedia({video: {frameRate: NaN}})`, pfx + "Failed to read the 'frameRate' property from 'MediaTrackConstraintSet': The provided double value is non-finite."},
	} {
		if got := await(t, e, c.expr); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.expr, got, c.want)
		}
	}
	h.denyAll = true
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true})`); got != "throw NotAllowedError: Permission denied" {
		t.Errorf("denied: %s", got)
	}
	h.denyAll = false
	// legacy callback form
	e.Run(`window.leg = ''; navigator.webkitGetUserMedia({audio: true}, s => { leg = 'ok ' + s.getTracks().length; s.getTracks()[0].stop(); }, e => { leg = 'err ' + e.name; });`)
	if !e.WaitJS(5*time.Second, `leg !== ''`) {
		t.Fatal("legacy callback not called")
	}
	check(t, e, `leg`, "ok 1")
	noErrors(t, e)
}

func TestTrackCloneEndedAndDevices(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];`)
	await(t, e, `navigator.mediaDevices.getUserMedia({video: true}).then(s => { __streams.push(s); window.s = s; })`)
	check(t, e,
		`window.v = s.getVideoTracks()[0]; v.enabled = false; window.c = v.clone(); [c.id !== v.id, c.enabled, c.label === v.label, c.readyState].join()`, "true,false,true,live",
		`var s2 = s.clone(); [s2.id !== s.id, s2.getTracks()[0] !== v, s2.getTracks().length].join()`, "true,true,1",
	)
	// unplugging the camera ends every track with an "ended" event
	e.Run(`window.ev = []; v.onended = () => ev.push('v'); c.onended = () => ev.push('c'); s.oninactive = () => ev.push('inactive');`)
	h.set.Unplug(headless.FakeCameraID)
	if !e.WaitJS(5*time.Second, `ev.length >= 3`) {
		t.Fatalf("events: %s", e.String(`ev.join()`))
	}
	check(t, e, `[ev.sort().join(), v.readyState, c.readyState].join('|')`, "c,inactive,v|ended|ended")
	// devicechange and enumerateDevices
	e.Run(`window.dc = 0; navigator.mediaDevices.ondevicechange = () => dc++;`)
	h.set.Plug(headless.FakeCameraID)
	if !e.WaitJS(5*time.Second, `dc > 0`) {
		t.Fatal("no devicechange")
	}
	got := await(t, e, `navigator.mediaDevices.enumerateDevices().then(l => l.map(d => d.constructor.name + ':' + d.kind + ':' + d.deviceId + ':' + d.label).join('|'))`)
	if want := "InputDeviceInfo:audioinput:id-fake-mic-0:Fake Default Audio Input|InputDeviceInfo:videoinput:id-fake-camera-0:fake_device_0|MediaDeviceInfo:audiooutput:id-fake-speaker-0:Fake Default Audio Output"; got != want {
		t.Errorf("enumerateDevices:\n got %s\nwant %s", got, want)
	}
	check(t, e, `JSON.stringify(window.__d = 1)`, "1")
	noErrors(t, e)
}

func TestGetDisplayMedia(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	const pfx = "throw TypeError: Failed to execute 'getDisplayMedia' on 'MediaDevices': "
	if got := await(t, e, `navigator.mediaDevices.getDisplayMedia()`); got != "throw InvalidStateError: getDisplayMedia() requires transient activation (user gesture)." {
		t.Errorf("no gesture: %s", got)
	}
	for _, c := range []struct{ expr, want string }{
		{`navigator.mediaDevices.getDisplayMedia({video: {advanced: [{width: 1}]}})`, pfx + "Advanced constraints are not supported"},
		{`navigator.mediaDevices.getDisplayMedia({video: {width: {min: 1}}})`, pfx + "min constraints are not supported"},
		{`navigator.mediaDevices.getDisplayMedia({video: false})`, pfx + "either audio or video must be requested"},
	} {
		if got := await(t, e, c.expr); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.expr, got, c.want)
		}
	}
	h.Activation = true
	got := await(t, e, `navigator.mediaDevices.getDisplayMedia({video: true, systemAudio: 'exclude'}).then(s => { const t = s.getVideoTracks()[0]; const r = [t.kind, t.label, t.readyState].join(); s.getTracks().forEach(t => t.stop()); return r; })`)
	if got != "video,screen:0:0,live" {
		t.Errorf("getDisplayMedia: %s", got)
	}
	if h.consumed != 1 || len(h.display) != 1 || h.display[0].SystemAudio != "exclude" {
		t.Errorf("consumed %d display %+v", h.consumed, h.display)
	}
	noErrors(t, e)
}

// TestCapturePermissionQuery: navigator.permissions.query for the capture
// features answers from the CaptureHost (the engine's permission store),
// not a fixed "denied".
func TestCapturePermissionQuery(t *testing.T) {
	e, _ := newCaptureEnv(t, ``)
	for _, n := range []string{"camera", "microphone", "display-capture"} {
		if got := await(t, e, `navigator.permissions.query({name:'`+n+`'}).then(s => s.state)`); got != "granted" {
			t.Errorf("%s: %q", n, got)
		}
	}
	if got := await(t, e, `navigator.permissions.query({name:'midi'}).then(s => s.state)`); got != "denied" {
		t.Errorf("midi: %q", got)
	}
}
