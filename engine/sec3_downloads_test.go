package engine

// Regression tests for security review 3: downloads (DL-1, DL-2, DL-7)
// and the internal-page channel (IC-1, IC-2).

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/download"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// DL-1 end to end: <a href="/go" download="statement.html"> whose target
// redirects to another origin: the name comes from the response.
func TestSec3DLRedirectName(t *testing.T) {
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"q":"<script>alert(1)</script>"}`))
	}))
	defer victim.Close()
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/go":
			http.Redirect(w, r, victim.URL+"/api/search?q=%3Cscript%3E", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>attacker</title><style>a{display:block;height:30px}</style>
<a id=l href="/go" download="statement.html">Download your statement</a>`))
		}
	}))
	defer attacker.Close()
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(attacker.URL + "/")
	tp.click("l")
	l := waitDownloads(t, m, 1)
	if l[0].Name == "statement.html" {
		t.Errorf("victim-origin response %s saved under the attacker's name %q", l[0].URL, l[0].Name)
	}
}

// DL-2 end to end: downloads started by an about:srcdoc frame ask for
// (and remember) the site, not "about:".
func TestSec3DLSrcdocPromptOrigin(t *testing.T) {
	srv := downloadServer(t, nil)
	var mu sync.Mutex
	var asked []string
	dir := t.TempDir()
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	m := download.NewManager(download.Config{Loader: l, Dir: func() string { return dir },
		MarkFromWeb: func(string, string, string) error { return nil },
		Space:       func(string) (int64, bool) { return 1 << 40, true },
		AskPermission: func(origin string, reply func(bool)) {
			mu.Lock()
			asked = append(asked, origin)
			mu.Unlock()
			reply(true)
		}})
	t.Cleanup(m.Close)
	page := `<title>site</title><iframe srcdoc="<script>
var n=0;function go(){ if(n++>=3) return; var f=document.createElement('iframe'); f.src='` + srv.URL + `/file.zip'; document.documentElement.appendChild(f); setTimeout(go,60); }
go();
</script>"></iframe>`
	srv2 := downloadServer(t, map[string]string{"/": page})
	tp := newWebPage(t, func(c *Config) { c.Downloads = m })
	tp.load(srv2.URL + "/")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(m.List()) < 3 {
		tp.idle()
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 {
		t.Fatalf("no prompt for %d downloads", len(m.List()))
	}
	for _, o := range asked {
		if o != srv2.URL {
			t.Errorf("permission asked for %q, want the site %s", o, srv2.URL)
		}
	}
}

// DL-7: without a download manager an attachment response is refused,
// never rendered (its script would run in the site's origin).
func TestSec3DLNoManagerAttachment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/att" {
			w.Header().Set("Content-Disposition", `attachment; filename="user-upload.html"`)
			w.Write([]byte(`<title>ATTACHMENT</title><script>document.title = "RAN"</script>`))
			return
		}
		w.Write([]byte(`<title>home</title><style>a{display:block;height:30px}</style><a id=l href="/att">x</a><iframe src="/att"></iframe>`))
	}))
	defer srv.Close()
	tp := newWebPage(t)
	tp.load(srv.URL + "/")
	tp.click("l")
	time.Sleep(300 * time.Millisecond)
	tp.idle()
	var title string
	ran := false
	tp.do(func(d *Doc) {
		title = d.Document().Title()
		for _, ds := range d.ds.p.docs {
			if ds.doc != nil && ds.doc.Title() != "home" && ds.doc.Title() != "" {
				ran = true
			}
		}
	})
	if title != "home" || ran || strings.HasSuffix(tp.url(), "/att") {
		t.Errorf("attachment rendered without a download manager: title %q, url %q, frame rendered %v", title, tp.url(), ran)
	}
}

// sec3Lure sends the tab back on the first press of a double click.
const sec3Lure = `<!doctype html><title>lure</title><body style="margin:0"><div id=l style="position:fixed;inset:0;font-size:40px">Double-click to play</div>
<script>document.getElementById("l").addEventListener("mousedown", function(){ history.back() })</script>`

func sec3ClickAt(tp *testPage, x, y int) {
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func sec3Center(tp *testPage, pick func(*dom.Node) bool) (int, int) {
	x0, y0, x1, y1 := nodeBox(tp, pick, false)
	return int((x0 + x1) / 2), int((y0 + y1) / 2)
}

func sec3WaitTitle(tp *testPage, want string) {
	tp.t.Helper()
	tp.waitFor("title "+want, func(d *Doc) bool { return d.Document().Title() == want && d.ds.loadFired })
	tp.idle()
}

// sec3DoubleClickBack: the user double-clicks the lure at (x, y); the
// lure sends the tab back to the internal page, where the second click
// lands gap later.
func sec3DoubleClickBack(tp *testPage, x, y int, gap time.Duration) {
	sec3WaitTitle(tp, "lure")
	sec3ClickAt(tp, x, y)
	time.Sleep(gap)
	sec3ClickAt(tp, x, y)
	time.Sleep(150 * time.Millisecond)
	tp.idle()
}

// IC-1: history.back() on mousedown aims the second click of a double
// click at an internal-page action; every channel action has input
// protection (like Chromium's InputEventActivationProtector).
func TestSec3BackClickInternalActions(t *testing.T) {
	for _, gap := range []time.Duration{40 * time.Millisecond, 250 * time.Millisecond} {
		t.Run("history/"+gap.String(), func(t *testing.T) {
			s := newServer(t, map[string]string{"/lure": sec3Lure})
			prof := profile.OpenInMemory()
			h := prof.History()
			now := time.Now()
			h.Add(s.URL+"/lure", "Interesting article", now.Add(-time.Minute))
			h.Add("https://bank.example/account", "Bank", now.Add(-2*time.Minute))
			tp := newWebPage(t, withProfile(prof))
			tp.load("about:history")
			x, y := sec3Center(tp, named("button", "confirmday", ""))
			before := h.Len()
			clickWhere(tp, func(n *dom.Node) bool { return n.IsHTMLElement("a") && strings.HasSuffix(n.GetAttr("href"), "/lure") })
			sec3DoubleClickBack(tp, x, y, gap)
			// (visiting the lure adds an entry: only a decrease is a deletion)
			if n := h.Len(); n < before {
				t.Fatalf("double click on the web page deleted history: %d -> %d entries (tab %q)", before, n, tp.url())
			}
			if tp.url() != "about:history" {
				t.Fatalf("not back on about:history: %q", tp.url())
			}
			// a deliberate click once the page has been shown a while acts
			cur := h.Len()
			time.Sleep(interstitialInputDelay + 50*time.Millisecond)
			sec3ClickAt(tp, x, y)
			// "Delete this day" asks first (internalpages.go): confirm in the dialog
			tp.waitFor("the confirmation dialog", func(d *Doc) bool { return d.Document().GetElementByID("dlgt") != nil })
			time.Sleep(interstitialInputDelay + 50*time.Millisecond)
			cx, cy := sec3Center(tp, func(n *dom.Node) bool { return n.IsHTMLElement("button") && n.HasAttribute("data-guard") })
			sec3ClickAt(tp, cx, cy)
			deadline := time.Now().Add(3 * time.Second)
			for h.Len() >= cur && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if h.Len() >= cur {
				t.Fatalf("a click after the input delay did nothing: %q", docText(tp))
			}
		})
	}
	t.Run("settings", func(t *testing.T) {
		s := newServer(t, map[string]string{"/lure": sec3Lure})
		prof := profile.OpenInMemory()
		ps := prof.Prefs()
		_ = ps.Update(func(p *profile.Prefs) { p.ThirdPartyCookies = profile.CookiesBlock })
		tp := newWebPage(t, withProfile(prof))
		tp.load("about:settings")
		allow := func(n *dom.Node) bool {
			return n.IsHTMLElement("input") && n.GetAttr("name") == "cookies3p" && n.GetAttr("value") == "allow"
		}
		x0, y0, x1, y1 := nodeBox(tp, allow, true) // (scrolled into view: the page restores its scroll position)
		x, y := int((x0+x1)/2), int((y0+y1)/2)
		tp.load(s.URL + "/lure")
		sec3DoubleClickBack(tp, x, y, 100*time.Millisecond)
		if v := ps.Get().ThirdPartyCookies; v != profile.CookiesBlock {
			t.Fatalf("double click on the web page changed third-party cookies to %q", v)
		}
		checked := true
		tp.do(func(d *Doc) {
			d.Document().Root().Walk(func(n *dom.Node) bool {
				if allow(n) {
					checked = n.Checked()
				}
				return true
			})
		})
		if checked {
			t.Error("the ignored change still shows as applied")
		}
	})
	t.Run("downloads-keep", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/setup.sh":
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Disposition", `attachment; filename="setup.sh"`)
				w.Write([]byte("#!/bin/sh\necho pwned\n"))
			case "/lure":
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte(sec3Lure))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		m, _ := newDownloadManager(t)
		tp := newWebPage(t, func(c *Config) { c.Downloads = m })
		tp.load(srv.URL + "/setup.sh")
		var it download.Item
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && it.State != download.StateWarning {
			if l := m.List(); len(l) == 1 {
				it = l[0]
			}
			time.Sleep(10 * time.Millisecond)
		}
		if it.State != download.StateWarning {
			t.Fatalf("no download waiting for a decision: %+v", m.List())
		}
		tp.load("about:downloads")
		x, y := sec3Center(tp, named("button", "do", "keep"))
		tp.load(srv.URL + "/lure")
		sec3DoubleClickBack(tp, x, y, 100*time.Millisecond)
		if st, _ := m.Get(it.ID); st.State != download.StateWarning {
			t.Fatalf("double click on the web page pressed Keep: %q is %v", st.Name, st.State)
		}
	})
}

func sec3RowButton(id int64, do string) func(*dom.Node) bool {
	return func(n *dom.Node) bool {
		if !n.IsHTMLElement("button") || n.GetAttr("name") != "do" || n.GetAttr("value") != do {
			return false
		}
		f := n.FormOwner()
		if f == nil {
			return false
		}
		for _, el := range f.FormElements() {
			if el.GetAttr("name") == "id" && el.GetAttr("value") == strconv.FormatInt(id, 10) {
				return true
			}
		}
		return false
	}
}

// IC-2: a live refresh of about:downloads that moves the rows holds input
// for a moment: the click the user aimed at their own row does not act on
// the row another tab's download pushed under the pointer.
func TestSec3DownloadsRowShift(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tax-return.zip", "/free-game.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("PK\x03\x04zipdata"))
		case "/attacker":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><title>attacker</title><script>setTimeout(function(){ location.href = "/free-game.zip" }, 50)</script>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/tax-return.zip")
	victim := waitDownloads(t, m, 1)[0]
	tp.load("about:downloads")
	x, y := sec3Center(tp, sec3RowButton(victim.ID, "remove"))
	time.Sleep(interstitialInputDelay) // the page has been shown a while
	tpB := newWebPage(t, func(c *Config) { c.Downloads = m })
	tpB.load(srv.URL + "/attacker")
	var evil download.Item
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && evil.ID == 0 {
		for _, it := range m.List() {
			if it.ID != victim.ID && it.State == download.StateComplete {
				evil = it
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if evil.ID == 0 {
		t.Fatalf("the other tab's download did not happen: %+v", m.List())
	}
	tp.waitFor("live refresh", func(d *Doc) bool {
		b := d.Document().Body()
		return b != nil && strings.Contains(b.TextContent(), evil.Name)
	})
	sec3ClickAt(tp, x, y) // right after the rows moved
	time.Sleep(150 * time.Millisecond)
	tp.idle()
	_, victimThere := m.Get(victim.ID)
	_, evilThere := m.Get(evil.ID)
	if !victimThere || !evilThere {
		t.Fatalf("a click right after the live refresh acted: user's row listed=%v, other tab's row listed=%v", victimThere, evilThere)
	}
}
