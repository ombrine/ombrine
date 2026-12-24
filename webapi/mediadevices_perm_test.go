package webapi_test

import (
	"sync"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// permCapHost is capHost with a changeable permission state, permission
// watchers (PermissionStatus change events) and the capture autoplay
// exception.
type permCapHost struct {
	*capHost
	pmu       sync.Mutex
	states    map[string]string
	watchers  []func()
	capturing bool
}

func (h *permCapHost) PermissionState(name string) string {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	if s, ok := h.states[name]; ok {
		return s
	}
	return "prompt"
}

func (h *permCapHost) WatchPermissions(fn func()) func() {
	h.pmu.Lock()
	h.watchers = append(h.watchers, fn)
	h.pmu.Unlock()
	return func() {}
}

func (h *permCapHost) CapturingMedia() bool {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	return h.capturing
}

// set changes a state and runs the watchers as tasks (as the engine does).
func (h *permCapHost) set(name, state string) {
	h.pmu.Lock()
	h.states[name] = state
	ws := append([]func(){}, h.watchers...)
	h.pmu.Unlock()
	for _, fn := range ws {
		h.PostTask("permission", fn)
	}
}

func newPermEnv(t *testing.T) (*webapitest.Env, *permCapHost) {
	t.Helper()
	set, err := headless.NewCaptureSet(headless.CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(platform.SetCaptureBackend(set))
	var ph *permCapHost
	e := webapitest.New(t, "<!doctype html><html><body></body></html>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			ph = &permCapHost{capHost: &capHost{Host: h, set: set}, states: map[string]string{}}
			return ph
		},
	})
	t.Cleanup(func() { e.Eval(`window.__stopAll && __stopAll()`) })
	e.Run(`window.__stopAll = () => { for (const s of (window.__streams || [])) s.getTracks().forEach(t => t.stop()); }`)
	return e, ph
}

// TestPermissionsQueryCapture: camera and microphone report the host's
// state (not "denied") and PermissionStatus fires change events.
func TestPermissionsQueryCapture(t *testing.T) {
	e, h := newPermEnv(t)
	if got := await(t, e, `navigator.permissions.query({name: 'camera'}).then(p => { window.__cam = p; window.__log = []; p.onchange = () => __log.push(p.state); return p.state; })`); got != "prompt" {
		t.Fatalf("camera before asking: %q", got)
	}
	if got := await(t, e, `navigator.permissions.query({name: 'microphone'}).then(p => p.state)`); got != "prompt" {
		t.Fatalf("microphone: %q", got)
	}
	h.set("camera", "granted")
	if !e.WaitJS(5*time.Second, `__log.length === 1`) {
		t.Fatal("no change event after the grant")
	}
	check(t, e, `__cam.state + ' ' + __log.join()`, "granted granted")
	// a change of another permission fires nothing on this status
	h.set("microphone", "denied")
	h.set("camera", "denied")
	if !e.WaitJS(5*time.Second, `__log.length === 2`) {
		t.Fatal("no change event after the block")
	}
	check(t, e, `__log.join()`, "granted,denied")
}

// TestApplyConstraintsReconfiguresCamera: applyConstraints asking for a
// larger size than the open mode switches the camera (off the event
// loop) instead of keeping 640x480.
func TestApplyConstraintsReconfiguresCamera(t *testing.T) {
	e, _ := newPermEnv(t)
	got := await(t, e, `(async () => {
		const s = await navigator.mediaDevices.getUserMedia({video: true});
		(window.__streams = window.__streams || []).push(s);
		const t = s.getVideoTracks()[0];
		const a = t.getSettings();
		const p1 = t.applyConstraints({width: {ideal: 1280}, height: {ideal: 720}});
		const p2 = t.applyConstraints({width: {ideal: 1280}, height: {ideal: 720}, frameRate: 30});
		await p1;
		const b = t.getSettings();
		await p2;
		return a.width + 'x' + a.height + ' ' + b.width + 'x' + b.height + ' ' + t.readyState;
	})()`)
	if got != "640x480 1280x720 live" {
		t.Fatalf("got %q", got)
	}
}

// TestAudioContextStartsWhileCapturing: Chromium's autoplay exception
// for pages capturing the camera or microphone.
func TestAudioContextStartsWhileCapturing(t *testing.T) {
	e, h := newPermEnv(t)
	check(t, e, `new AudioContext().state`, "suspended")
	h.pmu.Lock()
	h.capturing = true
	h.pmu.Unlock()
	check(t, e, `window.__ac = new AudioContext(); __ac.state`, "running")
}

// offCapHost is a capture host with capture unavailable (WebRTC pref
// off).
type offCapHost struct{ *capHost }

func (offCapHost) CaptureAvailable() bool { return false }

// TestMediaDevicesWithoutCapture: navigator.mediaDevices exists in every
// secure context, as in Chromium, and enumerateDevices resolves (empty)
// with capture off or no capture host; requests are denied. Discord's
// login page waits for that first device list.
func TestMediaDevicesWithoutCapture(t *testing.T) {
	for _, name := range []string{"pref-off", "no-host"} {
		t.Run(name, func(t *testing.T) {
			set, _ := headless.NewCaptureSet(headless.CaptureOptions{})
			t.Cleanup(platform.SetCaptureBackend(set))
			opts := webapitest.Options{URL: "https://example.test/"}
			if name == "pref-off" {
				opts.WrapHost = func(h *webapitest.Host) webapi.Host {
					return offCapHost{&capHost{Host: h, set: set}}
				}
			}
			e := webapitest.New(t, `<!doctype html><body></body>`, opts)
			check(t, e, `[typeof navigator.mediaDevices, typeof MediaDevices, navigator.mediaDevices instanceof EventTarget].join()`, "object,function,true")
			if got := await(t, e, `navigator.mediaDevices.enumerateDevices().then(d => 'ok ' + d.length)`); got != "ok 0" {
				t.Errorf("enumerateDevices: %s", got)
			}
			if got := await(t, e, `navigator.mediaDevices.getUserMedia({video: true}).then(() => 'resolved', e => e.name + ': ' + e.message)`); got != "NotAllowedError: Permission denied" {
				t.Errorf("getUserMedia: %s", got)
			}
			if got := await(t, e, `navigator.permissions.query({name: 'camera'}).then(s => s.state)`); got != "denied" {
				t.Errorf("permissions.query: %s", got)
			}
			if n := set.OpenCount(headless.FakeCameraID); n != 0 {
				t.Errorf("camera opened %d times", n)
			}
		})
	}
}
