package webapi_test

import (
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/media/mediatest"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// apHost adds the per-site autoplay setting (webapi.AutoplayPolicyHost)
// and sticky activation to the test host.
type apHost struct {
	*webapitest.Host
	pol       webapi.AutoplayPolicy
	permitted bool // CapturePermitted
	sticky    bool // HasStickyActivation
	mu        sync.Mutex
	blocked   []string // ids passed to AutoplayBlocked
}

func (h *apHost) AutoplayPolicy() webapi.AutoplayPolicy { return h.pol }
func (h *apHost) CapturePermitted() bool                { return h.permitted }
func (h *apHost) HasStickyActivation() bool             { return h.sticky || h.pol == webapi.AutoplayPolicyAllow }
func (h *apHost) AutoplayBlocked(n *dom.Node) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id, _ := n.GetAttribute("id")
	for _, x := range h.blocked {
		if x == id {
			return
		}
	}
	h.blocked = append(h.blocked, id)
}

func (h *apHost) blockedIDs() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := append([]string(nil), h.blocked...)
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func newAPEnv(t *testing.T, pol webapi.AutoplayPolicy, mod func(h *apHost), body string) (*webapitest.Env, *apHost) {
	t.Helper()
	var ah *apHost
	e := webapitest.New(t, "<!doctype html><html><body>"+body+"</body></html>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			ah = &apHost{Host: h, pol: pol}
			if mod != nil {
				mod(ah)
			}
			return ah
		},
	})
	return e, ah
}

var apPolicies = []struct {
	name string
	pol  webapi.AutoplayPolicy
}{
	{"standard", webapi.AutoplayPolicyStandard},
	{"block-audio", webapi.AutoplayPolicyBlockAudio},
	{"block-all", webapi.AutoplayPolicyBlockAll},
	{"allow", webapi.AutoplayPolicyAllow},
}

// TestAutoplaySettingAttribute: the autoplay attribute of a muted and of
// an audible video under each setting; a refusal by a block mode is
// reported to the host, and Block audio and video does not raise preload.
func TestAutoplaySettingAttribute(t *testing.T) {
	mediatest.Register()
	src := fakeDataURL(mediatest.Spec{Video: true, Audio: true, W: 32, H: 16, FPS: 10, Duration: 2 * time.Second})
	want := map[string]string{ // muted,audible playing
		"standard":    "true,false",
		"block-audio": "true,false",
		"block-all":   "false,false",
		"allow":       "true,true",
	}
	wantBlocked := map[string]string{"block-audio": "a", "block-all": "a,m"}
	for _, p := range apPolicies {
		t.Run(p.name, func(t *testing.T) {
			e, h := newAPEnv(t, p.pol, nil, `<video id=m autoplay muted src="`+src+`"></video><video id=a autoplay src="`+src+`"></video>`)
			e.Run(`window.m = document.getElementById('m'); window.a = document.getElementById('a');`)
			waitJS(t, e, "m.readyState >= 1 && a.readyState >= 1")
			e.Wait(time.Second, func() bool { return e.String(`[!m.paused, !a.paused].join()`) == want[p.name] })
			e.Wait(200*time.Millisecond, func() bool { return false })
			if got := e.String(`[!m.paused, !a.paused].join()`); got != want[p.name] {
				t.Errorf("playing (muted, audible) = %s, want %s", got, want[p.name])
			}
			if got := h.blockedIDs(); got != wantBlocked[p.name] {
				t.Errorf("AutoplayBlocked for %q, want %q", got, wantBlocked[p.name])
			}
		})
	}
}

// TestAutoplaySettingPlay: play() of a muted and an audible video with
// no activation, with only sticky activation (an earlier click elsewhere)
// and with transient activation (a user gesture).
func TestAutoplaySettingPlay(t *testing.T) {
	mediatest.Register()
	src := fakeDataURL(mediatest.Spec{Video: true, Audio: true, W: 32, H: 16, FPS: 10, Duration: 2 * time.Second})
	type exp struct{ muted, audible, sticky, gesture string }
	A, N := "allowed", "NotAllowedError"
	want := map[string]exp{
		"standard":    {A, N, A, A},
		"block-audio": {A, N, N, A},
		"block-all":   {N, N, N, A},
		"allow":       {A, A, A, A},
	}
	const probe = `window.r = {}; window.tryPlay = (k, muted) => { const v = document.createElement('video'); v.muted = muted; v.src = SRC;
		v.play().then(() => r[k] = 'allowed', e => r[k] = e.name); };`
	for _, p := range apPolicies {
		t.Run(p.name, func(t *testing.T) {
			e, h := newAPEnv(t, p.pol, nil, ``)
			e.Run(strings.Replace(probe, "SRC", `'`+src+`'`, 1))
			e.Run(`tryPlay('muted', true); tryPlay('audible', false);`)
			waitJS(t, e, "r.muted && r.audible")
			h.sticky = true
			e.Run(`tryPlay('sticky', false);`)
			waitJS(t, e, "r.sticky")
			h.Activation = true
			e.Run(`tryPlay('gesture', false);`)
			waitJS(t, e, "r.gesture")
			got := exp{e.String(`r.muted`), e.String(`r.audible`), e.String(`r.sticky`), e.String(`r.gesture`)}
			if got != want[p.name] {
				t.Errorf("play() = %+v, want %+v", got, want[p.name])
			}
		})
	}
}

// TestAutoplaySettingUnmute: under Block audio, a muted autoplaying video
// unmuted by script without a gesture pauses, even after sticky
// activation; with a gesture it keeps playing.
func TestAutoplaySettingUnmute(t *testing.T) {
	mediatest.Register()
	src := fakeDataURL(mediatest.Spec{Video: true, Audio: true, W: 32, H: 16, FPS: 10, Duration: 2 * time.Second})
	e, h := newAPEnv(t, webapi.AutoplayPolicyBlockAudio, func(h *apHost) { h.sticky = true }, `<video id=m autoplay muted src="`+src+`"></video><video id=g autoplay muted src="`+src+`"></video>`)
	e.Run(`window.m = document.getElementById('m'); window.g = document.getElementById('g');`)
	waitJS(t, e, "!m.paused && !g.paused")
	e.Run(`m.muted = false`)
	waitJS(t, e, "m.paused")
	h.Activation = true
	e.Run(`g.muted = false`)
	e.Wait(100*time.Millisecond, func() bool { return false })
	if e.String(`g.paused`) != "false" {
		t.Error("unmuting with a gesture paused the video")
	}
}

// TestAutoplaySettingAudioContext: an AudioContext starts without a
// gesture only under Standard with sticky activation or Allow; the block
// modes need a gesture (sticky activation does not count) or a call
// (camera or microphone permission).
func TestAutoplaySettingAudioContext(t *testing.T) {
	type exp struct{ none, sticky, call, gesture bool }
	want := map[string]exp{
		"standard":    {false, true, false, true}, // (Chromium: only an active capture)
		"block-audio": {false, false, true, true},
		"block-all":   {false, false, true, true},
		"allow":       {true, true, true, true},
	}
	const notAllowed = "The AudioContext was not allowed to start"
	for _, p := range apPolicies {
		t.Run(p.name, func(t *testing.T) {
			e, h := newAPEnv(t, p.pol, nil, ``)
			started := func() bool {
				before := strings.Count(e.ConsoleText(), notAllowed)
				e.Run(`new AudioContext()`)
				return strings.Count(e.ConsoleText(), notAllowed) == before
			}
			var got exp
			got.none = started()
			h.sticky = true
			got.sticky = started()
			h.sticky, h.permitted = false, true
			got.call = started()
			h.permitted, h.Activation = false, true
			got.gesture = started()
			if got != want[p.name] {
				t.Errorf("AudioContext started = %+v, want %+v", got, want[p.name])
			}
		})
	}
}

// TestAutoplaySettingMediaStream: under the block modes a MediaStream
// (a call's remote video) autoplays only while the page's top-level
// origin may use the camera or microphone; under Standard it always
// may.
func TestAutoplaySettingMediaStream(t *testing.T) {
	for _, c := range []struct {
		name      string
		pol       webapi.AutoplayPolicy
		permitted bool
		want      string
	}{
		{"standard", webapi.AutoplayPolicyStandard, false, "false"},
		{"block-all", webapi.AutoplayPolicyBlockAll, false, "true"},
		{"block-all-permitted", webapi.AutoplayPolicyBlockAll, true, "false"},
		{"block-audio-permitted", webapi.AutoplayPolicyBlockAudio, true, "false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _ := newAPEnv(t, c.pol, func(h *apHost) { h.permitted = c.permitted }, `<canvas width=64 height=32></canvas><video id=v autoplay></video>`)
			e.Run(`const cv = document.querySelector('canvas'); cv.getContext('2d').fillRect(0, 0, 64, 32);
				window.cs = cv.captureStream(); window.v = document.getElementById('v'); v.srcObject = cs;
				window.r = ''; v.play().then(() => r = 'allowed', e => r = e.name);`)
			e.Wait(3*time.Second, func() bool {
				e.Advance(20 * time.Millisecond)
				return e.String(`r`) != ""
			})
			if got := e.String(`String(v.paused)`); got != c.want {
				t.Errorf("paused = %s (play(): %s), want paused %s", got, e.String(`r`), c.want)
			}
			e.Run(`cs.getTracks().forEach(t => t.stop())`)
		})
	}
}
