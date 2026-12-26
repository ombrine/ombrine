package engine

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/dom"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestNavigationPolicyTable(t *testing.T) {
	web := mustURL(t, "https://evil.example/page")
	file := mustURL(t, "file:///tmp/a.html")
	search := mustURL(t, "about:search?q=x")
	cases := []struct {
		init     *url.URL
		target   string
		top      bool
		frame    bool // allowed in a frame
		allowTop bool
	}{
		{web, "https://other.example/", true, true, true},
		{web, "http://other.example/", true, true, true},
		{web, "javascript:void 0", true, true, true},
		{web, "about:blank", true, true, true},
		{web, "about:srcdoc", true, true, false},
		{web, "about:search?q=x", true, false, false},
		{web, "about:settings", true, false, false},
		{web, "about:serviceworkers", true, false, false},
		{mustURL(t, "about:settings"), "about:serviceworkers", true, false, true},
		{web, "ABOUT:Search?q=1", true, false, false},
		{web, "file:///etc/passwd", true, false, false},
		{web, "FILE:///etc/passwd", true, false, false},
		{web, "view-source:https://a.example/", true, false, false},
		{web, "data:text/html,hi", true, true, false},
		{web, "chrome://settings", true, false, false},
		{web, "ftp://x.example/", true, false, false},
		{file, "file:///tmp/b.html", true, true, true},
		{file, "about:search?q=x", true, false, false},
		{search, "about:search?q=y&s=30", true, false, true},
		{search, "https://result.example/", true, true, true},
		{search, "file:///etc/passwd", true, false, false},
		{mustURL(t, "about:downloads"), "file:///home/u/Downloads/", true, false, true}, // Show in folder fallback
		{nil, "file:///etc/passwd", true, true, true},
		{nil, "about:search?q=x", true, true, true},
		{nil, "data:text/html,hi", true, true, true},
	}
	for _, c := range cases {
		u := mustURL(t, c.target)
		if got := navigationAllowed(c.init, u, true) == nil; got != c.allowTop {
			t.Errorf("top-level %v -> %s: allowed=%v, want %v", c.init, c.target, got, c.allowTop)
		}
		if got := navigationAllowed(c.init, u, false) == nil; got != c.frame {
			t.Errorf("frame %v -> %s: allowed=%v, want %v", c.init, c.target, got, c.frame)
		}
	}
}

func TestSubresourcePolicyTable(t *testing.T) {
	web := mustURL(t, "https://evil.example/page")
	file := mustURL(t, "file:///tmp/a.html")
	cases := []struct {
		init  *url.URL
		u     string
		allow bool
	}{
		{web, "https://cdn.example/a.js", true},
		{web, "data:text/javascript,1", true}, // Chrome allows data: scripts
		{web, "blob:https://evil.example/uuid", true},
		{web, "file:///etc/passwd", false},
		{web, "about:blank", true},
		{web, "about:search?q=x", false},
		{web, "about:srcdoc", false},
		{web, "view-source:https://a.example/", false},
		{web, "javascript:1", false},
		{file, "file:///tmp/x.png", true},
		{nil, "file:///tmp/x.png", true},
	}
	for _, c := range cases {
		if got := subresourceAllowed(c.init, mustURL(t, c.u)) == nil; got != c.allow {
			t.Errorf("%v loads %s: allowed=%v, want %v", c.init, c.u, got, c.allow)
		}
	}
}

// secretFile writes a local file that web pages must not be able to load.
func secretFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// stays asserts that the page is still at url suffix want after a while.
func (tp *testPage) stays(want string) {
	tp.t.Helper()
	time.Sleep(150 * time.Millisecond)
	tp.idle()
	if u := tp.url(); !strings.HasSuffix(u, want) {
		tp.t.Errorf("page navigated to %q, want to stay at %q", u, want)
	}
}

func TestWebPageCannotNavigateToPrivilegedURLs(t *testing.T) {
	secret := secretFile(t, "secret.html", "<title>SECRET</title>")
	targets := []string{secret, "about:search?q=pwn", "about:settings", "view-source:" + secret, "data:text/html,<title>DATA</title>"}
	for _, target := range targets {
		t.Run(strings.SplitN(target, ":", 2)[0], func(t *testing.T) {
			esc := strings.ReplaceAll(target, `"`, "&quot;")
			s := newServer(t, map[string]string{
				"/link":    `<a id=a href="` + esc + `">x</a>`,
				"/refresh": `<meta http-equiv=refresh content="0; url=` + esc + `">`,
				"/form":    `<form action="` + esc + `"><input type=submit id=go></form>`,
				"/blank":   `<a id=a href="` + esc + `" target=_blank>x</a>`,
			})
			tp := newTestPage(t, false)
			// link click
			tp.load(s.URL + "/link")
			tp.click("a")
			tp.stays("/link")
			// meta refresh
			tp.load(s.URL + "/refresh")
			tp.stays("/refresh")
			// form submission
			tp.load(s.URL + "/form")
			tp.click("go")
			tp.stays("/form")
			// location assignment (host.Navigate is what location.href uses)
			tp.load(s.URL + "/link")
			tp.do(func(d *Doc) { d.ds.h.Navigate(target, false) })
			tp.stays("/link")
			// target=_blank never hands the URL to the UI
			tp.load(s.URL + "/blank")
			tp.click("a")
			time.Sleep(200 * time.Millisecond)
			tp.mu.Lock()
			tabs := append([]string(nil), tp.tabs...)
			tp.mu.Unlock()
			if len(tabs) != 0 {
				t.Errorf("new tab opened for %s: %v", target, tabs)
			}
			if len(tp.logs.get("error not allowed")) == 0 && len(tp.logs.get("error internal pages")) == 0 {
				t.Errorf("no console message for blocked navigation; logs %v", tp.logs.get(""))
			}
		})
	}
}

func TestWebPageCanNavigateToAllowedURLs(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a":     `<a id=a href="/b">b</a> <a id=blank href="about:blank">blank</a>`,
		"/b":     `<title>B</title>`,
		"/c":     `<a id=n href="/b" target=_blank>new</a>`,
		"/blank": `<a id=a href="about:blank">x</a>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/a")
	tp.click("a")
	tp.waitFor("b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") })
	tp.load(s.URL + "/blank")
	tp.click("a")
	tp.waitFor("about:blank", func(d *Doc) bool { return d.URL() == "about:blank" })
	tp.load(s.URL + "/c")
	tp.click("n")
	tp.waitFor("tab", func(d *Doc) bool {
		tp.mu.Lock()
		defer tp.mu.Unlock()
		return len(tp.tabs) == 1
	})
	if tp.tabs[0] != s.URL+"/b" {
		t.Errorf("new tab got %q, want the absolute URL", tp.tabs[0])
	}
}

func TestUserTypedPrivilegedURLs(t *testing.T) {
	secret := secretFile(t, "page.html", "<title>LOCAL</title>")
	tp := newTestPage(t, false)
	tp.load(secret)
	if tp.url() != secret {
		t.Errorf("user-typed file: URL blocked: %q", tp.url())
	}
	tp.load("data:text/html,<title>D</title>")
	if !strings.HasPrefix(tp.url(), "data:") {
		t.Errorf("user-typed data: URL blocked: %q", tp.url())
	}
	// a file: page may navigate to another file: page
	other := secretFile(t, "other.html", "<title>OTHER</title>")
	page := secretFile(t, "links.html", `<a id=a href="`+other+`">x</a>`)
	tp.load(page)
	tp.click("a")
	tp.waitFor("other", func(d *Doc) bool { return d.URL() == other })
}

// frameURLs returns the URLs of the current document's child frames.
func frameURLs(d *Doc) map[string]string {
	out := map[string]string{}
	for el, c := range d.ds.frames {
		out[el.ID()] = c.url.String()
	}
	return out
}

func TestFramePolicy(t *testing.T) {
	secret := secretFile(t, "f.html", "<title>SECRET</title>")
	s := newServer(t, map[string]string{
		"/frames": `<iframe id=file src="` + secret + `"></iframe>` +
			`<iframe id=search src="about:search?q=x"></iframe>` +
			`<iframe id=vs src="view-source:/inner"></iframe>` +
			`<iframe id=data src="data:text/html,<title>D</title>"></iframe>` +
			`<iframe id=http src="/inner"></iframe>` +
			`<iframe id=srcdoc srcdoc="<b>x</b>"></iframe>`,
		"/inner": `<title>inner</title>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/frames")
	tp.waitFor("frames", func(d *Doc) bool {
		f := frameURLs(d)
		return strings.HasSuffix(f["http"], "/inner") && strings.HasPrefix(f["data"], "data:") && f["srcdoc"] == "about:srcdoc"
	})
	tp.do(func(d *Doc) {
		f := frameURLs(d)
		for _, id := range []string{"file", "search", "vs"} {
			if f[id] != "about:blank" {
				t.Errorf("frame %s loaded %q", id, f[id])
			}
		}
	})
	for _, r := range s.requests() {
		if strings.Contains(r, "view-source") {
			t.Errorf("view-source frame fetched: %s", r)
		}
	}
}

func TestSubresourcePolicyEndToEnd(t *testing.T) {
	jsFile := secretFile(t, "leak.js", `console.log("FILE_SCRIPT_RAN")`)
	cssFile := secretFile(t, "leak.css", `body{background:rgb(1,2,3)}`)
	imgFile := secretFile(t, "leak.png", "not really a png")
	s := newServer(t, map[string]string{
		"/p": `<link rel=stylesheet href="` + cssFile + `"><img id=i src="` + imgFile + `">` +
			`<script src="` + jsFile + `"></script>` +
			`<script src="data:text/javascript,console.log('DATA_SCRIPT_RAN')"></script>` +
			`<script src="about:search?q=x"></script>`,
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	if tp.logs.has("log FILE_SCRIPT_RAN") {
		t.Errorf("file: script ran in a web page")
	}
	if !tp.logs.has("log DATA_SCRIPT_RAN") {
		t.Errorf("data: script did not run (Chrome allows them); logs %v", tp.logs.get(""))
	}
	tp.do(func(d *Doc) {
		cs := d.ds.res.Style(d.Document().Body())
		if c := cs.BackgroundColor; c.R == 1 && c.G == 2 && c.B == 3 {
			t.Errorf("file: stylesheet applied")
		}
		img := d.Document().GetElementByID("i")
		if d.ds.imageFor(img) != nil {
			t.Errorf("file: image loaded")
		}
	})
}

func TestInternalPageHasNoScriptsAndOpaqueOrigin(t *testing.T) {
	tp := newTestPage(t, true)
	tp.load("about:search")
	tp.do(func(d *Doc) {
		if d.ds.scripting {
			t.Errorf("internal page has scripting enabled")
		}
		if !d.ds.opaque {
			t.Errorf("internal page origin is not opaque")
		}
		if n := countElements(d.Document(), "script"); n != 0 {
			t.Errorf("%d script elements", n)
		}
	})
}

func countElements(doc *dom.Document, name string) int {
	n := 0
	doc.Walk(func(x *dom.Node) bool {
		if x.Type == dom.ElementNode && x.LocalName == name {
			n++
		}
		return true
	})
	return n
}
