package engine

import (
	"strings"
	"sync/atomic"
	"testing"

	"browser/contentblock"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// cbTestPage returns a scripted page whose loader blocks with rules.
func cbTestPage(t *testing.T, rules string, notified *atomic.Int64) (*testPage, *contentblock.Service) {
	t.Helper()
	svc := contentblock.New(contentblock.Options{Rules: rules})
	l := netload.NewLoader()
	l.Blocker = svc
	tp := newWebPage(t, func(c *Config) {
		c.Loader = l
		if notified != nil {
			c.OnContentBlocked = func(n int) { notified.Store(int64(n)) }
		}
	})
	return tp, svc
}

func hasBox(d *Doc, id string) bool {
	n := d.Document().GetElementByID(id)
	if n == nil {
		return false
	}
	_, ok := d.Layout().BorderBox(n)
	return ok
}

// Subresources and frames matching block rules are never requested and
// are counted for the page; elements matching cosmetic rules are hidden,
// including ones that get a filtered class later and inserted ones.
func TestContentBlockPage(t *testing.T) {
	var notified atomic.Int64
	tp, svc := cbTestPage(t, "||ads.test^\n##.ad-box\n##.late-ad\n###sponsor\n##a[href^=\"http://adclick.test/\"]\n##div[data-ad-slot]\n##div[id^=\"gpt-slot-\"]\n", &notified)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body><img src="http://ads.test/a.png" width=10 height=10>
<script src="http://ads.test/s.js"></script><iframe id=f src="http://ads.test/f.html"></iframe>
<div class=ad-box id=a>ad</div><a id=lnk href="http://adclick.test/c?1">ad link</a><a id=lnk2 href="http://other.test/">link</a>
<div id=gpt-slot-1>gpt</div><div id=e>later attr</div><div id=b>content</div><div id=c>later</div><div id=sponsor>s</div>
<script>window.ok = 1</script></body>`,
	})
	tp.load(s.URL + "/p")
	tp.waitFor("3 blocked", func(d *Doc) bool { n, _, _ := tp.ContentBlocking(); return n == 3 })
	blocked, enabled, active := tp.ContentBlocking()
	if blocked != 3 || !enabled || !active {
		t.Fatalf("ContentBlocking() = %d, %v, %v; want 3, true, true", blocked, enabled, active)
	}
	tp.waitFor("notification", func(*Doc) bool { return notified.Load() == 3 })
	s.mu.Lock()
	for _, r := range s.reqs {
		if strings.Contains(r, "ads") {
			t.Errorf("blocked request reached a server: %s", r)
		}
	}
	s.mu.Unlock()
	tp.do(func(d *Doc) {
		for _, id := range []string{"a", "sponsor", "lnk", "gpt-slot-1"} {
			if hasBox(d, id) {
				t.Errorf("cosmetic rule: #%s still rendered", id)
			}
		}
		if !hasBox(d, "lnk2") || !hasBox(d, "e") {
			t.Error("unfiltered link / div hidden")
		}
		if !hasBox(d, "b") || !hasBox(d, "c") {
			t.Error("unfiltered elements hidden")
		}
		// the blocked frame shows an empty document, not an error page
		for _, c := range d.ds.childFrames() {
			if c.doc != nil && strings.Contains(cbDocText(c.doc), "ERR_BLOCKED") {
				t.Error("blocked frame shows an error page")
			}
		}
	})
	wantJS(t, tp, "window.ok", "1")
	// script fetches are blocked and counted for the page too
	tp.Eval(`fetch("http://ads.test/x.json").then(function(){console.log("fetch:ok")}, function(e){console.log("fetch:" + e.name)})`)
	tp.waitFor("fetch rejected", func(*Doc) bool { return len(tp.logs.get("log fetch:")) > 0 })
	if got := tp.logs.get("log fetch:")[0]; got != "TypeError" {
		t.Errorf("blocked fetch: %s", got)
	}
	if n, _, _ := tp.ContentBlocking(); n != 4 {
		t.Errorf("after a blocked fetch: %d blocked, want 4", n)
	}
	// a class set later and an inserted element
	tp.Eval(`document.getElementById("c").className = "late-ad";
var e = document.createElement("div"); e.id = "d"; e.className = "x ad-box"; e.textContent = "dyn"; document.body.appendChild(e);`)
	tp.idle()
	tp.waitFor("dynamic hiding", func(d *Doc) bool { return !hasBox(d, "c") && !hasBox(d, "d") })
	tp.Eval(`document.getElementById("e").setAttribute("data-ad-slot", "1")`)
	tp.idle()
	tp.waitFor("attribute-keyed hiding", func(d *Doc) bool { return !hasBox(d, "e") })
	// and back
	tp.Eval(`document.getElementById("c").className = ""`)
	tp.idle()
	tp.waitFor("unhidden", func(d *Doc) bool { return hasBox(d, "c") })

	// off for the site: nothing blocked or hidden
	svc.SetPolicy(contentblock.Policy{Enabled: false})
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		if !hasBox(d, "a") {
			t.Error("blocking off: cosmetic rule still applied")
		}
	})
	if n, en, act := tp.ContentBlocking(); n != 0 || en || !act {
		t.Errorf("blocking off: ContentBlocking() = %d, %v, %v", n, en, act)
	}
}

// A $document rule stops a navigation with a block page; its "Proceed"
// link (with user activation) loads the page for the session. Other
// rules never block top-level navigations.
func TestContentBlockDocumentRule(t *testing.T) {
	tp, _ := cbTestPage(t, "||127.0.0.1^$document\n||localhost^\n", nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>real</title><body><p id=real>real page</p>`})
	// a plain rule matching the host does not block the navigation
	lh := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	tp.load(lh + "/p")
	tp.do(func(d *Doc) {
		if !hasBox(d, "real") {
			t.Error("plain block rule stopped a top-level navigation")
		}
	})
	nreq := func() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.reqs) }
	n := nreq()
	tp.load(s.URL + "/p")
	var proceed *dom.Node
	tp.do(func(d *Doc) {
		if !strings.Contains(d.Document().DocumentElement().TextContent(), "Page blocked") {
			t.Fatalf("no block page: %q", d.Document().DocumentElement().TextContent())
		}
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if cl, _ := e.GetAttribute("class"); e.Type == dom.ElementNode && cl == "btn" {
				proceed = e
			}
			return true
		})
	})
	if nreq() != n {
		t.Fatal("blocked document was requested")
	}
	if proceed == nil {
		t.Fatal("no proceed link")
	}
	// script cannot follow the link (no activation)
	tp.Eval(`document.querySelector("a.btn").click()`)
	tp.idle()
	if nreq() != n {
		t.Fatal("script bypassed the block page")
	}
	tp.do(func(d *Doc) { proceed.SetAttribute("id", "proceed") })
	waitInputDelay(t, tp)
	tp.click("proceed")
	tp.waitFor("real page", func(d *Doc) bool { return hasBox(d, "real") })
	if !strings.HasSuffix(tp.url(), "/p") {
		t.Errorf("url after proceed = %s", tp.url())
	}
}

func cbDocText(d *dom.Document) string {
	if e := d.DocumentElement(); e != nil {
		return e.TextContent()
	}
	return ""
}

// about:settings shows the lists with their status and saves the global
// switch and the subscriptions (token-protected like every section).
func TestContentBlockSettings(t *testing.T) {
	prof := profile.OpenInMemory()
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Loader = l })
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"Block ads and trackers", "EasyList", "EasyPrivacy", "Peter Lowe", "Built-in starter list", "requests blocked since",
		// the default lists, not downloaded yet: queued; the others off
		"Queued", "Download starts", "Off"} {
		if !strings.Contains(txt, want) {
			t.Errorf("content blocking section lacks %q", want)
		}
	}
	tp.load("about:settings?do=save&section=content-blocking&list=easylist&list=peterlowe") // typed: nothing
	if p := prof.Prefs().Get(); !p.ContentBlocking || len(p.BlockLists) != 0 {
		t.Fatalf("typed URL changed settings: %+v", p)
	}
	cb := allOf(section("content-blocking"), formWith("on", ""))
	ipChange(tp, cb, "on", "") // switched off
	p := prof.Prefs().Get()
	if p.ContentBlocking {
		t.Errorf("switch: on=%v", p.ContentBlocking)
	}
	tp.do(func(d *Doc) { // the list checkboxes, then one change event
		f := findForm(d, cb)
		for _, el := range f.FormElements() {
			if el.GetAttr("name") == "list" {
				v := el.GetAttr("value")
				el.SetChecked(v == "easylist" || v == "peterlowe")
			}
		}
	})
	ipChange(tp, cb, "on", "on")
	p = prof.Prefs().Get()
	if !p.ContentBlocking || strings.Join(p.BlockLists, ",") != "easylist,peterlowe" {
		t.Errorf("saved: on=%v lists=%v", p.ContentBlocking, p.BlockLists)
	}
	tp.do(func(d *Doc) {
		for _, el := range findForm(d, cb).FormElements() {
			if el.GetAttr("name") == "list" {
				el.SetChecked(false)
			}
		}
	})
	ipChange(tp, cb, "on", "on")
	p = prof.Prefs().Get()
	if !p.ContentBlocking || strings.Join(p.BlockLists, ",") != contentblock.BuiltinID {
		t.Errorf("no list: on=%v lists=%v", p.ContentBlocking, p.BlockLists)
	}
}
