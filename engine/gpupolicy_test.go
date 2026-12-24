package engine

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile"
)

// GPU WebGL policy (gpupolicy.go) and the slow-3D hint (gpuhint.go).

// noGPUEnv makes BROWSER_GPU unset for the test.
func noGPUEnv(t *testing.T) {
	old, oldAvail := gpuEnv, GPUHelperAvailable
	gpuEnv = func() string { return "" }
	// Deterministic: the real client.Available depends on the host
	// (user namespaces, Landlock, a render node).
	GPUHelperAvailable = func() bool { return true }
	t.Cleanup(func() { gpuEnv, GPUHelperAvailable = old, oldAvail })
}

func TestGPUPolicyDefaultsOff(t *testing.T) {
	noGPUEnv(t)
	prof := profile.OpenInMemory()
	if m := GPUModeOf(prof.Prefs()); m != GPUModeAsk {
		t.Fatalf("default mode %q, want ask", m)
	}
	if m := EffectiveGPUMode(prof.Prefs()); m != GPUModeAsk {
		t.Fatalf("effective mode %q", m)
	}
	if len(GPUPermissionSites(prof.PermissionPrefs())) != 0 {
		t.Fatal("a fresh profile allows sites")
	}
	if GPUPermission(prof.PermissionPrefs(), "example.com") != profile.ToggleDefault {
		t.Fatal("fresh permission set")
	}
	if gpuDecide(GPUModeAsk, profile.ToggleDefault, "example.com", "example.com", false) {
		t.Fatal("GPU on by default")
	}
}

func TestGPUDecide(t *testing.T) {
	A, B, D := profile.ToggleAllow, profile.ToggleBlock, profile.ToggleDefault
	for _, c := range []struct {
		mode     GPUMode
		perm     profile.Toggle
		top, doc string
		internal bool
		want     bool
	}{
		{GPUModeAsk, A, "a.com", "a.com", false, true},
		{GPUModeAsk, A, "a.com", "b.com", false, false}, // cross-site frame stays software
		{GPUModeAsk, A, "a.com", "", false, false},      // opaque/unknown frame
		{GPUModeAsk, B, "a.com", "a.com", false, false},
		{GPUModeAsk, D, "a.com", "a.com", false, false},
		{GPUModeAsk, A, "file:", "file:", false, false},
		{GPUModeAsk, A, "", "", false, false},
		{GPUModeAsk, A, "a.com", "a.com", true, false}, // internal pages
		{GPUModeOff, A, "a.com", "a.com", false, false},
		{GPUModeAll, D, "a.com", "b.com", false, true},
		{GPUModeAll, B, "a.com", "a.com", false, true},
		{GPUModeAll, D, "a.com", "a.com", true, false},
	} {
		if got := gpuDecide(c.mode, c.perm, c.top, c.doc, c.internal); got != c.want {
			t.Errorf("gpuDecide(%v) = %v", c, got)
		}
	}
}

func TestGPUEnvOverride(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	env := ""
	old := gpuEnv
	gpuEnv = func() string { return env }
	t.Cleanup(func() { gpuEnv = old })
	if err := SetGPUMode(ps, GPUModeAll); err != nil {
		t.Fatal(err)
	}
	env = "0"
	if m := EffectiveGPUMode(ps); m != GPUModeOff {
		t.Fatalf("BROWSER_GPU=0 gives %q", m)
	}
	if GPUModeOf(ps) != GPUModeAll {
		t.Fatal("the stored setting changed")
	}
	if !strings.Contains(gpuEnvNote(), "BROWSER_GPU=0") {
		t.Fatalf("note %q", gpuEnvNote())
	}
	env = "1"
	_ = SetGPUMode(ps, GPUModeOff)
	if m := EffectiveGPUMode(ps); m != GPUModeAll {
		t.Fatalf("BROWSER_GPU=1 gives %q", m)
	}
	env = "yes"
	if m := EffectiveGPUMode(ps); m != GPUModeOff {
		t.Fatalf("unknown value: %q", m)
	}
}

func TestGPUPermissionStore(t *testing.T) {
	noGPUEnv(t)
	prof := profile.OpenInMemory()
	ps := prof.PermissionPrefs()
	if err := SetGPUPermission(ps, "WWW.Example.com", profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if v := GPUPermission(ps, "example.com"); v != profile.ToggleAllow {
		t.Fatalf("stored under %v", GPUPermissionSites(ps))
	}
	if GPUPermission(ps, "other.com") != profile.ToggleDefault {
		t.Fatal("leaks to another site")
	}
	if err := SetGPUPermission(ps, "", profile.ToggleAllow); err == nil {
		t.Fatal("empty site accepted")
	}
	_ = SetGPUPermission(ps, "b.org", profile.ToggleBlock)
	if s := GPUPermissionSites(ps); len(s) != 2 || s[0].Site != "b.org" || s[1].Value != profile.ToggleAllow {
		t.Fatalf("sites %v", s)
	}
	_ = ClearGPUPermissions(ps, "example.com")
	if GPUPermission(ps, "example.com") != profile.ToggleDefault {
		t.Fatal("reset kept")
	}
	_ = ClearGPUPermissions(ps, "")
	if len(GPUPermissionSites(ps)) != 0 || len(ps.Extra(gpuPermKey)) != 0 {
		t.Fatal("clear all kept")
	}
	// corrupt data is dropped, never trusted
	_ = ps.SetExtra(gpuPermKey, []byte(`{"sites":{"bad host!":{"v":"allow"},"ok.com":{"v":"maybe"},"x.com":{"v":"allow"}}}`))
	if s := GPUPermissionSites(ps); len(s) != 1 || s[0].Site != "x.com" {
		t.Fatalf("sanitized %v", s)
	}
}

// Private windows: the permission lives in the private profile's memory
// only (session); the global setting follows the regular profile.
func TestGPUPermissionPrivate(t *testing.T) {
	noGPUEnv(t)
	reg := profile.OpenInMemory()
	priv := profile.OpenPrivate(reg.Prefs().Get(), nil)
	priv.LinkRegular(reg)
	if err := SetGPUPermission(priv.PermissionPrefs(), "a.com", profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if GPUPermission(reg.PermissionPrefs(), "a.com") != profile.ToggleDefault {
		t.Fatal("a private decision reached the regular profile")
	}
	_ = SetGPUPermission(reg.PermissionPrefs(), "r.com", profile.ToggleAllow)
	if GPUPermission(priv.PermissionPrefs(), "r.com") != profile.ToggleDefault {
		t.Fatal("private took the regular profile's per-site state")
	}
	if err := SetGPUMode(reg.Prefs(), GPUModeOff); err != nil {
		t.Fatal(err)
	}
	if m := GPUModeOf(priv.Prefs()); m != GPUModeOff {
		t.Fatalf("private window does not follow the setting: %q", m)
	}
	priv.Close()
	// the next private session starts empty
	priv2 := profile.OpenPrivate(reg.Prefs().Get(), nil)
	priv2.LinkRegular(reg)
	defer priv2.Close()
	if GPUPermission(priv2.PermissionPrefs(), "a.com") != profile.ToggleDefault {
		t.Fatal("private permission outlived the session")
	}
}

func TestGPUShutdownWhenOff(t *testing.T) {
	noGPUEnv(t)
	var calls atomic.Int32
	done := make(chan struct{}, 4)
	old := GPUHelperShutdown
	GPUHelperShutdown = func() { calls.Add(1); done <- struct{}{} }
	t.Cleanup(func() { GPUHelperShutdown = old })
	ps := profile.OpenInMemory().Prefs()
	_ = SetGPUMode(ps, GPUModeAll)
	if err := SetGPUMode(ps, GPUModeOff); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown hook not called")
	}
	_ = SetGPUMode(ps, GPUModeOff) // no change: no second call
	_ = SetGPUMode(ps, GPUModeAsk)
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("shutdown called %d times", n)
	}
	if err := SetGPUMode(ps, "turbo"); err == nil {
		t.Fatal("invalid mode accepted")
	}
}

// WebGLUseGPU per document: off by default, the allowed site only, its
// same-site frames but not cross-site ones; revoking reloads the tab.
func TestWebGLUseGPUPerSite(t *testing.T) {
	noGPUEnv(t)
	pages := map[string]string{"/f": `<!doctype html><p>frame`}
	s := newServer(t, pages) // the handler reads pages on each request
	cross := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	pages["/top"] = `<!doctype html><iframe id=same src="` + s.URL + `/f"></iframe><iframe id=cross src="` + cross + `/f"></iframe>`
	topURL := s.URL + "/top"
	prof := profile.OpenInMemory()
	var reloads sync.Map
	oldReload := gpuReload
	gpuReload = func(p *Page) { n, _ := reloads.LoadOrStore(p, new(atomic.Int32)); n.(*atomic.Int32).Add(1) }
	t.Cleanup(func() { gpuReload = oldReload })
	reloadsOf := func(p *Page) int32 {
		if n, ok := reloads.Load(p); ok {
			return n.(*atomic.Int32).Load()
		}
		return 0
	}
	tp := newWebPage(t, withProfile(prof))
	tp.load(topURL)
	ask := func() (topV, same, crossV bool, n int) {
		tp.do(func(d *Doc) {
			ds := d.ds
			topV = webHost{&host{ds}}.WebGLUseGPU()
			for _, f := range ds.childFrames() {
				n++
				v := webHost{&host{f}}.WebGLUseGPU()
				if f.jsSite == ds.jsSite {
					same = v
				} else {
					crossV = v
				}
			}
		})
		return
	}
	tp.waitFor("frames", func(d *Doc) bool { return len(d.ds.childFrames()) == 2 })
	if a, b, c, n := ask(); a || b || c || n != 2 {
		t.Fatalf("default: top %v same %v cross %v (%d frames)", a, b, c, n)
	}
	if !tp.UsesWebGL() {
		t.Fatal("UsesWebGL false after a decision")
	}
	// another site's page with a decision of its own
	other := newWebPage(t, withProfile(prof))
	other.load(cross + "/f")
	other.do(func(d *Doc) { webHost{&host{d.ds}}.WebGLUseGPU() })

	if err := SetGPUPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if a, b, c, _ := ask(); !a || !b || c {
		t.Fatalf("allowed: top %v same %v cross %v", a, b, c)
	}
	tp.waitFor("reload", func(*Doc) bool { return reloadsOf(tp.Page) == 1 })
	other.do(func(d *Doc) {
		if (webHost{&host{d.ds}}).WebGLUseGPU() {
			t.Error("another site uses the GPU")
		}
	})
	if n := reloadsOf(other.Page); n != 0 {
		t.Fatalf("another site's tab reloaded %d times", n)
	}
	// revoking flips the policy and reloads again
	_ = SetGPUPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleBlock)
	tp.waitFor("reload after revoke", func(*Doc) bool { return reloadsOf(tp.Page) == 2 })
	if a, _, _, _ := ask(); a {
		t.Fatal("revoked site still uses the GPU")
	}
	// the global setting Off wins over an allow; All covers every frame
	_ = SetGPUPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleAllow)
	_ = SetGPUMode(prof.Prefs(), GPUModeOff)
	if a, b, _, _ := ask(); a || b {
		t.Fatal("Off: GPU used")
	}
	_ = SetGPUMode(prof.Prefs(), GPUModeAll)
	if a, b, c, _ := ask(); !a || !b || !c {
		t.Fatalf("All: top %v same %v cross %v", a, b, c)
	}
	// BROWSER_GPU=0 overrides All
	gpuEnv = func() string { return "0" }
	if a, b, c, _ := ask(); a || b || c {
		t.Fatal("BROWSER_GPU=0: GPU used")
	}
}

func TestGPUSettingsSection(t *testing.T) {
	noGPUEnv(t)
	prof := profile.OpenInMemory()
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), section: "gpu"}
	html := string(renderGPUSettings(c))
	if !strings.Contains(html, `value="ask" checked`) || !strings.Contains(html, "No site has a saved GPU permission") {
		t.Fatalf("default section: %s", html)
	}
	q := func(kv ...string) map[string][]string {
		m := map[string][]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = []string{kv[i+1]}
		}
		return m
	}
	gpuSettingsAction(c, q("op", "mode", "mode", "all"))
	if GPUModeOf(prof.Prefs()) != GPUModeAll {
		t.Fatal("mode not saved")
	}
	gpuSettingsAction(c, q("op", "mode", "mode", "bogus"))
	if GPUModeOf(prof.Prefs()) != GPUModeAll {
		t.Fatal("bogus mode applied")
	}
	_ = SetGPUPermission(prof.Prefs(), "a.com", profile.ToggleAllow)
	html = string(renderGPUSettings(c))
	if !strings.Contains(html, "a.com") {
		t.Fatalf("site not listed: %s", html)
	}
	gpuSettingsAction(c, q("op", "site", "site", "a.com", "v", "block"))
	if GPUPermission(prof.Prefs(), "a.com") != profile.ToggleBlock {
		t.Fatal("site change not saved")
	}
	gpuSettingsAction(c, q("op", "site", "site", "a.com", "do2", "reset"))
	if GPUPermission(prof.Prefs(), "a.com") != profile.ToggleDefault {
		t.Fatal("reset not applied")
	}
}

// ---------------------------------------------------------------------------
// Hint

func feed(f *frameWindow, start time.Time, iv time.Duration, n int) (time.Time, int) {
	t := start
	for i := 0; i < n; i++ {
		if f.add(t) {
			return t, i
		}
		t = t.Add(iv)
	}
	return t, -1
}

func TestGPUHintThreshold(t *testing.T) {
	t0 := time.Unix(1000, 0)
	// just under the threshold: never
	var f frameWindow
	if _, i := feed(&f, t0, 49*time.Millisecond, 1000); i >= 0 {
		t.Fatalf("49 ms frames hinted at frame %d", i)
	}
	// exactly at it: not "over"
	f = frameWindow{}
	if _, i := feed(&f, t0, 50*time.Millisecond, 1000); i >= 0 {
		t.Fatalf("50 ms frames hinted at frame %d", i)
	}
	// just over: once the window (4 s) is covered
	f = frameWindow{}
	at, i := feed(&f, t0, 51*time.Millisecond, 1000)
	if i < 0 {
		t.Fatal("51 ms frames never hinted")
	}
	if d := at.Sub(t0); d < gpuHintWindow || d > gpuHintWindow+51*time.Millisecond {
		t.Fatalf("hinted after %v, want the 4 s window", d)
	}
	// 3.9 s of slow frames, a pause over 2 s, 3.9 s again: never covered
	f = frameWindow{}
	end, i := feed(&f, t0, 100*time.Millisecond, 39)
	if i >= 0 {
		t.Fatal("hinted before the window was covered")
	}
	if _, i := feed(&f, end.Add(3*time.Second), 100*time.Millisecond, 39); i >= 0 {
		t.Fatal("a pause did not start the window over")
	}
	// a median, not a mean: a few long stalls among fast frames do not count
	f = frameWindow{}
	tt := t0
	for k := 0; k < 400; k++ {
		iv := 16 * time.Millisecond
		if k%10 == 0 {
			iv = 400 * time.Millisecond
		}
		tt = tt.Add(iv)
		if f.add(tt) {
			t.Fatal("stalls among fast frames hinted")
		}
	}
	if len(f.ts) > gpuHintMaxSamples {
		t.Fatalf("%d samples kept", len(f.ts))
	}
}

func resetGPUHinted(t *testing.T) {
	gpuHinted.mu.Lock()
	gpuHinted.m = nil
	gpuHinted.mu.Unlock()
	t.Cleanup(func() {
		gpuHinted.mu.Lock()
		gpuHinted.m = nil
		gpuHinted.mu.Unlock()
	})
}

// slowGLPage animates a WebGL canvas with animation frames.
const slowGLPage = `<!doctype html><canvas id=c width=64 height=64></canvas><script>
var gl = document.getElementById('c').getContext('webgl');
function f(){ gl.clearColor(Math.random(), 0, 0, 1); gl.clear(gl.COLOR_BUFFER_BIT); requestAnimationFrame(f) }
requestAnimationFrame(f); console.log('GL:' + (gl ? 'yes' : 'no'))
</script>`

// fakeGPUClock advances by iv on every reading, so every sample is iv
// after the previous one whatever the real frame rate.
func fakeGPUClock(t *testing.T, iv time.Duration) *atomic.Int64 {
	var n atomic.Int64
	old := gpuHintNow
	t0 := time.Unix(5000, 0)
	gpuHintNow = func() time.Time { return t0.Add(time.Duration(n.Add(1)) * iv) }
	t.Cleanup(func() { gpuHintNow = old })
	return &n
}

// driveGPUHint takes up to n samples on the page loop, deterministically
// (the page's rAF loop always has a callback pending between frames;
// rendering steps may add more samples, all spaced by the fake clock),
// stopping when done reports true.
func driveGPUHint(tp *testPage, n int, done func() bool) {
	tp.do(func(d *Doc) {
		for i := 0; i < n && !done(); i++ {
			d.ds.p.gpuHintFrame()
		}
	})
}

func TestGPUHintPage(t *testing.T) {
	noGPUEnv(t)
	resetGPUHinted(t)
	s := newServer(t, map[string]string{"/gl": slowGLPage})
	samples := fakeGPUClock(t, 60*time.Millisecond)
	var mu sync.Mutex
	var hints []GPUHint
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.OnGPUHint = func(h GPUHint) { mu.Lock(); hints = append(hints, h); mu.Unlock() }
	})
	tp.load(s.URL + "/gl")
	if !waitLog(tp, "GL:yes") {
		t.Skipf("no WebGL context: %v", tp.logs.get(""))
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(hints) }
	driveGPUHint(tp, 200, func() bool { return count() > 0 })
	if count() == 0 {
		t.Fatalf("no hint after %d slow samples", samples.Load())
	}
	mu.Lock()
	h := hints[0]
	mu.Unlock()
	if h.Site != "127.0.0.1" {
		t.Fatalf("hint %+v", h)
	}
	if n := samples.Load(); n < int64(gpuHintWindow/(60*time.Millisecond)) {
		t.Fatalf("hinted after %d samples", n)
	}
	// once per site per session: a reload does not hint again
	tp.load(s.URL + "/gl")
	at := samples.Load()
	driveGPUHint(tp, 200, func() bool { return count() > 1 })
	if count() != 1 || samples.Load() != at { // a hinted site is not even sampled again
		t.Fatalf("%d hints for one site, %d new samples", count(), samples.Load()-at)
	}
}

func TestGPUHintFastPageNone(t *testing.T) {
	noGPUEnv(t)
	resetGPUHinted(t)
	s := newServer(t, map[string]string{"/gl": slowGLPage})
	samples := fakeGPUClock(t, 45*time.Millisecond) // under the threshold
	var hinted atomic.Bool
	tp := newWebPage(t, withProfile(profile.OpenInMemory()), func(c *Config) {
		c.OnGPUHint = func(GPUHint) { hinted.Store(true) }
	})
	tp.load(s.URL + "/gl")
	if !waitLog(tp, "GL:yes") {
		t.Skip("no WebGL context")
	}
	driveGPUHint(tp, 200, hinted.Load)
	if n := samples.Load(); n < 200 {
		t.Fatalf("only %d samples", n)
	}
	if hinted.Load() {
		t.Fatal("hinted for a page over 20 fps")
	}
}

func TestGPUHintTextModeNone(t *testing.T) {
	noGPUEnv(t)
	resetGPUHinted(t)
	s := newServer(t, map[string]string{"/gl": slowGLPage})
	samples := fakeGPUClock(t, 100*time.Millisecond)
	var hinted atomic.Bool
	tp := newWebPage(t, withProfile(profile.OpenInMemory()), func(c *Config) {
		c.TextMode = true
		c.OnGPUHint = func(GPUHint) { hinted.Store(true) }
	})
	tp.load(s.URL + "/gl")
	time.Sleep(700 * time.Millisecond)
	if hinted.Load() || samples.Load() != 0 {
		t.Fatalf("text mode sampled %d frames, hinted %v", samples.Load(), hinted.Load())
	}
}

// The rules after the threshold: the setting, a stored decision ("don't
// ask again"), helper availability, once per site per session.
func TestGPUHintRules(t *testing.T) {
	noGPUEnv(t)
	resetGPUHinted(t)
	s := newServer(t, map[string]string{"/p": `<!doctype html><p>x`})
	var mu sync.Mutex
	var hints []string
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.OnGPUHint = func(h GPUHint) { mu.Lock(); hints = append(hints, h.Site); mu.Unlock() }
	})
	tp.load(s.URL + "/p")
	try := func() (n int) {
		tp.do(func(d *Doc) { tp.Page.gpuMaybeHint(d.ds) })
		mu.Lock()
		defer mu.Unlock()
		return len(hints)
	}
	_ = SetGPUMode(prof.Prefs(), GPUModeOff)
	if try() != 0 {
		t.Fatal("hint with the setting Off")
	}
	_ = SetGPUMode(prof.Prefs(), GPUModeAll)
	if try() != 0 {
		t.Fatal("hint with All sites")
	}
	_ = SetGPUMode(prof.Prefs(), GPUModeAsk)
	gpuEnv = func() string { return "1" }
	if try() != 0 {
		t.Fatal("hint under BROWSER_GPU=1")
	}
	gpuEnv = func() string { return "" }
	_ = SetGPUPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleBlock) // "don't ask again"
	if try() != 0 {
		t.Fatal("hint after don't ask again")
	}
	if !strings.Contains(string(prof.PermissionPrefs().Extra(gpuPermKey)), `"127.0.0.1"`) {
		t.Fatal("don't ask again not stored in the profile")
	}
	_ = SetGPUPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleAllow)
	if try() != 0 {
		t.Fatal("hint for an allowed site")
	}
	_ = ClearGPUPermissions(prof.PermissionPrefs(), "127.0.0.1")
	oldAvail := GPUHelperAvailable
	GPUHelperAvailable = func() bool { return false }
	if try() != 0 {
		t.Fatal("hint without a GPU helper")
	}
	GPUHelperAvailable = oldAvail
	if try() != 1 {
		t.Fatal("no hint when everything allows it")
	}
	if try() != 1 {
		t.Fatal("second hint for the site in one session")
	}
}
