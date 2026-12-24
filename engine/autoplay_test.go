package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/media/mediatest"
	"browser/profile"
)

// autoplayServer serves the fake media file at /m.fake and page(path)
// for every other path.
func autoplayServer(t *testing.T, page func(path string) string, hdr func(w http.ResponseWriter, path string)) *httptest.Server {
	t.Helper()
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, Audio: true, W: 64, H: 32, FPS: 10, Duration: 5 * time.Second})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return
		}
		if hdr != nil {
			hdr(w, r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// autoplayPage opens a scripted page with prof (nil: none).
func autoplayPage(t *testing.T, prof *profile.Profile) *testPage {
	return newTestPage(t, false, func(cf *Config) {
		cf.ScriptingEnabled = true
		cf.Profile = prof
	})
}

// mediaPlaying reports whether the element with id plays in doc d (the
// top-level document, or its first child frame when frame is set).
func mediaPlaying(tp *testPage, id string, frame bool) (playing, found bool) {
	playing, found, _ = mediaPlayingRS(tp, id, frame)
	return
}

func mediaPlayingRS(tp *testPage, id string, frame bool) (playing, found bool, readyState int) {
	tp.do(func(d *Doc) {
		ds := d.ds
		if frame {
			ds = nil
			for _, ch := range d.ds.childFrames() {
				ds = ch
			}
		}
		if ds == nil || ds.doc == nil {
			return
		}
		el := ds.doc.GetElementByID(id)
		if el == nil {
			return
		}
		found = true
		if mw := ds.mediaWin(); mw != nil {
			if st, ok := mw.MediaElementState(el); ok {
				playing, readyState = !st.Paused, st.ReadyState
			}
		}
	})
	return
}

// waitPlaying waits up to d for the element's playing state to be want
// and returns the last state seen. Waiting for "paused", it first waits
// for the metadata and then a while longer, so that an autoplay that
// would start has had its chance.
func waitPlaying(tp *testPage, id string, frame, want bool, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		got, found, rs := mediaPlayingRS(tp, id, frame)
		if found && got == want && (want || rs >= 1) || time.Now().After(deadline) {
			if !want && !got && found {
				time.Sleep(300 * time.Millisecond)
				got, _ = mediaPlaying(tp, id, frame)
			}
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// docData waits for data-<key> on the root element of the top-level
// document (or its first child frame) and returns it.
func docData(tp *testPage, key string, frame bool) string {
	tp.t.Helper()
	got := ""
	tp.waitFor("data-"+key, func(d *Doc) bool {
		var doc *dom.Document
		if frame {
			for _, ch := range d.ds.childFrames() {
				doc = ch.doc
			}
		} else {
			doc = d.Document()
		}
		if doc == nil || doc.DocumentElement() == nil {
			return false
		}
		got, _ = doc.DocumentElement().GetAttribute("data-" + key)
		return got != ""
	})
	return got
}

// peekData returns data-<key> of the top-level document now ("" unset).
func peekData(tp *testPage, key string) string {
	got := ""
	tp.do(func(d *Doc) {
		if el := d.Document().DocumentElement(); el != nil {
			got, _ = el.GetAttribute("data-" + key)
		}
	})
	return got
}

const autoplayProbe = `<!doctype html><video id=m autoplay muted src=/m.fake></video><video id=a autoplay src=/m.fake></video>
<button id=b style="width:200px;height:60px">go</button>
<script>
const out = document.documentElement.dataset;
const tryPlay = (k, muted) => { const v = document.createElement('video'); v.muted = muted; v.src = '/m.fake';
  v.play().then(() => out[k] = 'allowed', e => out[k] = e.name); };
tryPlay('pmuted', true); tryPlay('paudible', false);
new AudioContext().resume().then(() => out.ac = 'resolved');
b.onclick = () => { tryPlay('gesture', false); new AudioContext().resume().then(() => out.acg = 'resolved'); };
</script>`

// TestAutoplaySettingModes: each global setting of a profile applied to
// a page: muted and audible autoplay videos, play() without and with a
// gesture, and AudioContext.
func TestAutoplaySettingModes(t *testing.T) {
	srv := autoplayServer(t, func(string) string { return autoplayProbe }, nil)
	A, N := "allowed", "NotAllowedError"
	for _, c := range []struct {
		mode                   AutoplayMode
		muted, audible         bool   // autoplay attribute
		playMuted, playAudible string // play() without a gesture
		acWithoutGesture       bool
	}{
		{AutoplayStandard, true, false, A, N, false},
		{AutoplayBlockAudio, true, false, A, N, false},
		{AutoplayBlockAll, false, false, N, N, false},
		{AutoplayAllow, true, true, A, A, true},
	} {
		t.Run(string(c.mode), func(t *testing.T) {
			prof := profile.OpenInMemory()
			if err := SetAutoplayGlobalMode(prof.Prefs(), c.mode); err != nil {
				t.Fatal(err)
			}
			tp := autoplayPage(t, prof)
			tp.Navigate(srv.URL)
			if got := docData(tp, "pmuted", false); got != c.playMuted {
				t.Errorf("muted play() = %s, want %s", got, c.playMuted)
			}
			if got := docData(tp, "paudible", false); got != c.playAudible {
				t.Errorf("audible play() = %s, want %s", got, c.playAudible)
			}
			if got := waitPlaying(tp, "m", false, c.muted, 2*time.Second); got != c.muted {
				t.Errorf("muted autoplay playing = %v, want %v", got, c.muted)
			}
			if got := waitPlaying(tp, "a", false, c.audible, time.Second); got != c.audible {
				t.Errorf("audible autoplay playing = %v, want %v", got, c.audible)
			}
			if got := peekData(tp, "ac") == "resolved"; got != c.acWithoutGesture {
				t.Errorf("AudioContext started without a gesture = %v, want %v", got, c.acWithoutGesture)
			}
			tp.click("b")
			if got := docData(tp, "gesture", false); got != A {
				t.Errorf("play() from a click = %s, want allowed", got)
			}
			if got := docData(tp, "acg", false); got != "resolved" {
				t.Errorf("AudioContext from a click = %s", got)
			}
		})
	}
}

// TestAutoplaySettingBlockedShowsControls: a video whose autoplay the
// setting refused shows the default controls, and a click on them plays
// it.
func TestAutoplaySettingBlockedShowsControls(t *testing.T) {
	srv := autoplayServer(t, func(string) string {
		return `<!doctype html><body style="margin:0"><video id=v autoplay src=/m.fake style="width:320px;height:160px"></video>`
	}, nil)
	prof := profile.OpenInMemory() // the default: Block audio and video
	tp := autoplayPage(t, prof)
	tp.Navigate(srv.URL)
	tp.waitFor("controls", func(d *Doc) bool {
		v := d.Document().GetElementByID("v")
		return v != nil && mediaControlsShown(v)
	})
	if waitPlaying(tp, "v", false, false, 300*time.Millisecond) {
		t.Fatal("blocked video plays")
	}
	tp.click("v") // the overlay play button at the centre
	if !waitPlaying(tp, "v", false, true, 3*time.Second) {
		t.Error("a click on the blocked video does not play it")
	}
}

// TestAutoplaySettingSiteOverride: a site's exception wins over the
// global setting, either way; pages without a profile keep Chromium's
// policy; ForceAutoplayMode wins over both.
func TestAutoplaySettingSiteOverride(t *testing.T) {
	srv := autoplayServer(t, func(string) string { return autoplayProbe }, nil)
	for _, c := range []struct {
		name                 string
		global, site, forced AutoplayMode
		noProfile            bool
		muted, audible       bool
	}{
		{"default-is-block-all", AutoplayUnset, AutoplayUnset, AutoplayUnset, false, false, false},
		{"block-all-site-allow", AutoplayBlockAll, AutoplayAllow, AutoplayUnset, false, true, true},
		{"allow-site-block-all", AutoplayAllow, AutoplayBlockAll, AutoplayUnset, false, false, false},
		{"allow-site-block-audio", AutoplayAllow, AutoplayBlockAudio, AutoplayUnset, false, true, false},
		{"no-profile", AutoplayUnset, AutoplayUnset, AutoplayUnset, true, true, false},
		{"forced-standard", AutoplayBlockAll, AutoplayUnset, AutoplayStandard, false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var prof *profile.Profile
			if !c.noProfile {
				prof = profile.OpenInMemory()
				if c.global != AutoplayUnset {
					if err := SetAutoplayGlobalMode(prof.Prefs(), c.global); err != nil {
						t.Fatal(err)
					}
				}
				if c.site != AutoplayUnset {
					if err := SetAutoplaySiteMode(prof.Prefs(), srv.URL, c.site); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.forced != AutoplayUnset {
				ForceAutoplayMode(c.forced)
				t.Cleanup(func() { ForceAutoplayMode(AutoplayUnset) })
			}
			tp := autoplayPage(t, prof)
			tp.Navigate(srv.URL)
			docData(tp, "paudible", false)
			if got := waitPlaying(tp, "m", false, c.muted, 2*time.Second); got != c.muted {
				t.Errorf("muted autoplay playing = %v, want %v", got, c.muted)
			}
			if got := waitPlaying(tp, "a", false, c.audible, time.Second); got != c.audible {
				t.Errorf("audible autoplay playing = %v, want %v", got, c.audible)
			}
		})
	}
}

// TestAutoplaySettingFrames: a frame follows the top-level site's
// setting, not its own site's, and the "autoplay" permissions-policy
// feature still gates a cross-origin frame under Allow.
func TestAutoplaySettingFrames(t *testing.T) {
	const frame = `<!doctype html><video id=m autoplay muted src=/m.fake></video><script>
const v = document.createElement('video'); v.src = '/m.fake';
v.play().then(() => document.documentElement.dataset.out = 'allowed', e => document.documentElement.dataset.out = e.name);
</script>`
	other := autoplayServer(t, func(string) string { return frame }, nil)
	// another site: localhost, where the top-level page is on 127.0.0.1
	otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	for _, c := range []struct {
		name            string
		topMode, frMode AutoplayMode // site exceptions of the top-level and the frame's sites
		allow           string
		play            string // the frame's audible play()
		muted           bool   // the frame's muted autoplay
	}{
		{"allow-with-feature", AutoplayAllow, AutoplayBlockAll, `allow="autoplay"`, "allowed", true},
		{"allow-without-feature", AutoplayAllow, AutoplayBlockAll, ``, "NotAllowedError", true},
		{"block-all-with-feature", AutoplayBlockAll, AutoplayAllow, `allow="autoplay"`, "NotAllowedError", false},
		{"standard", AutoplayStandard, AutoplayAllow, `allow="autoplay"`, "NotAllowedError", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := autoplayServer(t, func(string) string {
				return fmt.Sprintf(`<!doctype html><iframe %s src="%s/f"></iframe>`, c.allow, otherURL)
			}, nil)
			prof := profile.OpenInMemory()
			ps := prof.Prefs()
			if err := SetAutoplaySiteMode(ps, top.URL, c.topMode); err != nil {
				t.Fatal(err)
			}
			if err := SetAutoplaySiteMode(ps, otherURL, c.frMode); err != nil {
				t.Fatal(err)
			}
			tp := autoplayPage(t, prof)
			tp.Navigate(top.URL)
			if got := docData(tp, "out", true); got != c.play {
				t.Errorf("frame play() = %s, want %s", got, c.play)
			}
			if got := waitPlaying(tp, "m", true, c.muted, 2*time.Second); got != c.muted {
				t.Errorf("frame muted autoplay playing = %v, want %v", got, c.muted)
			}
		})
	}
}

// TestAutoplaySettingStore: the global setting and the exceptions are
// saved, validated and listed; a private profile linked to the regular
// one starts from its setting and keeps its own changes.
func TestAutoplaySettingStore(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	if got := AutoplayGlobalMode(ps); got != AutoplayBlockAll {
		t.Fatalf("default = %q", got)
	}
	if SetAutoplayGlobalMode(ps, "bogus") == nil || SetAutoplaySiteMode(ps, "example.com", "bogus") == nil || SetAutoplaySiteMode(ps, "file:///x", AutoplayAllow) == nil {
		t.Error("invalid values accepted")
	}
	if err := SetAutoplaySiteMode(ps, "https://www.example.com/page", AutoplayAllow); err != nil {
		t.Fatal(err)
	}
	if got := AutoplayModeFor(ps, "example.com"); got != AutoplayAllow {
		t.Errorf("example.com = %q", got)
	}
	if got := AutoplayModeFor(ps, "other.example"); got != AutoplayBlockAll {
		t.Errorf("other.example = %q", got)
	}
	if l := AutoplaySites(ps); len(l) != 1 || l[0].Site != "example.com" || l[0].Mode != AutoplayAllow {
		t.Errorf("sites = %+v", l)
	}
	priv := profile.OpenPrivate(ps.Get(), nil)
	t.Cleanup(func() { priv.Close() })
	priv.LinkRegular(prof)
	pps := priv.Prefs()
	if got := AutoplayModeFor(pps, "example.com"); got != AutoplayAllow {
		t.Errorf("private window: example.com = %q", got)
	}
	if err := SetAutoplaySiteMode(pps, "private.example", AutoplayBlockAudio); err != nil {
		t.Fatal(err)
	}
	if got := AutoplaySiteMode(ps, "private.example"); got != AutoplayUnset {
		t.Errorf("a private window's exception reached the regular profile: %q", got)
	}
	if err := SetAutoplayGlobalMode(ps, AutoplayStandard); err != nil {
		t.Fatal(err)
	}
	if got := AutoplayGlobalMode(pps); got != AutoplayStandard {
		t.Errorf("private window does not follow the global setting: %q", got)
	}
	if err := SetAutoplaySiteMode(ps, "example.com", AutoplayUnset); err != nil {
		t.Fatal(err)
	}
	if len(AutoplaySites(ps)) != 0 {
		t.Error("reset kept the exception")
	}
}

// TestAutoplaySettingsSection: about:settings "Autoplay" shows the
// global setting and the exceptions, and its forms change, add and reset
// them.
func TestAutoplaySettingsSection(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	c := &SettingsContext{Profile: prof, Prefs: ps, section: "autoplay"}
	q := func(kv ...string) map[string][]string {
		m := map[string][]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = []string{kv[i+1]}
		}
		return m
	}
	html := string(renderAutoplaySettings(c))
	if !strings.Contains(html, `value="block" checked`) || !strings.Contains(html, "No site has its own autoplay setting") {
		t.Fatalf("default section: %s", html)
	}
	autoplaySettingsAction(c, q("op", "mode", "mode", "standard"))
	if AutoplayGlobalMode(ps) != AutoplayStandard {
		t.Fatal("global setting not saved")
	}
	autoplaySettingsAction(c, q("op", "mode", "mode", "bogus"))
	if AutoplayGlobalMode(ps) != AutoplayStandard {
		t.Fatal("bogus mode applied")
	}
	autoplaySettingsAction(c, q("op", "add", "site", "https://www.Example.com/watch", "v", "allow"))
	if AutoplaySiteMode(ps, "example.com") != AutoplayAllow {
		t.Fatal("added site not saved")
	}
	if msg := autoplaySettingsAction(c, q("op", "add", "site", "javascript:alert(1)", "v", "allow")); msg != "Invalid site." {
		t.Errorf("invalid site: %q", msg)
	}
	html = string(renderAutoplaySettings(c))
	if !strings.Contains(html, `value="standard" checked`) || !strings.Contains(html, "example.com") || !strings.Contains(html, `value="allow" selected`) {
		t.Fatalf("section after changes: %s", html)
	}
	autoplaySettingsAction(c, q("op", "site", "site", "example.com", "v", "block-audio"))
	if AutoplaySiteMode(ps, "example.com") != AutoplayBlockAudio {
		t.Fatal("site change not saved")
	}
	autoplaySettingsAction(c, q("op", "site", "site", "example.com", "do2", "reset"))
	if AutoplaySiteMode(ps, "example.com") != AutoplayUnset {
		t.Fatal("reset kept the exception")
	}
}

// TestAutoplaySettingCallExempt: under Block audio and video a
// MediaStream in a <video autoplay> (a call's remote video) plays once
// the top-level origin has camera or microphone permission.
func TestAutoplaySettingCallExempt(t *testing.T) {
	srv := autoplayServer(t, func(string) string {
		return `<!doctype html><canvas width=64 height=32></canvas><video id=v autoplay></video><script>
const cv = document.querySelector('canvas'); cv.getContext('2d').fillRect(0, 0, 64, 32);
document.getElementById('v').srcObject = cv.captureStream();
document.documentElement.dataset.out = 'ready';
</script>`
	}, nil)
	for _, c := range []struct {
		name string
		kind string // the permission saved ("" none)
		want bool
	}{
		{"no-permission", "", false},
		{"camera", PermissionCamera, true},
		{"microphone", PermissionMicrophone, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			prof := profile.OpenInMemory() // the default: Block audio and video
			if c.kind != "" {
				if err := SetMediaPermission(prof.PermissionPrefs(), srv.URL, c.kind, profile.ToggleAllow); err != nil {
					t.Fatal(err)
				}
			}
			tp := autoplayPage(t, prof)
			tp.Navigate(srv.URL)
			docData(tp, "out", false)
			if got := waitPlaying(tp, "v", false, c.want, 2*time.Second); got != c.want {
				t.Errorf("stream playing = %v, want %v", got, c.want)
			}
		})
	}
}
