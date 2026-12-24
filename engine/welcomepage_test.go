package engine

import (
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/contentblock"
	"browser/doh"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// welcomeGUIProfile is an in-memory profile with the GUI's defaults
// (JavaScript allowed while unset, since 2026-12-23: cmd/browser
// openProfile).
func welcomeGUIProfile() *profile.Profile {
	return profile.OpenInMemory()
}

func welcomeCurrent(tp *testPage) string {
	cur := ""
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("button") && n.GetAttr("name") == "posture" && n.GetAttr("aria-pressed") == "true" {
				cur = n.GetAttr("value")
			}
			return true
		})
	})
	return cur
}

func welcomeButton(tp *testPage, id string) *dom.Node {
	var b *dom.Node
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if b == nil && n.IsHTMLElement("button") && n.GetAttr("name") == "posture" && n.GetAttr("value") == id {
				b = n
			}
			return b == nil
		})
	})
	return b
}

// about:welcome: the three postures, applied through the internal page
// channel with a user gesture; the current one is marked.
func TestWelcomePagePostures(t *testing.T) {
	prof := welcomeGUIProfile()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	var title, text string
	tp.do(func(d *Doc) { title, text = d.Document().Title(), d.Document().Body().TextContent() })
	if title != "Welcome" {
		t.Fatalf("title %q", title)
	}
	for _, s := range []string{"Strict", "Balanced", "Chrome-like", "Like a default Chrome", "JavaScript button and pin", "Shield: content blocker", "Theme", "AI assistant", "Off until you add a model provider", "Import bookmarks", "Privacy settings now"} {
		if !strings.Contains(text, s) {
			t.Errorf("page lacks %q", s)
		}
	}
	// a new profile is on the defaults: blocker on, partitioned
	// third-party cookies, which is Balanced
	if cur := welcomeCurrent(tp); cur != PostureBalanced {
		t.Fatalf("current posture %q on a new profile", cur)
	}
	if !strings.Contains(text, "HTTPS-Only") || !strings.Contains(text, "Secure DNS") || !strings.Contains(text, "Cloudflare") ||
		!strings.Contains(text, "Use network DNS for 5 minutes") || !strings.Contains(text, ".corp") || !strings.Contains(text, "downloaded from their publishers") {
		t.Errorf("no description of Strict's settings")
	}
	if strings.Contains(text, "JavaScript off") || strings.Contains(text, "JavaScript is off") {
		t.Errorf("the page still says JavaScript is off by default")
	}

	posture := formWith("op", "posture")
	ipAct(tp, posture, nil, "posture=chromelike")
	p := prof.Prefs().Get()
	if !p.JavaScript || p.JavaScriptSet || p.ContentBlocking {
		t.Fatalf("chrome-like: %+v", p)
	}
	def := profile.DefaultPrefs()
	if p.ThirdPartyCookies != profile.CookiesAllow || p.GPC || p.HTTPSOnly != def.HTTPSOnly || !threatListsOn(p) {
		t.Errorf("chrome-like: cookies %q GPC %v HTTPS-Only %v threat lists %v", p.ThirdPartyCookies, p.GPC, p.HTTPSOnly, threatListsOn(p))
	}
	if cur := welcomeCurrent(tp); cur != PostureChromeLike {
		t.Errorf("after chrome-like the page marks %q", cur)
	}
	if s := toastText(tp); !strings.Contains(s, "Chrome-like is on") {
		t.Errorf("toast %q", s)
	}

	ipAct(tp, posture, nil, "posture=strict")
	p = prof.Prefs().Get()
	if !p.JavaScript || p.JavaScriptSet {
		t.Errorf("strict changed JavaScript: %v set %v", p.JavaScript, p.JavaScriptSet)
	}
	if !p.ContentBlocking || p.ThirdPartyCookies != profile.CookiesBlock || !p.GPC || !p.HTTPSOnly {
		t.Errorf("strict privacy: %+v", p)
	}
	if cur := welcomeCurrent(tp); cur != PostureStrict {
		t.Errorf("after strict the page marks %q", cur)
	}
	// part of Strict: custom, described against Strict
	prof.Prefs().Update(func(p *profile.Prefs) { p.HTTPSOnly = false })
	tp.load("about:welcome")
	tp.do(func(d *Doc) { text = d.Document().Body().TextContent() })
	if cur := welcomeCurrent(tp); cur != "" || !strings.Contains(text, "close to Strict, which also turns on HTTPS-Only mode") {
		t.Errorf("partial Strict: current %q", cur)
	}
	// unknown values change nothing
	if err := ApplyPosture(prof.Prefs(), "lax"); err == nil {
		t.Errorf("unknown posture applied")
	}
	if n := sessLen(tp); n > 2 {
		t.Errorf("actions made history entries: %d", n)
	}
}

// No posture touches JavaScript (owner decision 2026-12-23): a global
// tier the user chose stays, and so does the unset default; with the
// content blocker off the settings are custom.
func TestWelcomePostureKeepsJavaScript(t *testing.T) {
	for _, tier := range []profile.JSTier{profile.JSBlocked, profile.JSFirstParty, profile.JSAllowed} {
		ps := profile.OpenInMemory().Prefs()
		if err := ps.SetJSTier(tier); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{PostureStrict, PostureBalanced, PostureChromeLike} {
			if err := ApplyPosture(ps, name); err != nil {
				t.Fatal(err)
			}
			if p := ps.Get(); p.JSTier() != tier || !p.JavaScriptSet {
				t.Errorf("%s changed the chosen tier %v to %v (set %v)", name, tier, p.JSTier(), p.JavaScriptSet)
			}
		}
	}
	ps := profile.OpenInMemory().Prefs()
	ApplyPosture(ps, PostureStrict)
	if p := ps.Get(); p.JavaScriptSet || p.JSTier() != profile.JSAllowed {
		t.Errorf("strict on an unset default: tier %v set %v", p.JSTier(), p.JavaScriptSet)
	}
	ps.Update(func(p *profile.Prefs) { p.ContentBlocking = false })
	if got := CurrentPosture(ps); got != "" {
		t.Fatalf("blocker off reads as %q", got)
	}
}

// Balanced: the default privacy settings; the privacy summary shows the
// JavaScript default.
func TestWelcomeBalanced(t *testing.T) {
	prof := welcomeGUIProfile()
	ApplyPosture(prof.Prefs(), PostureStrict)
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	if b := welcomeButton(tp, PostureBalanced); b == nil || b.HasAttribute("disabled") {
		t.Fatalf("Balanced not offered")
	}
	ipAct(tp, formWith("op", "posture"), nil, "posture=balanced")
	if cur := welcomeCurrent(tp); cur != PostureBalanced {
		t.Fatalf("current %q", cur)
	}
	p := prof.Prefs().Get()
	if def := profile.DefaultPrefs(); p.ThirdPartyCookies != def.ThirdPartyCookies || p.GPC != def.GPC || p.HTTPSOnly != def.HTTPSOnly || !p.ContentBlocking {
		t.Errorf("balanced privacy: %+v", p)
	}
	var text string
	tp.do(func(d *Doc) { text = d.Document().Body().TextContent() })
	if !strings.Contains(text, "On (block it per site with the JavaScript button)") {
		t.Errorf("privacy summary does not show JavaScript on")
	}
	prof.Prefs().SetJSTier(profile.JSFirstParty)
	tp.load("about:welcome")
	tp.do(func(d *Doc) { text = d.Document().Body().TextContent() })
	if !strings.Contains(text, "First-party scripts only") {
		t.Errorf("privacy summary does not show the tier")
	}
}

// A page load never acts: the action parameters in a URL, or a
// submission without a user gesture, change nothing.
func TestWelcomeNoActionWithoutGesture(t *testing.T) {
	prof := welcomeGUIProfile()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome?op=posture&posture=chromelike")
	if prof.Prefs().Get().ThirdPartyCookies == profile.CookiesAllow {
		t.Fatalf("a URL applied a posture")
	}
	tp.do(func(d *Doc) {
		form := findForm(d, formWith("op", "posture"))
		var btn *dom.Node
		for _, el := range form.FormElements() {
			if el.GetAttr("value") == PostureChromeLike {
				btn = el
			}
		}
		pastInputDelay(d)
		d.ds.submitForm(form, btn, false) // no activation
	})
	tp.idle()
	if prof.Prefs().Get().ThirdPartyCookies == profile.CookiesAllow {
		t.Fatalf("a submission without a user gesture applied a posture")
	}
}

// The page is keyboard operable: Tab reaches the posture buttons, Enter
// applies one.
func TestWelcomeKeyboard(t *testing.T) {
	prof := welcomeGUIProfile()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	tp.do(pastInputDelay)
	found := false
	for i := 0; i < 20 && !found; i++ {
		tp.key("Tab", 0)
		tp.do(func(d *Doc) {
			f := d.Document().Focused()
			found = f != nil && f.GetAttr("value") == PostureChromeLike
		})
	}
	if !found {
		t.Fatal("Tab never reached the Chrome-like button")
	}
	tp.do(pastInputDelay)
	tp.key("Enter", 0)
	tp.waitFor("chrome-like applied", func(d *Doc) bool { return prof.Prefs().Get().ThirdPartyCookies == profile.CookiesAllow })
}

// The page is self-contained (no request can leave it), labelled for
// screen readers and themed light and dark.
func TestWelcomeMarkupAndTheme(t *testing.T) {
	prof := welcomeGUIProfile()
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Width, c.Height = 1100, 1500 })
	var src string
	tp.do(func(d *Doc) { src = d.ds.p.welcomePage(url.Values{}, &ipCtx{}) })
	for _, bad := range []string{"src=", "url(", "http:", "https:", "<script", "@import", "<link", "<img", "<iframe"} {
		if strings.Contains(src, bad) {
			t.Errorf("page markup contains %q", bad)
		}
	}
	tp.load("about:welcome")
	tp.do(func(d *Doc) {
		doc := d.Document()
		if doc.GetElementsByTagName("main") == nil {
			t.Errorf("no main landmark")
		}
		doc.Walk(func(n *dom.Node) bool {
			if n.Type != dom.ElementNode {
				return true
			}
			switch {
			case n.LocalName == "svg" && n.GetAttr("aria-hidden") != "true":
				t.Errorf("decorative icon without aria-hidden")
			case n.IsHTMLElement("button") && n.GetAttr("aria-label") == "" && strings.TrimSpace(n.TextContent()) == "":
				t.Errorf("unlabelled button")
			case n.IsHTMLElement("section") && n.GetAttr("aria-labelledby") == "":
				t.Errorf("unlabelled section")
			}
			return true
		})
	})
	shot := func(name string) {
		dir := os.Getenv("WELCOME_SHOT_DIR")
		if dir == "" {
			return
		}
		img, err := tp.Snapshot(true)
		if err != nil {
			t.Log(err)
			return
		}
		if f, err := os.Create(filepath.Join(dir, name)); err == nil {
			png.Encode(f, img)
			f.Close()
		}
	}
	if c := tp.pixel(5, 5); c != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("light background %v", c)
	}
	shot("welcome-light.png")
	tp.SetPrefersDark(true)
	tp.idle()
	tp.waitPixel("dark background", 5, 5, color.RGBA{0x20, 0x21, 0x24, 255})
	shot("welcome-dark.png")
}

// Web content cannot open the welcome page; the welcome page links to
// the new tab page.
func TestWelcomeNotReachableFromWeb(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<title>web</title><body>web`})
	tp := newWebPage(t, withProfile(profile.OpenInMemory()))
	tp.load(s.URL + "/p")
	tp.Eval(`location.href = "about:welcome"`)
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	if u := tp.url(); u != s.URL+"/p" {
		t.Fatalf("web page navigated to %q", u)
	}
	from, _ := url.Parse("about:welcome")
	to, _ := url.Parse("about:newtab")
	if err := navigationAllowed(from, to, true); err != nil {
		t.Fatalf("about:welcome cannot link to about:newtab: %v", err)
	}
	web, _ := url.Parse("https://example.com/")
	if navigationAllowed(web, to, true) == nil || navigationAllowed(web, from, true) == nil {
		t.Fatalf("web content may open about:welcome or about:newtab")
	}
}

// The first-run marker: due once per on-disk profile, remembered across
// runs; never for in-memory or private profiles.
func TestFirstRunMarker(t *testing.T) {
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !FirstRunWelcomeDue(prof) || !FirstRunTextHintDue(prof) {
		t.Fatal("a new profile is not due")
	}
	if err := MarkFirstRunWelcome(prof); err != nil {
		t.Fatal(err)
	}
	if FirstRunWelcomeDue(prof) || !FirstRunTextHintDue(prof) {
		t.Fatal("marking the welcome page")
	}
	prof.Close()
	prof, err = profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	if FirstRunWelcomeDue(prof) {
		t.Fatal("the welcome page is due again after a restart")
	}
	MarkFirstRunTextHint(prof)
	if FirstRunTextHintDue(prof) {
		t.Fatal("text hint still due")
	}
	// a corrupt section reads as never shown, and is repaired by marking
	prof.Prefs().SetExtra(firstRunKey, []byte(`[1,2]`))
	if !FirstRunWelcomeDue(prof) {
		t.Fatal("corrupt section")
	}
	for _, p := range []*profile.Profile{nil, profile.OpenInMemory(), profile.OpenPrivate(profile.DefaultPrefs(), nil)} {
		if FirstRunWelcomeDue(p) || FirstRunTextHintDue(p) || MarkFirstRunWelcome(p) != nil {
			t.Errorf("in-memory/private profile qualifies")
		}
	}
}

// postureView is what a posture sets, read back from the store.
type postureView struct {
	Tier          profile.JSTier
	JSSet         bool
	Blocker       bool
	Cookies       string
	GPC, HTTPS    bool
	DoHMode       string
	DoHProvider   string
	Threats       []string // threat lists on
	AdLists       []string // other lists on
	ClearOnExit   bool
	Theme, Search string
}

func viewPosture(ps *profile.PrefStore) postureView {
	p := ps.Get()
	dp := doh.ParsePrefs(ps.Extra(doh.PrefsKey))
	v := postureView{Tier: p.JSTier(), JSSet: p.JavaScriptSet, Blocker: p.ContentBlocking, Cookies: p.ThirdPartyCookies,
		GPC: p.GPC, HTTPS: p.HTTPSOnly, DoHMode: dp.Mode, DoHProvider: dp.Provider, ClearOnExit: p.ClearOnExit,
		Theme: p.Theme, Search: p.SearchEngine}
	lists := p.BlockLists
	if len(lists) == 0 {
		lists = contentblock.WithThreatLists(nil, nil) // the default ad lists
	}
	for _, id := range lists {
		if contentblock.IsThreatList(id) {
			v.Threats = append(v.Threats, id)
		} else {
			v.AdLists = append(v.AdLists, id)
		}
	}
	return v
}

// Each posture sets exactly its settings (owner decisions 2026-12-23):
// Strict adds blocked third-party cookies, GPC, HTTPS-Only, "secure DNS
// only" (Cloudflare) and the recommended threat lists; Balanced uses the
// default privacy settings with secure DNS off; Chrome-like turns the
// blocker off, allows third-party cookies and sends no GPC, with
// Balanced's HTTPS-Only and secure DNS. All three turn the recommended
// threat lists on (owner decision 2026-12-24); Strict and Balanced also
// add uBlock filters and Quick fixes to the ad lists (owner decision
// 2026-12-24), which Chrome-like leaves as they are. JavaScript and
// unrelated settings (other ad lists, clear on exit, theme, search
// engine) are never touched, from any starting posture.
func TestPosturesSetExactly(t *testing.T) {
	def := profile.DefaultPrefs()
	adDefault := viewPosture(profile.OpenInMemory().Prefs()).AdLists
	want := map[string]postureView{
		PostureStrict: {Tier: profile.JSAllowed, JSSet: false, Blocker: true, Cookies: profile.CookiesBlock, GPC: true, HTTPS: true,
			DoHMode: doh.ModeStrict, DoHProvider: "cloudflare", Threats: contentblock.RecommendedThreatLists()},
		PostureBalanced: {Tier: profile.JSAllowed, JSSet: false, Blocker: true, Cookies: def.ThirdPartyCookies, GPC: def.GPC, HTTPS: def.HTTPSOnly,
			DoHMode: doh.ModeOff, DoHProvider: "cloudflare", Threats: contentblock.RecommendedThreatLists()},
		PostureChromeLike: {Tier: profile.JSAllowed, JSSet: false, Blocker: false, Cookies: profile.CookiesAllow, GPC: false, HTTPS: def.HTTPSOnly,
			DoHMode: doh.ModeOff, DoHProvider: "cloudflare", Threats: contentblock.RecommendedThreatLists()},
	}
	if len(want[PostureStrict].Threats) == 0 {
		t.Fatal("no recommended threat lists")
	}
	for _, from := range []string{"", PostureStrict, PostureBalanced, PostureChromeLike} {
		for _, to := range []string{PostureStrict, PostureBalanced, PostureChromeLike} {
			ps := welcomeGUIProfile().Prefs()
			ps.Update(func(p *profile.Prefs) {
				p.ClearOnExit, p.Theme, p.SearchEngine, p.ContentBlocking = true, profile.ThemeDark, "google", false
			})
			if from != "" {
				if err := ApplyPosture(ps, from); err != nil {
					t.Fatal(err)
				}
			}
			if err := ApplyPosture(ps, to); err != nil {
				t.Fatal(err)
			}
			got := viewPosture(ps)
			w := want[to]
			w.AdLists, w.ClearOnExit, w.Theme, w.Search = adDefault, true, profile.ThemeDark, "google"
			if to != PostureChromeLike || from == PostureStrict || from == PostureBalanced {
				w.AdLists = append(slices.Clip(adDefault), contentblock.StartingPointLists()...)
			}
			if !reflect.DeepEqual(got, w) {
				t.Errorf("%q then %q:\n got  %+v\n want %+v", from, to, got, w)
			}
			if c := CurrentPosture(ps); c != to {
				t.Errorf("%q then %q reads as %q", from, to, c)
			}
		}
	}
}

// Strict keeps a secure DNS setup the user already has (another
// provider), in "secure DNS only" mode; Balanced and Chrome-like turn it off but keep the
// provider for the settings page.
func TestPostureKeepsSecureDNSSetup(t *testing.T) {
	ps := welcomeGUIProfile().Prefs()
	ps.SetExtra(doh.PrefsKey, doh.Prefs{Mode: doh.ModeFallback, Provider: "quad9"}.Marshal())
	if err := ApplyPosture(ps, PostureStrict); err != nil {
		t.Fatal(err)
	}
	if dp := doh.ParsePrefs(ps.Extra(doh.PrefsKey)); dp.Mode != doh.ModeStrict || dp.Provider != "quad9" {
		t.Fatalf("strict secure DNS on a configured profile: %+v", dp)
	}
	if err := ApplyPosture(ps, PostureChromeLike); err != nil {
		t.Fatal(err)
	}
	if dp := doh.ParsePrefs(ps.Extra(doh.PrefsKey)); dp.Mode != doh.ModeOff || dp.Provider != "quad9" {
		t.Fatalf("chrome-like secure DNS: %+v", dp)
	}
	// with nothing configured, Balanced and Chrome-like write no section
	ps2 := welcomeGUIProfile().Prefs()
	ApplyPosture(ps2, PostureBalanced)
	if raw := ps2.Extra(doh.PrefsKey); len(raw) != 0 {
		t.Fatalf("balanced wrote a secure DNS section: %s", raw)
	}
}

// The GUI's first run applies Strict to a new profile (selected on the
// page; kept if the user closes it), never to a profile that was used
// before; both are marked as shown.
func TestFirstRunBeginStrict(t *testing.T) {
	prof, err := profile.Open(profile.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	if err := FirstRunBegin(prof); err != nil {
		t.Fatal(err)
	}
	if FirstRunWelcomeDue(prof) {
		t.Fatal("not marked")
	}
	if c := CurrentPosture(prof.Prefs()); c != PostureStrict {
		t.Fatalf("new profile after first run: %q", c)
	}
	if p := prof.Prefs().Get(); p.JavaScriptSet || !p.JavaScript {
		t.Fatalf("first run changed JavaScript: %v set %v", p.JavaScript, p.JavaScriptSet)
	}
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	if cur := welcomeCurrent(tp); cur != PostureStrict {
		t.Fatalf("page marks %q", cur)
	}

	used, err := profile.Open(profile.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer used.Close()
	used.History().Add("https://example.com/", "Example", time.Now())
	if err := FirstRunBegin(used); err != nil {
		t.Fatal(err)
	}
	if p := used.Prefs().Get(); p.HTTPSOnly || p.ThirdPartyCookies == profile.CookiesBlock || FirstRunWelcomeDue(used) {
		t.Fatalf("a used profile was changed or not marked: %+v", p)
	}
	if raw := used.Prefs().Extra(doh.PrefsKey); len(raw) != 0 {
		t.Fatalf("a used profile got secure DNS: %s", raw)
	}
	// automation profiles never qualify
	mem := profile.OpenInMemory()
	FirstRunBegin(mem)
	if p := mem.Prefs().Get(); p.HTTPSOnly {
		t.Fatal("in-memory profile got Strict")
	}
}

// Chrome-like (owner decision 2026-12-24) behaves like a default Chrome:
// the content blocker lets ads through, third-party cookies are allowed,
// no Sec-GPC header and navigator.globalPrivacyControl is false; the
// threat lists stay on. Balanced, the control, blocks the ad and sends
// GPC.
func TestChromeLikePosture(t *testing.T) {
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.Path+" gpc="+r.Header.Get("Sec-GPC"))
		mu.Unlock()
		if r.URL.Path == "/ad.png" {
			w.Header().Set("Content-Type", "image/png")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>p</title><img src="/ad.png">`))
	}))
	defer srv.Close()
	run := func(posture string) (gpcJS string, got []string) {
		prof := profile.OpenInMemory()
		if err := ApplyPosture(prof.Prefs(), posture); err != nil {
			t.Fatal(err)
		}
		pol := contentblock.PolicyFromPrefs(prof.Prefs())
		svc := contentblock.New(contentblock.Options{Rules: "/ad.png^\n", Policy: &pol})
		l := netload.NewLoader()
		l.Blocker = svc
		mu.Lock()
		reqs = nil
		mu.Unlock()
		tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = l })
		tp.load(srv.URL + "/p")
		tp.Eval(`console.log("gpc=" + navigator.globalPrivacyControl)`)
		tp.waitFor("gpc log", func(*Doc) bool { return len(tp.logs.get("log gpc=")) > 0 })
		time.Sleep(100 * time.Millisecond)
		tp.idle()
		mu.Lock()
		defer mu.Unlock()
		return tp.logs.get("log gpc=")[0], append([]string(nil), reqs...)
	}
	js, got := run(PostureChromeLike)
	if js != "false" {
		t.Errorf("chrome-like: navigator.globalPrivacyControl = %s", js)
	}
	if !slices.Contains(got, "/p gpc=") || !slices.Contains(got, "/ad.png gpc=") {
		t.Errorf("chrome-like requests %q, want the ad loaded and no Sec-GPC", got)
	}
	js, got = run(PostureBalanced)
	if def := profile.DefaultPrefs(); def.GPC && (js != "true" || !slices.Contains(got, "/p gpc=1")) {
		t.Errorf("balanced: GPC %s, requests %q", js, got)
	}
	for _, r := range got {
		if strings.HasPrefix(r, "/ad.png") {
			t.Errorf("balanced loaded the ad: %q", got)
		}
	}
}

// The old Compatible posture is not stored anywhere: a profile set up with
// it (blocker on, third-party cookies allowed, GPC) keeps those settings
// across restarts and first runs, and the welcome page shows them as
// custom rather than as Chrome-like.
func TestOldCompatibleProfileKeepsSettings(t *testing.T) {
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	ApplyPosture(prof.Prefs(), PostureBalanced)
	prof.Prefs().Update(func(p *profile.Prefs) { // what Compatible set
		p.ThirdPartyCookies = profile.CookiesAllow
		p.BlockLists = contentblock.WithThreatLists(p.BlockLists, nil)
	})
	prof.History().Add("https://example.com/", "Example", time.Now())
	before := prof.Prefs().Get()
	prof.Close()
	prof, err = profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	FirstRunBegin(prof)
	after := prof.Prefs().Get()
	if !after.ContentBlocking || after.ThirdPartyCookies != profile.CookiesAllow || after.GPC != before.GPC || threatListsOn(after) != threatListsOn(before) {
		t.Fatalf("old Compatible settings changed: %+v", after)
	}
	if c := CurrentPosture(prof.Prefs()); c != "" {
		t.Fatalf("old Compatible reads as %q", c)
	}
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	var text string
	tp.do(func(d *Doc) { text = d.Document().Body().TextContent() })
	if !strings.Contains(text, "like Balanced, but with third-party cookies allowed") || welcomeCurrent(tp) != "" {
		t.Errorf("old Compatible profile not shown as custom")
	}
	if err := ApplyPosture(prof.Prefs(), "compatible"); err == nil {
		t.Error("the retired posture id still applies")
	}
}

// The threat lists are on in every posture but not part of detecting
// one: turned off in Settings, the profile still reads as its posture.
// The plain defaults (automation: headless, -dump, -mcp) keep them off.
func TestPostureThreatListsEverywhere(t *testing.T) {
	if threatListsOn(profile.OpenInMemory().Prefs().Get()) {
		t.Error("the plain defaults turn the threat lists on")
	}
	for _, name := range []string{PostureStrict, PostureBalanced, PostureChromeLike} {
		ps := profile.OpenInMemory().Prefs()
		if err := ApplyPosture(ps, name); err != nil {
			t.Fatal(err)
		}
		if !threatListsOn(ps.Get()) {
			t.Errorf("%s: threat lists off", name)
		}
		ps.Update(func(p *profile.Prefs) { p.BlockLists = contentblock.WithThreatLists(p.BlockLists, nil) })
		if c := CurrentPosture(ps); c != name {
			t.Errorf("%s without the threat lists reads as %q", name, c)
		}
	}
	prof := welcomeGUIProfile()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	var text string
	tp.do(func(d *Doc) { text = d.Document().Body().TextContent() })
	if !strings.Contains(text, "All starting points warn about phishing and malware sites") {
		t.Error("no shared threat-list line under the cards")
	}
	if strings.Count(text, "Phishing and malware lists on") != 0 {
		t.Error("a card still lists the threat lists as its own point")
	}
}

// TestWelcomeAssistIconMatchesToolbar: the toolbar tour's AI assistant
// icon uses the speech-bubble-with-fin glyph matching the toolbar
// button (ui/assistant_icon.go), not the retired four-point stars.
func TestWelcomeAssistIconMatchesToolbar(t *testing.T) {
	if strings.Contains(welcomeIconAssist, "M12 3l1.8 5.2") {
		t.Error("welcomeIconAssist still draws the old sparkle-stars icon instead of the toolbar's speech bubble with fin")
	}
	// must contain both bubble outline (stroke) and fin fill
	if !strings.Contains(welcomeIconAssist, `fill="none"`) || !strings.Contains(welcomeIconAssist, `fill="currentColor"`) {
		t.Errorf("welcomeIconAssist missing expected bubble/fin paths: %s", welcomeIconAssist)
	}
}
