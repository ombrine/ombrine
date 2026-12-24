package engine

import (
	"context"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"browser/dom"
)

// Tests of about:inspect, the console for people (inspectpage.go).

// fakeInspect is an inspected tab whose logs the test writes.
type fakeInspect struct {
	mu      sync.Mutex
	page    *Page
	console []InspectConsoleEntry
	reqs    []InspectRequest
	seq     int64
}

func (f *fakeInspect) Page() *Page { f.mu.Lock(); defer f.mu.Unlock(); return f.page }

func (f *fakeInspect) Console(since int64, max int) []InspectConsoleEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []InspectConsoleEntry
	for _, e := range f.console {
		if e.Seq > since {
			out = append(out, e)
		}
	}
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return out
}

func (f *fakeInspect) Network() []InspectRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]InspectRequest(nil), f.reqs...)
	for i := range out {
		out[i].ReqHeaders, out[i].RespHeaders = nil, nil
	}
	return out
}

func (f *fakeInspect) Request(id int64) (InspectRequest, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.reqs {
		if r.ID == id {
			return r, true
		}
	}
	return InspectRequest{}, false
}

func (f *fakeInspect) Clear(console, network bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if console {
		f.console = nil
	}
	if network {
		f.reqs = nil
	}
}

func (f *fakeInspect) log(level, text string, uncaught bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.console = append(f.console, InspectConsoleEntry{Seq: f.seq, Time: time.Now(), Level: level, Text: text, Error: uncaught})
}

type fakeInspectHost map[string]*fakeInspect

func (h fakeInspectHost) InspectTab(id string) InspectTarget {
	if f := h[id]; f != nil {
		return f
	}
	return nil
}

// newInspectPage opens about:inspect?<query> for the fake tabs.
func newInspectPage(t *testing.T, host fakeInspectHost, query string) *testPage {
	t.Helper()
	tp := newTestPage(t, false, func(c *Config) { c.Inspect = host })
	tp.load("about:inspect?" + query)
	return tp
}

func waitText(t *testing.T, tp *testPage, what, sub string) {
	t.Helper()
	tp.waitFor(what, func(d *Doc) bool {
		b := d.Document().Body()
		return b != nil && strings.Contains(b.TextContent(), sub)
	})
}

func TestInspectConsole(t *testing.T) {
	target := loadPage(t, `<title>Target</title><p id=p>hello</p>`)
	f := &fakeInspect{page: target.Page}
	f.log("log", "plain message", false)
	f.log("warn", "careful", false)
	f.log("error", "Uncaught TypeError: x is not a function\n    at f (https://site.test/a.js:1:2)\n    at g (https://site.test/a.js:3:4)", true)
	f.log("log", "<script>document.title='pwned'</script><img src=x onerror=alert(1)>", false)
	f.log("log", "bidi \u202eevil\u202c and \x1b[31mescape", false)
	tp := newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1")
	waitText(t, tp, "snapshot title", "Target")
	text := docText(tp)
	for _, want := range []string{"plain message", "careful", "Uncaught TypeError", "at g (https://site.test/a.js:3:4)", "<script>document.title='pwned'</script>", "bidi evil and [31mescape"} {
		if !strings.Contains(text, want) {
			t.Errorf("console lacks %q:\n%s", want, text)
		}
	}
	if strings.ContainsAny(text, "\u202e\u202c\x1b") {
		t.Error("control or bidi characters reached the page")
	}
	if hasElement(tp, func(n *dom.Node) bool { return n.IsHTMLElement("script") || n.IsHTMLElement("img") }) {
		t.Fatal("page text became markup")
	}
	// the stack keeps its lines, in a <pre>
	stack := false
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("pre") && strings.Contains(n.TextContent(), "x is not a function\n    at f") {
				stack = true
			}
			return !stack
		})
	})
	if !stack {
		t.Error("stack trace lost its lines")
	}
	// levels filter
	ipChange(tp, formWith("level", ""), "level", "warn")
	waitText(t, tp, "filtered", "careful")
	if text := docText(tp); strings.Contains(text, "plain message") {
		t.Errorf("warn filter shows info: %s", text)
	}
	if !strings.Contains(tp.url(), "level=warn") {
		t.Errorf("filter not kept in the URL: %s", tp.url())
	}
	// live refresh: a new message shows up without reloading
	f.log("warn", "a later warning", false)
	waitText(t, tp, "live refresh", "a later warning")
	// clear
	ipAct(tp, formWith("what", "console"), nil, "what=console")
	waitText(t, tp, "cleared", "No messages.")
}

func TestInspectEval(t *testing.T) {
	target := loadPage(t, `<title>Target</title><p id=p>hello</p>`)
	f := &fakeInspect{page: target.Page}
	tp := newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1")
	waitText(t, tp, "snapshot", "Code typed here runs in")
	ipAct(tp, formWith("op", "eval"), map[string]string{"src": "document.getElementById('p').textContent + 1"}, "")
	waitText(t, tp, "result", "‹ \"hello1\"")
	ipAct(tp, formWith("op", "eval"), map[string]string{"src": "(() => { throw new Error('boom<b>') })()"}, "")
	waitText(t, tp, "error", "boom<b>")
	if hasElement(tp, func(n *dom.Node) bool { return n.IsHTMLElement("b") }) {
		t.Error("an exception message became markup")
	}
	// the evaluation ran in the target, not in the console page
	if got := evalJS(target, "document.title"); got != `"Target"` {
		t.Errorf("target title %s", got)
	}
	// a submission without a user gesture does nothing
	tp.do(func(d *Doc) {
		form := findForm(d, formWith("op", "eval"))
		setControls(form, map[string]string{"src": "document.title = 'nogesture'"})
		pastInputDelay(d)
		d.ds.lastActivation = time.Time{}
		d.ds.submitForm(form, nil, false)
	})
	tp.idle()
	time.Sleep(100 * time.Millisecond)
	if got := evalJS(target, "document.title"); got != `"Target"` || strings.Contains(docText(tp), "nogesture") {
		t.Errorf("evaluation without a gesture ran: title %s", got)
	}
}

func TestInspectEvalJavaScriptOff(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<title>NoJS</title><p>x</p>`})
	target := newTestPage(t, false)
	target.load(s.URL + "/p")
	f := &fakeInspect{page: target.Page}
	tp := newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1")
	waitText(t, tp, "snapshot", "JavaScript is off for this site")
	disabled := false
	tp.do(func(d *Doc) {
		if n := d.Document().GetElementByID("src"); n != nil {
			disabled = n.HasAttribute("disabled")
		}
	})
	if !disabled {
		t.Error("console input enabled with JavaScript off")
	}
	// forced through anyway: the engine refuses
	tp.do(func(d *Doc) {
		pastInputDelay(d)
		d.ds.notifyActivation()
		d.ds.ipageRun(url.Values{"op": {"eval"}, "src": {"1+1"}}, false, nil)
	})
	waitText(t, tp, "refusal", "JavaScript is disabled for this page")
}

func TestInspectNetwork(t *testing.T) {
	target := loadPage(t, `<title>Net</title>`)
	now := time.Now()
	f := &fakeInspect{page: target.Page, reqs: []InspectRequest{
		{ID: 1, Start: now, Done: true, Duration: 120 * time.Millisecond, Method: "GET", URL: "https://site.test/", Dest: "document", Status: 200, Size: 2048,
			RespHeaders: http.Header{"Content-Type": {"text/html"}, "X-Evil": {"<b>bold</b>"}}, ReqHeaders: http.Header{"Accept": {"*/*"}}},
		{ID: 2, Start: now, Done: true, Method: "GET", URL: "https://ads.test/ad.js", Dest: "script", Err: "net::ERR_BLOCKED_BY_CLIENT", Blocked: true},
		{ID: 3, Start: now, Done: true, Method: "POST", URL: "https://site.test/api", Dest: "fetch", Status: 500, Size: 10},
		{ID: 4, Start: now, Method: "GET", URL: "https://site.test/slow.png", Dest: "image"},
	}}
	tp := newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1")
	waitText(t, tp, "snapshot", "Net")
	ipAct(tp, formWith("op", "view"), nil, "view=network")
	waitText(t, tp, "network view", "4 requests")
	text := docText(tp)
	for _, want := range []string{"https://ads.test/ad.js", "Blocked by the content blocker", "1 blocked", "1 failed", "pending", "2.0 kB", "120 ms", "500"} {
		if !strings.Contains(text, want) {
			t.Errorf("network view lacks %q:\n%s", want, text)
		}
	}
	// failed-only filter
	ipChange(tp, formWith("op", "filter"), "failed", "on")
	waitText(t, tp, "filtered", "https://site.test/api")
	if text := docText(tp); strings.Contains(text, "slow.png") {
		t.Errorf("failed filter shows a pending request: %s", text)
	}
	// details with headers as text
	ipAct(tp, formWith("op", "req"), nil, "req=3")
	ipChange(tp, formWith("op", "filter"), "failed", "")
	ipAct(tp, formWith("op", "req"), nil, "req=1")
	waitText(t, tp, "details", "Response headers")
	if text := docText(tp); !strings.Contains(text, "<b>bold</b>") || !strings.Contains(text, "Accept") {
		t.Errorf("details lack headers: %s", text)
	}
	if hasElement(tp, func(n *dom.Node) bool { return n.IsHTMLElement("b") }) {
		t.Error("a header became markup")
	}
	if !strings.Contains(tp.url(), "req=1") {
		t.Errorf("details not in the URL: %s", tp.url())
	}
}

func TestInspectElement(t *testing.T) {
	target := loadPage(t, `<title>El</title><div id=d class="a b" title="t<i>" style="margin:5px;padding:3px;border:2px solid;width:100px;height:20px">x<span id=s>c</span><em>e</em></div>`)
	var ref string
	target.do(func(d *Doc) { ref = d.AgentRef(d.Document().GetElementByID("d")) })
	f := &fakeInspect{page: target.Page}
	tp := newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1&view=element&el="+ref)
	waitText(t, tp, "element", "div#d.a.b")
	text := docText(tp)
	for _, want := range []string{"html", "body", "span#s", "em", "title", "t<i>", "Box model", "100 × 20", "display", "block", "margin"} {
		if !strings.Contains(text, want) {
			t.Errorf("element view lacks %q:\n%s", want, text)
		}
	}
	if hasElement(tp, func(n *dom.Node) bool { return n.IsHTMLElement("i") }) {
		t.Error("an attribute value became markup")
	}
	// all properties
	ipChange(tp, formWith("op", "filter"), "all", "on")
	waitText(t, tp, "all properties", "text-transform")
	// a child selects it
	ipAct(tp, formWith("op", "sel"), nil, "el="+childRef(t, target, "s"))
	waitText(t, tp, "child", "span#s")
	if u := tp.url(); !strings.Contains(u, "el=") || strings.Contains(u, "el="+ref+"&") {
		t.Errorf("selection not in the URL: %s", u)
	}
	// find by selector
	ipAct(tp, formWith("op", "find"), map[string]string{"sel": "em"}, "")
	tp.waitFor("found", func(d *Doc) bool {
		return strings.Contains(d.URL(), "el=") && strings.Contains(d.Document().Body().TextContent(), "No child elements")
	})
	ipAct(tp, formWith("op", "find"), map[string]string{"sel": "[[["}, "")
	tp.waitFor("invalid selector", func(d *Doc) bool { return strings.Contains(toastTextIn(d), "Invalid selector") })
	// the element goes away
	target.Eval(`document.getElementById('d').remove()`)
	target.idle()
	waitText(t, tp, "removed", "no longer in the page")
}

func childRef(t *testing.T, tp *testPage, id string) string {
	var ref string
	tp.do(func(d *Doc) { ref = d.AgentRef(d.Document().GetElementByID(id)) })
	return ref
}

func toastTextIn(d *Doc) string {
	if t := d.Document().GetElementByID("toast"); t != nil {
		return t.TextContent()
	}
	return ""
}

func TestInspectProblems(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load("about:inspect?tab=t1")
	if !strings.Contains(docText(tp), "not available in this window") {
		t.Errorf("no host: %s", docText(tp))
	}
	tp = newInspectPage(t, fakeInspectHost{}, "tab=gone")
	if !strings.Contains(docText(tp), "inspected tab was closed") {
		t.Errorf("unknown tab: %s", docText(tp))
	}
	tp = newInspectPage(t, fakeInspectHost{}, "")
	if !strings.Contains(docText(tp), "press F12") {
		t.Errorf("no tab: %s", docText(tp))
	}
	// internal pages are not inspectable
	internal := newTestPage(t, false)
	internal.load("about:history")
	f := &fakeInspect{page: internal.Page}
	tp = newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1")
	waitText(t, tp, "internal", "Internal browser pages cannot be inspected")
	// web content cannot open the console
	from, _ := url.Parse("https://evil.test/")
	to, _ := url.Parse("about:inspect?tab=t1")
	if navigationAllowed(from, to, true) == nil {
		t.Error("a web page may navigate to about:inspect")
	}
	if subresourceAllowed(from, to) == nil {
		t.Error("a web page may frame about:inspect")
	}
}

func TestContextInspect(t *testing.T) {
	tp := loadPage(t, `<p id=p>text <b id=b>bold</b></p>`)
	tp.do(func(d *Doc) {
		ctxMenuSeq++
		d.ds.ctxMenu = ctxMenuState{id: ctxMenuSeq, target: d.Document().GetElementByID("b").FirstChild}
	})
	id := ctxMenuSeq
	got := make(chan string, 1)
	tp.ContextInspect(id, func(ref string) { got <- ref })
	ref := <-got
	var n *dom.Node
	tp.do(func(d *Doc) { n, _ = d.AgentResolve(ref) })
	if n == nil || n.GetAttr("id") != "b" {
		t.Fatalf("ContextInspect ref %q resolves to %v", ref, n)
	}
	tp.ContextInspect(id+100, func(ref string) { got <- ref })
	if ref := <-got; ref != "" {
		t.Errorf("stale menu gave %q", ref)
	}
}

func TestInspectText(t *testing.T) {
	cases := map[string]string{
		"a\nb\tc":               "a\nb\tc",
		"x\u202ey\u2066z":       "xyz",
		"\x1b[0m\r\x00ok":       "[0mok",
		"bad\xffutf8":           "bad\uFFFDutf8",
		strings.Repeat("é", 10): strings.Repeat("é", 10),
	}
	for in, want := range cases {
		if got := inspectText(in, 0); got != want {
			t.Errorf("inspectText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := inspectText(strings.Repeat("é", 10), 5); got != "éé…" {
		t.Errorf("cut %q", got)
	}
	if u := inspectURL(url.Values{"tab": {"a b"}, "view": {"console"}, "failed": {"", "1"}, "src": {"x"}}); u != "about:inspect?tab=a+b&failed=1" {
		t.Errorf("inspectURL %q", u)
	}
}

func FuzzInspectText(f *testing.F) {
	f.Add("a\nb", 0)
	f.Add("\u202e\x1b[31m\xff", 3)
	f.Fuzz(func(t *testing.T, s string, max int) {
		max %= 1 << 16
		got := inspectText(s, max)
		if !utf8.ValidString(got) {
			t.Fatalf("invalid UTF-8 from %q", s)
		}
		for _, r := range got {
			if r < 0x20 && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 || agentBidiControl(r) {
				t.Fatalf("%q kept %U", s, r)
			}
		}
		// an invalid byte becomes U+FFFD (3 bytes)
		if max > 0 && len(got) > 3*max+len("…") {
			t.Fatalf("len %d > %d", len(got), max)
		}
	})
}

// TestInspectScreenshots saves about:inspect's views, light and dark,
// when BROWSERGO_PAGES_SHOT names a directory.
func TestInspectScreenshots(t *testing.T) {
	dir := os.Getenv("BROWSERGO_PAGES_SHOT")
	if dir == "" {
		t.Skip("BROWSERGO_PAGES_SHOT not set")
	}
	target := loadPage(t, `<title>Example shop</title><main id=main class="page wide"><h1 style="margin:12px;padding:4px 8px;border:1px solid">Deals</h1><p>x</p></main>`)
	var ref string
	target.do(func(d *Doc) { ref = d.AgentRef(d.Document().GetElementByID("main").FirstChild) })
	now := time.Now()
	f := &fakeInspect{page: target.Page, reqs: []InspectRequest{
		{ID: 1, Start: now, Done: true, Duration: 182 * time.Millisecond, Method: "GET", URL: "https://shop.example/deals", Dest: "document", Status: 200, Size: 48213},
		{ID: 2, Start: now, Done: true, Duration: 40 * time.Millisecond, Method: "GET", URL: "https://shop.example/app.css", Dest: "style", Status: 200, Size: 12011, FromCache: true},
		{ID: 3, Start: now, Done: true, Method: "GET", URL: "https://tracker.example/pixel.js", Dest: "script", Err: "net::ERR_BLOCKED_BY_CLIENT", Blocked: true},
		{ID: 4, Start: now, Done: true, Duration: 95 * time.Millisecond, Method: "POST", URL: "https://shop.example/api/cart", Dest: "fetch", Status: 503, Size: 120},
		{ID: 5, Start: now, Method: "GET", URL: "https://cdn.example/hero.avif", Dest: "image"},
	}}
	f.log("log", "app started, build 2026.12.23", false)
	f.log("warn", "deprecated API: document.write", false)
	f.log("error", "Refused to display 'https://pay.example/' in a frame because it set X-Frame-Options or a Content Security Policy frame-ancestors directive that does not allow it.", false)
	f.log("error", "Uncaught TypeError: cart.items is undefined\n    at render (https://shop.example/app.js:120:14)\n    at https://shop.example/app.js:300:3", true)
	for _, dark := range []bool{false, true} {
		sfx := ".png"
		if dark {
			sfx = "-dark.png"
		}
		tp := newTestPage(t, false, func(c *Config) {
			c.Inspect = fakeInspectHost{"t1": f}
			c.Width, c.Height, c.PrefersDark = 1000, 640, dark
		})
		shot := func(name string) {
			time.Sleep(200 * time.Millisecond)
			tp.idle()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			img, err := tp.Screenshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out, err := os.Create(filepath.Join(dir, name+sfx))
			if err != nil {
				t.Fatal(err)
			}
			png.Encode(out, img)
			out.Close()
		}
		tp.load("about:inspect?tab=t1")
		waitText(t, tp, "snapshot", "Example shop")
		ipAct(tp, formWith("op", "eval"), map[string]string{"src": "document.querySelectorAll('p').length"}, "")
		waitText(t, tp, "result", "‹ 1")
		shot("inspect-console")
		tp.load("about:inspect?tab=t1&view=network&req=4")
		waitText(t, tp, "network", "Example shop")
		shot("inspect-network")
		tp.load("about:inspect?tab=t1&view=element&el=" + ref)
		waitText(t, tp, "element", "Box model")
		shot("inspect-element")
	}
}
