package engine

import (
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

// JavaScript blocked by default (the GUI's profile default) with a tab
// override (Config.SiteJavaScript): noscript renders, scripts and their
// frames do not run, blocked scripts are counted, meta refresh works,
// and a cached document made under the other setting is not restored.

// jsOverride is a tab's temporary JavaScript choice for the tests.
type jsOverride struct {
	mu    sync.Mutex
	allow map[string]bool
}

func (o *jsOverride) set(site string, allow bool) {
	o.mu.Lock()
	if o.allow == nil {
		o.allow = map[string]bool{}
	}
	o.allow[site] = allow
	o.mu.Unlock()
}

func (o *jsOverride) fn(top *url.URL) (bool, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	v, ok := o.allow[profile.SiteKey(top)]
	return v, ok
}

// guiProfile is a profile whose unset JavaScript default blocks scripts:
// the GUI's default until 2026-12-23, kept for the tests of the blocked
// tier (the GUI now allows scripts unless the user chose otherwise).
func guiProfile() *profile.Profile {
	prof := profile.OpenInMemory()
	prof.Prefs().SetJavaScriptDefault(false)
	return prof
}

func TestJSBlockedByDefaultNoscript(t *testing.T) {
	s := newBFServer(t, map[string]string{
		"/p": `<!doctype html><title>static</title><body><noscript><p id=ns>Please enable JavaScript</p></noscript>
<script>document.title = "JS-RAN"</script><script src="/x.js"></script><script type="module">document.title = "MOD"</script>
<script type="application/ld+json">{}</script><iframe src="/f"></iframe></body>`,
		"/f":    `<!doctype html><body><script>parent.document.title = "FRAME-RAN"</script></body>`,
		"/x.js": `document.title = "EXT-RAN"`,
		"/r":    `<!doctype html><title>refresh</title><meta http-equiv=refresh content="0;url=/p">`,
	})
	var notified atomic.Int64
	ov := &jsOverride{}
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) {
		c.SiteJavaScript = ov.fn
		c.OnScriptsBlocked = func(n int) { notified.Store(int64(n)) }
	})
	tp.load(s.URL + "/r") // meta refresh works without scripts
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var u string
		tp.do(func(d *Doc) { u = d.URL() })
		if strings.HasSuffix(u, "/p") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	var title, text string
	tp.do(func(d *Doc) {
		title = d.Document().Title()
		text = d.AgentText(nil, 0)
	})
	if title != "static" {
		t.Fatalf("title = %q: a script ran (or the refresh did not happen)", title)
	}
	if !strings.Contains(text, "Please enable JavaScript") {
		t.Errorf("noscript content not rendered: %q", text)
	}
	blocked, n, known := tp.JavaScriptState()
	if !blocked || !known || n != 4 { // inline, external, module, frame's inline (not the JSON block)
		t.Errorf("JavaScriptState = %v, %d, %v; want blocked, 4 scripts", blocked, n, known)
	}
	if got := notified.Load(); got != 4 {
		t.Errorf("OnScriptsBlocked last = %d, want 4", got)
	}
	if s.hit("/x.js") != 0 {
		t.Errorf("blocked external script was fetched")
	}

	// a temporary allow for the site: scripts run after a reload
	u, _ := url.Parse(s.URL)
	ov.set(profile.SiteKey(u), true)
	tp.Reload()
	tp.idle()
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	tp.do(func(d *Doc) { title = d.Document().Title(); text = d.AgentText(nil, 0) })
	if title == "static" {
		t.Errorf("scripts did not run after the temporary allow")
	}
	if strings.Contains(text, "Please enable JavaScript") {
		t.Errorf("noscript rendered with scripts allowed: %q", text)
	}
	if blocked, n, known := tp.JavaScriptState(); blocked || n != 0 || !known {
		t.Errorf("after allow: JavaScriptState = %v, %d, %v", blocked, n, known)
	}
}

// Internal pages are unaffected and report no state.
func TestJSStateInternalPage(t *testing.T) {
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load("about:settings")
	if _, _, known := tp.JavaScriptState(); known {
		t.Errorf("internal page reports a JavaScript state")
	}
}

// A document cached while scripts were blocked is not restored after a
// temporary allow (and the other way round): Back loads it again.
func TestJSSettingBFCache(t *testing.T) {
	s := newBFServer(t, bfPages(`<script>document.title = "A-JS"</script>`))
	ov := &jsOverride{}
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) { c.SiteJavaScript = ov.fn })
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("bfcache entries = %d, want 1 (a script-less page is cacheable)", n)
	}
	// unchanged setting: restored from the cache
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 1 {
		t.Fatalf("/a fetched %d times before the setting changed, want 1", got)
	}
	tp.load(s.URL + "/b")
	u, _ := url.Parse(s.URL)
	ov.set(profile.SiteKey(u), true) // temporary allow
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 2 {
		t.Errorf("/a fetched %d times, want 2 (the JS-less cached copy must not be restored)", got)
	}
	var title string
	tp.do(func(d *Doc) { title = d.Document().Title() })
	if title != "A-JS" {
		t.Errorf("title = %q, want the script to have run", title)
	}
	// the profile's setting changing (a remembered block) evicts too
	tp.load(s.URL + "/b")
	ov.set(profile.SiteKey(u), false)
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 3 {
		t.Errorf("/a fetched %d times, want 3", got)
	}
}

// about:settings: the default choice, the remembered sites and Forget.
func TestJSSettingsSection(t *testing.T) {
	prof := guiProfile()
	ps := prof.Prefs()
	ps.SetSite("pinned.example", profile.SiteSettings{JavaScript: profile.ToggleAllow})
	ps.SetSite("other.example", profile.SiteSettings{Images: profile.ToggleBlock}) // not a JS choice
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"Blocked on all sites (allow per site)", "Allowed on all sites (default)", "First-party only on all sites", "Remembered JavaScript choices", "pinned.example"} {
		if !strings.Contains(txt, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	var checked string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if checked == "" && n.IsHTMLElement("option") && n.Parent != nil && n.Parent.GetAttr("name") == "js" && n.HasAttribute("selected") {
				checked = n.GetAttr("value")
			}
			return true
		})
	})
	if checked != "block" {
		t.Errorf("checked default = %q, want block", checked)
	}
	if strings.Contains(txt[strings.Index(txt, "Remembered"):], "other.example") && strings.Index(txt, "other.example") < strings.Index(txt, "Site settings") {
		t.Errorf("a site without a JS choice is listed as remembered")
	}
	ipAct(tp, allOf(section("privacy"), formWith("op", "jsforget")), nil, "op=jsforget")
	if ss, _ := ps.Site("pinned.example"); ss.JavaScript != profile.ToggleDefault {
		t.Errorf("Forget left %+v", ss)
	}
	if !strings.Contains(toastText(tp), "Forgot the JavaScript choice for pinned.example") {
		t.Errorf("toast %q", toastText(tp))
	}
	// choosing "Allowed on all sites" is a deliberate choice
	ipAct(tp, allOf(section("privacy"), formWith("gpc", "")), map[string]string{"js": "allow"}, "")
	if p := ps.Get(); !p.JavaScript || !p.JavaScriptSet {
		t.Errorf("allow by default not stored as a choice: %+v", p)
	}
}

// A profile without a JavaScript choice (the GUI's since 2026-12-23)
// runs scripts, and about:settings selects "Allowed on all sites
// (default)".
func TestJSAllowedByDefault(t *testing.T) {
	prof := profile.OpenInMemory()
	if p := prof.Prefs().Get(); !p.JavaScript || p.JavaScriptSet || p.JSTier() != profile.JSAllowed {
		t.Fatalf("new profile: %+v", p)
	}
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	var checked string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if checked == "" && n.IsHTMLElement("option") && n.Parent != nil && n.Parent.GetAttr("name") == "js" && n.HasAttribute("selected") {
				checked = n.GetAttr("value") + ":" + n.TextContent()
			}
			return true
		})
	})
	if checked != "allow:Allowed on all sites (default)" {
		t.Errorf("selected %q", checked)
	}
	s := newBFServer(t, map[string]string{"/p": `<title>static</title><script>document.title = "RAN"</script>`})
	web := newWebPage(t, withProfile(prof))
	web.load(s.URL + "/p")
	web.waitFor("script ran", func(d *Doc) bool { return d.Document().Title() == "RAN" })
}
