package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/contentblock"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// JavaScript trust tiers (sitesettings.go): with "first-party only" the
// page's own scripts run (inline, same-site, data:, blob:, same-site
// frames, srcdoc frames, workers, event handler attributes) and scripts
// from other sites do not (not even fetched), nor the scripts of
// third-party frames, nor same-site scripts that redirected elsewhere.

// tierServer serves pages at http://127.0.0.1:port (the first party) that
// reference http://localhost:port ({3P}, another site) and records the
// requested paths (with their host: "3p:/x.js" for localhost).
type tierServer struct {
	*httptest.Server
	tp    string // http://localhost:port
	mu    sync.Mutex
	hits  map[string]int
	pages map[string]string
}

func newTierServer(t *testing.T, pages map[string]string) *tierServer {
	s := &tierServer{hits: map[string]int{}, pages: pages}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if strings.HasPrefix(r.Host, "localhost") {
			key = "3p:" + key
		}
		s.mu.Lock()
		s.hits[key]++
		s.mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*") // so that only the tier refuses
		if strings.HasPrefix(r.URL.Path, "/redir") {
			http.Redirect(w, r, s.tp+"/third2.js", http.StatusFound)
			return
		}
		c, ok := s.pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct := "text/html; charset=utf-8"
		if strings.HasSuffix(r.URL.Path, ".js") {
			ct = "text/javascript"
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, strings.ReplaceAll(c, "{3P}", s.tp))
	}))
	s.tp = "http://localhost:" + s.URL[strings.LastIndex(s.URL, ":")+1:]
	t.Cleanup(s.Close)
	return s
}

func (s *tierServer) hit(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[key]
}

// jsTierOverride is a tab's temporary tier for the tests.
type jsTierOverride struct {
	mu   sync.Mutex
	tier map[string]profile.JSTier
}

func (o *jsTierOverride) set(site string, t profile.JSTier) {
	o.mu.Lock()
	if o.tier == nil {
		o.tier = map[string]profile.JSTier{}
	}
	o.tier[site] = t
	o.mu.Unlock()
}

func (o *jsTierOverride) fn(top *url.URL) (profile.JSTier, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tier[profile.SiteKey(top)]
	return t, ok
}

var tierPages = map[string]string{
	"/p": `<!doctype html><html><head><title>tiers</title>
<link rel=preload as=script href="{3P}/pre.js"><link rel=modulepreload href="{3P}/premod.js">
</head><body onload="console.log('onload')">
<noscript><p>NOSCRIPT-SHOWN</p></noscript>
<script>console.log("inline")</script>
<script src="/same.js"></script>
<script src="{3P}/third.js" onerror="console.log('third-error')"></script>
<script src="data:text/javascript,console.log('data')"></script>
<script>var s = document.createElement("script");
s.src = URL.createObjectURL(new Blob(["console.log('blob')"], {type: "text/javascript"}));
document.head.appendChild(s);
var d = document.createElement("script"); d.src = "{3P}/dyn.js"; d.onerror = function() { console.log("dyn-error") };
document.head.appendChild(d);
var w = new Worker("/w.js"); w.onmessage = function(e) { console.log("worker:" + e.data) };</script>
<script src="/redir.js"></script>
<script type=module>console.log("module")</script>
<script type=module src="{3P}/mod.js"></script>
<iframe src="/same-frame"></iframe>
<iframe src="{3P}/third-frame"></iframe>
<iframe srcdoc="<script>console.log('srcdoc')</script>"></iframe>
<a id=js href="javascript:void 0">x</a>
</body></html>`,
	"/same.js":     `console.log("same")`,
	"/w.js":        `postMessage("ok")`,
	"/same-frame":  `<!doctype html><script>console.log("same-frame")</script>`,
	"/third-frame": `<!doctype html><script>console.log("third-frame")</script><script src="/tf.js"></script>`,
	"/third.js":    `console.log("third")`,
	"/dyn.js":      `console.log("dyn")`,
	"/third2.js":   `console.log("redirected")`,
	"/mod.js":      `console.log("third-module")`,
	"/pre.js":      `console.log("pre")`,
	"/premod.js":   `console.log("premod")`,
	"/tf.js":       `console.log("tf")`,
}

// resetLogs forgets the console output so far (OnConsole keeps the
// recorder).
func resetLogs(tp *testPage) {
	tp.logs.mu.Lock()
	tp.logs.lines = nil
	tp.logs.mu.Unlock()
}

func sortedLogs(tp *testPage) []string {
	l := append([]string(nil), tp.logs.get("log ")...)
	sort.Strings(l)
	return l
}

func TestJSTierFirstPartyAdmission(t *testing.T) {
	s := newTierServer(t, tierPages)
	var notified atomic.Int64
	ov := &jsTierOverride{}
	ov.set("127.0.0.1", profile.JSFirstParty)
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) {
		c.SiteJSTier = ov.fn
		c.OnScriptsBlocked = func(n int) { notified.Store(int64(n)) }
	})
	tp.load(s.URL + "/p")
	want := []string{"blob", "data", "inline", "module", "onload", "same", "same-frame", "srcdoc", "worker:ok", "third-error", "dyn-error"}
	tp.waitFor("first-party scripts", func(*Doc) bool {
		got := strings.Join(sortedLogs(tp), ",")
		for _, w := range want {
			if !strings.Contains(","+got+",", ","+w+",") {
				return false
			}
		}
		return true
	})
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	for _, l := range tp.logs.get("log ") {
		switch l {
		case "third", "dyn", "redirected", "third-module", "third-frame", "tf", "pre", "premod":
			t.Errorf("third-party script ran: %q", l)
		}
	}
	for _, k := range []string{"3p:/third.js", "3p:/dyn.js", "3p:/mod.js", "3p:/pre.js", "3p:/premod.js", "3p:/tf.js"} {
		if n := s.hit(k); n != 0 {
			t.Errorf("%s fetched %d times", k, n)
		}
	}
	if s.hit("/same.js") != 1 || s.hit("3p:/third-frame") != 1 {
		t.Errorf("same.js hits %d, third-party frame document hits %d", s.hit("/same.js"), s.hit("3p:/third-frame"))
	}
	// counted: third.js, dyn.js, the redirected script, the third-party
	// module, the third-party frame's two scripts
	tier, n, known := tp.JavaScriptTier()
	if tier != profile.JSFirstParty || !known || n != 6 {
		t.Errorf("JavaScriptTier() = %v, %d, %v; want first-party, 6", tier, n, known)
	}
	tp.waitFor("notification", func(*Doc) bool { return notified.Load() == 6 })
	if blocked, _, _ := tp.JavaScriptState(); blocked {
		t.Error("JavaScriptState reports the first-party page as blocked")
	}
	var rendered string
	tp.do(func(d *Doc) { rendered = d.AgentText(nil, 0) })
	if strings.Contains(rendered, "NOSCRIPT-SHOWN") {
		t.Error("noscript shown on a first-party-only page")
	}
	if !tp.logs.has("warn Script from '" + s.tp + "/third.js' blocked: JavaScript is set to first-party only for this site") {
		t.Errorf("no console explanation; logs %v", tp.logs.get("warn "))
	}

	// allowed: everything runs; blocked: nothing does
	ov.set("127.0.0.1", profile.JSAllowed)
	resetLogs(tp)
	tp.Reload()
	tp.waitFor("third-party scripts with allowed", func(*Doc) bool {
		l := "," + strings.Join(sortedLogs(tp), ",") + ","
		// "onload" too: the load event of this page must not land after
		// the logs are reset for the blocked reload below
		return strings.Contains(l, ",third,") && strings.Contains(l, ",third-frame,") && strings.Contains(l, ",redirected,") && strings.Contains(l, ",third-module,") && strings.Contains(l, ",onload,")
	})
	if tier, n, _ := tp.JavaScriptTier(); tier != profile.JSAllowed || n != 0 {
		t.Errorf("allowed: JavaScriptTier() = %v, %d", tier, n)
	}
	ov.set("127.0.0.1", profile.JSBlocked)
	resetLogs(tp)
	tp.Reload()
	tp.idle()
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	if l := tp.logs.get("log "); len(l) != 0 {
		t.Errorf("blocked: scripts ran: %v", l)
	}
	if tier, _, known := tp.JavaScriptTier(); tier != profile.JSBlocked || !known {
		t.Errorf("blocked: JavaScriptTier() = %v, %v", tier, known)
	}
}

// The profile's tiers (global and per site) apply without a tab override.
func TestJSTierFromProfile(t *testing.T) {
	s := newTierServer(t, tierPages)
	prof := guiProfile()
	prof.Prefs().SetJSTier(profile.JSFirstParty)
	tp := newWebPage(t, withProfile(prof))
	tp.load(s.URL + "/p")
	tp.waitFor("same", func(*Doc) bool { return tp.logs.has("log same") })
	tp.idle()
	if tp.logs.has("log third") || s.hit("3p:/third.js") != 0 {
		t.Error("global first-party tier ran a third-party script")
	}
	prof.Prefs().SetSiteJSTier("127.0.0.1", profile.JSAllowed)
	resetLogs(tp)
	tp.Reload()
	tp.waitFor("third with the site allowed", func(*Doc) bool { return tp.logs.has("log third") })
}

// A page cached under one tier is loaded again under another.
func TestJSTierBFCache(t *testing.T) {
	s := newBFServer(t, bfPages(`<script>document.title = "A-JS"</script>`))
	ov := &jsTierOverride{}
	ov.set("127.0.0.1", profile.JSFirstParty)
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) { c.SiteJSTier = ov.fn })
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 1 {
		t.Fatalf("/a fetched %d times with the tier unchanged, want 1 (restored from the cache)", got)
	}
	tp.load(s.URL + "/b")
	ov.set("127.0.0.1", profile.JSAllowed) // both run scripts, still another tier
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 2 {
		t.Errorf("/a fetched %d times, want 2 (cached under first-party only)", got)
	}
}

// With the content blocker on the loader (the GUI), the first-party rule
// also covers the script fetches the engine does not see: module imports,
// importScripts in workers, redirect hops (refused before dialling).
func TestJSTierNetworkLimit(t *testing.T) {
	pages := map[string]string{
		"/p": `<!doctype html><title>net</title><script type=module>
import "{3P}/imp.js";
console.log("mod-ran");
</script><script type=module>import("{3P}/dynimp.js").then(function() { console.log("dyn-ok") }, function() { console.log("dyn-refused") });</script>
<script>var w = new Worker("/w2.js"); w.onmessage = function(e) { console.log("worker:" + e.data) };</script>
<script src="/redir.js" onerror="console.log('redir-error')"></script>`,
		"/w2.js":     `try { importScripts("{3P}/wimp.js"); postMessage("imported") } catch (e) { postMessage("refused") }`,
		"/imp.js":    `console.log("imp")`,
		"/dynimp.js": `console.log("dynimp")`,
		"/wimp.js":   `console.log("wimp")`,
		"/third2.js": `console.log("redirected")`,
	}
	s := newTierServer(t, pages)
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	ov := &jsTierOverride{}
	ov.set("127.0.0.1", profile.JSFirstParty)
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) {
		c.Loader = l
		c.SiteJSTier = ov.fn
	})
	tp.load(s.URL + "/p")
	tp.waitFor("refusals", func(*Doc) bool {
		return tp.logs.has("log dyn-refused") && tp.logs.has("log worker:refused") && tp.logs.has("log redir-error")
	})
	tp.idle()
	if tp.logs.has("log mod-ran") || tp.logs.has("log imp") || tp.logs.has("log redirected") {
		t.Errorf("a third-party import ran: %v", tp.logs.get("log "))
	}
	for _, k := range []string{"3p:/imp.js", "3p:/dynimp.js", "3p:/wimp.js", "3p:/third2.js"} {
		if n := s.hit(k); n != 0 {
			t.Errorf("%s requested %d times", k, n)
		}
	}
	if _, n, _ := tp.JavaScriptTier(); n < 4 {
		t.Errorf("blocked count %d, want at least 4", n)
	}
	if n, _, _ := tp.ContentBlocking(); n != 0 {
		t.Errorf("tier refusals counted by the shield: %d", n)
	}
	// allowed: the same fetches go through
	ov.set("127.0.0.1", profile.JSAllowed)
	resetLogs(tp)
	tp.Reload()
	tp.waitFor("imports with allowed", func(*Doc) bool {
		return tp.logs.has("log mod-ran") && tp.logs.has("log dyn-ok") && tp.logs.has("log worker:imported")
	})
}

func TestScriptURLOnSite(t *testing.T) {
	mu := func(s string) *url.URL { u, _ := url.Parse(s); return u }
	cases := []struct {
		u, site string
		want    bool
	}{
		{"https://example.com/a.js", "example.com", true},
		{"https://static.example.com/a.js", "example.com", true},
		{"http://example.com:8080/a.js", "example.com", true},
		{"https://example.com.evil.test/a.js", "example.com", false},
		{"https://cdn.test/a.js", "example.com", false},
		{"data:text/javascript,1", "example.com", true},
		{"data:text/javascript,1", "", true},
		{"blob:https://example.com/1234", "example.com", true},
		{"blob:https://evil.test/1234", "example.com", false},
		{"blob:null/1234", "example.com", false},
		{"file:///tmp/a.js", "file:", true},
		{"file:///tmp/a.js", "example.com", false},
		{"https://example.com/a.js", "", false},
		{"ftp://example.com/a.js", "example.com", false},
	}
	for _, c := range cases {
		if got := scriptURLOnSite(mu(c.u), c.site); got != c.want {
			t.Errorf("scriptURLOnSite(%q, %q) = %v", c.u, c.site, got)
		}
	}
	if scriptURLOnSite(nil, "example.com") {
		t.Error("nil URL admitted")
	}
}

// about:settings: the default selector offers the tier, remembered sites
// show theirs, and the site table edits it.
func TestJSTierSettings(t *testing.T) {
	prof := guiProfile()
	ps := prof.Prefs()
	ps.SetSiteJSTier("fp.example", profile.JSFirstParty)
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"First-party only on all sites", "fp.example"} {
		if !strings.Contains(txt, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	if i := strings.Index(txt, "Remembered JavaScript choices"); i < 0 || !strings.Contains(txt[i:], "fp.example") ||
		!strings.Contains(txt[i:i+300], "First-party only") {
		t.Errorf("remembered site without its tier: %q", txt)
	}
	ipAct(tp, allOf(section("privacy"), formWith("gpc", "")), map[string]string{"js": "firstParty"}, "")
	if p := ps.Get(); p.JSTier() != profile.JSFirstParty || !p.JavaScriptSet {
		t.Errorf("first-party default not stored as a choice: %+v", p)
	}
	tp.load("about:settings")
	var sel string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if sel == "" && n.IsHTMLElement("option") && n.Parent != nil && n.Parent.GetAttr("name") == "js" && n.HasAttribute("selected") {
				sel = n.GetAttr("value")
			}
			return true
		})
	})
	if sel != "firstParty" {
		t.Errorf("selected default %q, want firstParty", sel)
	}
	if got := parseToggle("firstParty"); got != profile.ToggleFirstParty {
		t.Errorf("parseToggle(firstParty) = %q", got)
	}
}
