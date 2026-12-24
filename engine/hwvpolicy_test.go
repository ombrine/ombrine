package engine

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
	"browser/media/mstream"
	"browser/profile"
	"browser/rtc/pc"
)

// Hardware video policy (hwvpolicy.go).

// noHWVEnv makes BROWSER_HWCODEC unset and the prompt state fresh.
func noHWVEnv(t *testing.T) {
	old := hwvEnv
	hwvEnv = func() string { return "" }
	hwvPrompted.mu.Lock()
	hwvPrompted.m = nil
	hwvPrompted.mu.Unlock()
	t.Cleanup(func() {
		hwvEnv = old
		hwvPrompted.mu.Lock()
		hwvPrompted.m = nil
		hwvPrompted.mu.Unlock()
	})
}

// testBuiltins replaces the built-in list for the test.
func testBuiltins(t *testing.T, hosts ...string) {
	old := HWVideoBuiltinSites
	HWVideoBuiltinSites = hosts
	t.Cleanup(func() { HWVideoBuiltinSites = old })
}

func TestHWVideoDefaults(t *testing.T) {
	noHWVEnv(t)
	prof := profile.OpenInMemory()
	if m := HWVideoModeOf(prof.Prefs()); m != HWVideoSites {
		t.Fatalf("default mode %q", m)
	}
	for _, c := range []struct {
		host, site string
		want       bool
	}{
		{"www.youtube.com", "youtube.com", true},
		{"youtube.com", "youtube.com", true},
		{"m.youtube.com", "youtube.com", true},
		{"www.youtube-nocookie.com", "youtube-nocookie.com", true},
		{"notyoutube.com", "notyoutube.com", false},
		{"youtube.com.evil.example", "evil.example", false},
		{"meet.google.com", "google.com", true},
		{"mail.google.com", "google.com", false}, // the entry is the host, not the registrable domain
		{"google.com", "google.com", false},
		{"app.zoom.us", "zoom.us", true},
		{"teams.microsoft.com", "microsoft.com", true},
		{"www.microsoft.com", "microsoft.com", false},
		{"blog.example", "blog.example", false},
	} {
		if got := hwvAllowed(prof.Prefs(), prof.PermissionPrefs(), c.host, c.site); got != c.want {
			t.Errorf("%s: allowed %v, want %v", c.host, got, c.want)
		}
	}
	if hwvAllowed(prof.Prefs(), prof.PermissionPrefs(), "", "file:") {
		t.Error("file: allowed")
	}
}

func TestHWVideoDecide(t *testing.T) {
	A, B, D := profile.ToggleAllow, profile.ToggleBlock, profile.ToggleDefault
	for _, c := range []struct {
		mode    HWVideoMode
		perm    profile.Toggle
		builtin bool
		want    bool
	}{
		{HWVideoSites, D, true, true},
		{HWVideoSites, D, false, false},
		{HWVideoSites, A, false, true},
		{HWVideoSites, B, true, false}, // block removes a built-in site
		{HWVideoOff, A, true, false},
		{HWVideoAll, B, false, true},
		{HWVideoAll, D, false, true},
	} {
		if got := hwvDecide(c.mode, c.perm, c.builtin); got != c.want {
			t.Errorf("hwvDecide(%v) = %v", c, got)
		}
	}
}

func TestHWVideoBuiltinEdit(t *testing.T) {
	noHWVEnv(t)
	prof := profile.OpenInMemory()
	ps, perms := prof.Prefs(), prof.PermissionPrefs()
	if !hwvAllowed(ps, perms, "www.youtube.com", "youtube.com") {
		t.Fatal("youtube not allowed by default")
	}
	if err := SetHWVideoBuiltin(ps, "youtube.com", false); err != nil {
		t.Fatal(err)
	}
	if hwvAllowed(ps, perms, "www.youtube.com", "youtube.com") || !hwvAllowed(ps, perms, "www.youtube-nocookie.com", "youtube-nocookie.com") {
		t.Fatal("removing youtube.com")
	}
	if err := SetHWVideoBuiltin(ps, "example.com", false); err == nil {
		t.Fatal("not a built-in site accepted")
	}
	_ = SetHWVideoPermission(perms, "youtube.com", profile.ToggleAllow)
	if !hwvAllowed(ps, perms, "www.youtube.com", "youtube.com") {
		t.Fatal("an explicit allow does not win")
	}
	_ = ClearHWVideoPermissions(perms, "")
	if err := RestoreHWVideoBuiltins(ps); err != nil {
		t.Fatal(err)
	}
	if !hwvAllowed(ps, perms, "www.youtube.com", "youtube.com") {
		t.Fatal("restore")
	}
	for _, b := range HWVideoBuiltins(ps) {
		if !b.Active {
			t.Fatalf("%s inactive after restore", b.Host)
		}
	}
	// the setting is stored only when it differs from the default
	if raw := ps.Extra(hwvModeKey); len(raw) != 0 {
		t.Fatalf("default stored: %s", raw)
	}
	_ = SetHWVideoMode(ps, HWVideoOff)
	if hwvAllowed(ps, perms, "www.youtube.com", "youtube.com") {
		t.Fatal("Off: built-in site allowed")
	}
	_ = SetHWVideoMode(ps, HWVideoAll)
	if !hwvAllowed(ps, perms, "blog.example", "blog.example") {
		t.Fatal("All: site not allowed")
	}
	if err := SetHWVideoMode(ps, "turbo"); err == nil {
		t.Fatal("invalid mode accepted")
	}
}

func TestHWVideoEnvOverride(t *testing.T) {
	noHWVEnv(t)
	prof := profile.OpenInMemory()
	ps, perms := prof.Prefs(), prof.PermissionPrefs()
	_ = SetHWVideoMode(ps, HWVideoOff)
	for _, v := range []string{"off", "hardware", "software", "OFF", "0", "none"} {
		hwvEnv = func() string { return v }
		if _, ok := HWVideoEnvOverride(); !ok {
			t.Errorf("%q not recognised", v)
		}
		// the codec layer applies the variable alone: no per-site limit
		if !hwvAllowed(ps, perms, "blog.example", "blog.example") {
			t.Errorf("BROWSER_HWCODEC=%s: per-site policy still applied", v)
		}
	}
	hwvEnv = func() string { return "bogus" }
	if _, ok := HWVideoEnvOverride(); ok || hwvAllowed(ps, perms, "blog.example", "blog.example") {
		t.Error("unknown value treated as an override")
	}
}

func TestHWVideoPermissionPrivate(t *testing.T) {
	noHWVEnv(t)
	reg := profile.OpenInMemory()
	priv := profile.OpenPrivate(reg.Prefs().Get(), nil)
	priv.LinkRegular(reg)
	if err := SetHWVideoPermission(priv.PermissionPrefs(), "a.com", profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if HWVideoPermission(reg.PermissionPrefs(), "a.com") != profile.ToggleDefault {
		t.Fatal("a private grant reached the regular profile")
	}
	if !hwvAllowed(priv.Prefs(), priv.PermissionPrefs(), "a.com", "a.com") {
		t.Fatal("private grant not applied in the private session")
	}
	if err := SetHWVideoMode(reg.Prefs(), HWVideoOff); err != nil {
		t.Fatal(err)
	}
	if HWVideoModeOf(priv.Prefs()) != HWVideoOff {
		t.Fatal("private window does not follow the setting")
	}
	priv.Close()
	priv2 := profile.OpenPrivate(reg.Prefs().Get(), nil)
	priv2.LinkRegular(reg)
	defer priv2.Close()
	if HWVideoPermission(priv2.PermissionPrefs(), "a.com") != profile.ToggleDefault {
		t.Fatal("private grant outlived the session")
	}
}

func TestHWVideoSettingsSection(t *testing.T) {
	noHWVEnv(t)
	prof := profile.OpenInMemory()
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), section: "hwvideo"}
	html := string(renderHWVideoSettings(c))
	if !strings.Contains(html, `value="sites" checked`) || strings.Contains(html, "youtube.com") ||
		!strings.Contains(html, "19 built-in sites, 0 you allowed, 0 you blocked.") || !strings.Contains(html, `href="about:settings?page=hwvideo"`) {
		t.Fatalf("default section: %s", html)
	}
	html = string(renderHWVideoSitesPage(c))
	if !strings.Contains(html, "youtube.com") || !strings.Contains(html, "meet.google.com") || strings.Contains(html, "Restore the built-in list") {
		t.Fatalf("default sub-page: %s", html)
	}
	q := func(kv ...string) map[string][]string {
		m := map[string][]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = []string{kv[i+1]}
		}
		return m
	}
	hwvSettingsAction(c, q("op", "mode", "mode", "all"))
	if HWVideoModeOf(prof.Prefs()) != HWVideoAll {
		t.Fatal("mode not saved")
	}
	hwvSettingsAction(c, q("op", "mode", "mode", "bogus"))
	if HWVideoModeOf(prof.Prefs()) != HWVideoAll {
		t.Fatal("bogus mode applied")
	}
	hwvSettingsAction(c, q("op", "builtin", "host", "tiktok.com")) // unticked: no v
	if b := HWVideoBuiltins(prof.Prefs()); b[slices.IndexFunc(b, func(x HWVideoBuiltinState) bool { return x.Host == "tiktok.com" })].Active {
		t.Fatal("built-in site not removed")
	}
	if html = string(renderHWVideoSitesPage(c)); !strings.Contains(html, "Restore the built-in list") {
		t.Fatal("no restore button")
	}
	hwvSettingsAction(c, q("op", "restore"))
	if b := HWVideoBuiltins(prof.Prefs()); !b[slices.IndexFunc(b, func(x HWVideoBuiltinState) bool { return x.Host == "tiktok.com" })].Active {
		t.Fatal("restore not applied")
	}
	hwvSettingsAction(c, q("op", "add", "site", "https://www.Example.com/watch"))
	if HWVideoPermission(prof.Prefs(), "example.com") != profile.ToggleAllow {
		t.Fatal("added site not allowed")
	}
	if msg := hwvSettingsAction(c, q("op", "add", "site", "javascript:alert(1)")); msg != "Invalid site." {
		t.Fatalf("bad site: %q", msg)
	}
	hwvSettingsAction(c, q("op", "site", "site", "example.com", "v", "block"))
	if HWVideoPermission(prof.Prefs(), "example.com") != profile.ToggleBlock {
		t.Fatal("site change not saved")
	}
	hwvSettingsAction(c, q("op", "site", "site", "example.com", "do2", "reset"))
	if HWVideoPermission(prof.Prefs(), "example.com") != profile.ToggleDefault {
		t.Fatal("reset not applied")
	}
	hwvEnv = func() string { return "off" }
	if html = string(renderHWVideoSettings(c)); !strings.Contains(html, "BROWSER_HWCODEC=off") {
		t.Fatal("no env note")
	}
}

// fakeRegistry is a codec registry with hardware H.264 (decode and
// encode) next to the Go codecs.
func fakeRegistry(t *testing.T) {
	old := hwvRegistryCodecs
	hwvRegistryCodecs = func(kind mstream.Kind, send bool) []string {
		if kind != mstream.Video {
			return []string{media.CodecOpus}
		}
		if send {
			return []string{media.CodecVP8, media.CodecH264}
		}
		return []string{media.CodecVP8, media.CodecH264, media.CodecVP9, media.CodecAV1}
	}
	t.Cleanup(func() { hwvRegistryCodecs = old })
}

func hasH264(c pc.RTPCapabilities) (listed, mode1 bool) {
	for _, x := range c.Codecs {
		if x.MimeType == "video/H264" {
			listed = true
			mode1 = mode1 || strings.Contains(x.SDPFmtpLine, "packetization-mode=1")
		}
	}
	return
}

// The site that counts is the frame's own: an embedded player of an
// allowed site is allowed on any page, a page's own video is the page's.
// WebRTC capabilities follow per frame (Zoom's web client needs
// H264 packetization-mode=1 in getCapabilities on zoom.us frames).
func TestHWVideoPerFrame(t *testing.T) {
	noHWVEnv(t)
	fakeRegistry(t)
	pages := map[string]string{"/f": `<!doctype html><p>frame`}
	s := newServer(t, pages)
	cross := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	testBuiltins(t, "localhost") // stands for youtube.com / zoom.us
	pages["/top"] = `<!doctype html><iframe src="` + s.URL + `/f"></iframe><iframe src="` + cross + `/f"></iframe>` +
		`<iframe srcdoc="<p>inline"></iframe>`
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof))
	tp.load(s.URL + "/top")
	tp.waitFor("frames", func(d *Doc) bool { return len(d.ds.childFrames()) == 3 })
	type answer struct {
		allowed     bool
		h264, mode1 bool // receiver getCapabilities
		sendH264    bool
	}
	ask := func() (top answer, frames map[string]answer) {
		frames = map[string]answer{}
		get := func(ds *docState) answer {
			probe, noPlat := ds.hwvRTCProbe()
			env := &pc.Env{Codecs: probe, NoPlatformVideo: noPlat}
			a := answer{allowed: webHost{&host{ds}}.HardwareVideoAllowed()}
			a.h264, a.mode1 = hasH264(env.Capabilities(mstream.Video, false))
			a.sendH264, _ = hasH264(env.Capabilities(mstream.Video, true))
			if noPlat() == a.allowed {
				t.Errorf("NoPlatformVideo %v for allowed %v", noPlat(), a.allowed)
			}
			return a
		}
		tp.do(func(d *Doc) {
			top = get(d.ds)
			for _, f := range d.ds.childFrames() {
				key := f.hwvHost()
				if f.url != nil && f.url.Scheme == "about" {
					key = "srcdoc"
				}
				frames[key] = get(f)
			}
		})
		return
	}
	top, fr := ask()
	if top.allowed || top.h264 || top.sendH264 || fr["127.0.0.1"].allowed || fr["srcdoc"].allowed {
		t.Fatalf("page's own documents allowed: top %+v frames %+v", top, fr)
	}
	if a := fr["localhost"]; !a.allowed || !a.h264 || !a.mode1 || !a.sendH264 {
		t.Fatalf("embedded built-in site: %+v", a)
	}
	if !tp.UsesHWVideo() {
		t.Fatal("UsesHWVideo false after an ask")
	}
	// allowing the page's site covers its frames (and srcdoc), not others
	_ = SetHWVideoPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleAllow)
	top, fr = ask()
	if !top.allowed || !top.h264 || !fr["127.0.0.1"].allowed || !fr["srcdoc"].allowed || !fr["localhost"].allowed {
		t.Fatalf("after allow: top %+v frames %+v", top, fr)
	}
	// removing the built-in entry: the embedded site falls back to Go
	_ = SetHWVideoBuiltin(prof.Prefs(), "localhost", false)
	if _, fr = ask(); fr["localhost"].allowed || fr["localhost"].h264 {
		t.Fatalf("removed built-in still allowed: %+v", fr["localhost"])
	}
	_ = SetHWVideoMode(prof.Prefs(), HWVideoOff)
	if top, fr = ask(); top.allowed || fr["localhost"].allowed {
		t.Fatal("Off: allowed")
	}
	hwvEnv = func() string { return "hardware" }
	if top, fr = ask(); !top.allowed || !fr["localhost"].allowed || !top.h264 {
		t.Fatal("BROWSER_HWCODEC=hardware: still limited")
	}
}

// hwvBackend registers a fake hardware H.264 codec in the hw registry for
// the test (WebCodecs asks it); removed again at the end.
func hwvBackend(t *testing.T) *hwtest.Backend {
	b := &hwtest.Backend{ID: "hwvtest", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)}
	hw.Replace(b)
	t.Cleanup(func() { hw.Replace(&hwtest.Backend{ID: "hwvtest"}) })
	return b
}

// Page-visible answers per site: WebCodecs and MediaRecorder do not offer
// H.264 to a site without permission, canPlayType keeps a fixed answer,
// MediaSource stops steering away from VP9.
func TestHWVideoPageAnswers(t *testing.T) {
	noHWVEnv(t)
	hwvBackend(t)
	stubPlatformH264(t, &stubStats{}) // canPlayType: the build has a platform H.264 decoder
	pages := map[string]string{}
	s := newServer(t, pages)
	cross := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	testBuiltins(t, "localhost")
	pages["/w"] = `<!doctype html><script>(async () => {
  const h = location.hostname;
  try {
    const d = await VideoDecoder.isConfigSupported({codec: 'avc1.42E01E', codedWidth: 640, codedHeight: 480});
    const e = await VideoEncoder.isConfigSupported({codec: 'avc1.42E01E', width: 640, height: 480});
    console.log(h + ' wc ' + d.supported + ' ' + e.supported);
  } catch (x) { console.log(h + ' wc error ' + x); }
  console.log(h + ' cpt ' + document.createElement('video').canPlayType('video/mp4; codecs="avc1.640028"'));
  console.log(h + ' rec ' + MediaRecorder.isTypeSupported('video/mp4; codecs="avc1"') + ' ' + MediaRecorder.isTypeSupported('video/webm; codecs="vp8"'));
})()</script>`
	prof := profile.OpenInMemory()
	for _, c := range []struct {
		url, host string
		allowed   bool
	}{{s.URL + "/w", "127.0.0.1", false}, {cross + "/w", "localhost", true}} {
		tp := newWebPage(t, withProfile(prof))
		tp.load(c.url)
		tp.waitFor("answers", func(*Doc) bool {
			return len(tp.logs.get("log "+c.host+" rec")) > 0 && len(tp.logs.get("log "+c.host+" wc")) > 0
		})
		wc := tp.logs.get("log " + c.host + " wc ")[0]
		cpt := tp.logs.get("log " + c.host + " cpt ")[0]
		if c.allowed && wc != "true true" || !c.allowed && wc != "false false" {
			t.Errorf("%s: WebCodecs H.264 decoder/encoder %q", c.host, wc)
		}
		if cpt != "probably" {
			t.Errorf("%s: canPlayType(avc1 High) = %q (same answer on every site)", c.host, cpt)
		}
		if rec := tp.logs.get("log " + c.host + " rec ")[0]; !c.allowed && !strings.HasPrefix(rec, "false") || !strings.HasSuffix(rec, "true") {
			t.Errorf("%s: MediaRecorder %q", c.host, rec)
		}
	}
}

// stubH264 stands in for the platform H.264 decoder: it records the
// NoPlatform option of each decoder and refuses to decode under it, like
// the hw wrapper.
type stubH264 struct {
	noPlat bool
	st     *stubStats
}

type stubStats struct{ plat, noPlat atomic.Int32 }

func (d *stubH264) SetOptions(o video.Options)       { d.noPlat = o.NoPlatform }
func (d *stubH264) Configure([]byte, int, int) error { return nil }
func (d *stubH264) Flush() []*video.Frame            { return nil }
func (d *stubH264) Close()                           {}
func (d *stubH264) Decode(media.Sample) ([]*video.Frame, error) {
	if d.noPlat {
		d.st.noPlat.Add(1)
		return nil, video.ErrPlatformNotAllowed
	}
	d.st.plat.Add(1)
	return nil, nil
}

// stubPlatformH264 registers stubH264 as the H.264 decoder for the test.
func stubPlatformH264(t *testing.T, st *stubStats) {
	old := video.FactoryOf(media.CodecH264)
	video.Register(media.CodecH264, func() video.Decoder { return &stubH264{st: st} })
	t.Cleanup(func() { video.Register(media.CodecH264, old) })
}

// A media element on a site without permission gets no platform decoder;
// the prompt appears once per site when the user started playback, and
// Allow reloads the tab, which then plays on the platform decoder.
func TestHWVideoMediaElementPrompt(t *testing.T) {
	noHWVEnv(t)
	clip, err := os.ReadFile("../media/container/mp4/testdata/h264_sar_color.mp4")
	if err != nil {
		t.Skip(err)
	}
	st := &stubStats{}
	stubPlatformH264(t, st)
	pages := map[string]string{
		"/muted": `<!doctype html><video id=v src="/clip.mp4" muted autoplay></video>`,
		"/play":  `<!doctype html><video id=v src="/clip.mp4" onerror="console.log('video error ' + this.error.code)"></video><button id=b style="width:100px;height:40px" onclick="document.getElementById('v').play().catch(()=>{})">play</button>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clip.mp4" {
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "clip.mp4", time.Time{}, strings.NewReader(string(clip)))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(pages[r.URL.Path]))
	}))
	t.Cleanup(srv.Close)
	cross := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	testBuiltins(t, "localhost")
	var mu sync.Mutex
	var prompts []HWVideoPrompt
	var reloads atomic.Int32
	oldReload := hwvReload
	hwvReload = func(p *Page) { reloads.Add(1) }
	t.Cleanup(func() { hwvReload = oldReload })
	prof := profile.OpenInMemory()
	onPrompt := func(c *Config) {
		c.OnHWVideoPrompt = func(h HWVideoPrompt) { mu.Lock(); prompts = append(prompts, h); mu.Unlock() }
	}
	nPrompts := func() int { mu.Lock(); defer mu.Unlock(); return len(prompts) }

	// muted autoplay on a site without permission: Go only, no prompt
	tp := newWebPage(t, withProfile(prof), onPrompt)
	tp.load(srv.URL + "/muted")
	tp.waitFor("refused decode", func(*Doc) bool { return st.noPlat.Load() > 0 })
	tp.waitFor("blocked noted", func(d *Doc) bool { return len(tp.hwv.blocked) > 0 })
	if st.plat.Load() != 0 {
		t.Fatal("platform decoder used on a site without permission")
	}
	time.Sleep(50 * time.Millisecond)
	if nPrompts() != 0 {
		t.Fatalf("muted autoplay prompted: %v", prompts)
	}

	// an allowed (built-in) site uses the platform decoder
	tb := newWebPage(t, withProfile(prof), onPrompt)
	tb.load(cross + "/muted")
	tb.waitFor("platform decode", func(*Doc) bool { return st.plat.Load() > 0 })

	// the user starts playback: one prompt for the site
	tp.load(srv.URL + "/play")
	tp.click("b")
	tp.waitFor("prompt", func(*Doc) bool { return nPrompts() == 1 })
	mu.Lock()
	p := prompts[0]
	mu.Unlock()
	if p.Site != "127.0.0.1" || p.TopSite != "127.0.0.1" || p.Codec != media.CodecH264 {
		t.Fatalf("prompt %+v", p)
	}
	tp.waitFor("error event", func(*Doc) bool { return len(tp.logs.get("log video error 4")) > 0 })
	// once per site per session
	tp.load(srv.URL + "/play")
	tp.click("b")
	time.Sleep(100 * time.Millisecond)
	if nPrompts() != 1 {
		t.Fatalf("prompted again: %v", prompts)
	}
	// Allow: the tab whose video was refused reloads; then it plays on
	// the platform decoder
	before := st.plat.Load()
	if err := SetHWVideoPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	tp.waitFor("reload", func(*Doc) bool { return reloads.Load() >= 1 })
	tp.load(srv.URL + "/play")
	tp.click("b")
	tp.waitFor("platform decode after allow", func(*Doc) bool { return st.plat.Load() > before })

	// a stored block never prompts
	noHWVEnv(t)
	_ = SetHWVideoPermission(prof.PermissionPrefs(), "127.0.0.1", profile.ToggleBlock)
	tp.load(srv.URL + "/play")
	tp.click("b")
	time.Sleep(100 * time.Millisecond)
	if nPrompts() != 1 {
		t.Fatal("blocked site prompted")
	}
}
