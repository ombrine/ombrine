package engine

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/platform"
)

// logRecorder collects console output.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (l *logRecorder) add(level, msg string) {
	l.mu.Lock()
	l.lines = append(l.lines, level+" "+msg)
	l.mu.Unlock()
}

func (l *logRecorder) get(prefix string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.lines {
		if strings.HasPrefix(s, prefix) {
			out = append(out, strings.TrimPrefix(s, prefix))
		}
	}
	return out
}

func (l *logRecorder) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, x := range l.lines {
		if x == s {
			return true
		}
	}
	return false
}

type testPage struct {
	*Page
	t    *testing.T
	logs *logRecorder
	tabs []string
	mu   sync.Mutex
}

// newTestPage creates a page; js selects the stub script window.
func newTestPage(t *testing.T, js bool, mod ...func(*Config)) *testPage {
	t.Helper()
	tp := &testPage{t: t, logs: &logRecorder{}}
	if js {
		old := windowFactory
		windowFactory = newStubWindow
		t.Cleanup(func() { windowFactory = old })
	}
	cfg := Config{Width: 800, Height: 600, ScriptingEnabled: js, OnConsole: tp.logs.add,
		ScriptTimeLimit: 5 * time.Second * raceSlowdown,
		OnOpenTab:       func(u string) { tp.mu.Lock(); tp.tabs = append(tp.tabs, u); tp.mu.Unlock() },
		OnFrame:         func(*image.RGBA, image.Rectangle) {},
	}
	for _, m := range mod {
		m(&cfg)
	}
	tp.Page = NewPage(cfg)
	t.Cleanup(tp.Close)
	return tp
}

func (tp *testPage) load(u string) {
	tp.t.Helper()
	tp.Navigate(u)
	tp.idle()
}

// testTimeout bounds testPage waits; scaled under the race detector (a
// single Do may do many full paints, e.g. TestTileCachePixelEquality).
// Generous: waits end as soon as their condition holds, and a loaded
// machine (go test ./... runs many packages at once) can stall a page
// for seconds.
const testTimeout = 30 * time.Second * raceSlowdown

func (tp *testPage) idle() {
	tp.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := tp.WaitIdle(ctx); err != nil {
		var st string
		tp.Do(context.Background(), func(d *Doc) { st = d.DebugState() })
		tp.t.Fatalf("page not idle: %v (%s)", err, st)
	}
}

func (tp *testPage) do(fn func(d *Doc)) {
	tp.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if !tp.Do(ctx, fn) {
		tp.t.Fatal("Do failed")
	}
}

func (tp *testPage) url() string {
	var u string
	tp.do(func(d *Doc) { u = d.URL() })
	return u
}

// waitFor polls cond (evaluated on the loop) until it holds.
func (tp *testPage) waitFor(what string, cond func(d *Doc) bool) {
	tp.t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		ok := false
		tp.do(func(d *Doc) { ok = cond(d) })
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	tp.t.Fatalf("timeout waiting for %s; logs: %v", what, tp.logs.get(""))
}

// center returns the device-pixel center of the element with id.
func (tp *testPage) center(id string) (int, int) {
	tp.t.Helper()
	var x, y int
	found := false
	tp.do(func(d *Doc) {
		n := d.Document().GetElementByID(id)
		if n == nil {
			return
		}
		bb, ok := d.Layout().BorderBox(n)
		if !ok {
			return
		}
		sx, sy := d.Scroll()
		x, y = int(bb.Min.X+bb.W()/2-sx), int(bb.Min.Y+bb.H()/2-sy)
		found = true
	})
	if !found {
		tp.t.Fatalf("element #%s has no box", id)
	}
	return x, y
}

func (tp *testPage) click(id string) {
	tp.t.Helper()
	x, y := tp.center(id)
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func (tp *testPage) typeText(s string) {
	for _, r := range s {
		k := string(r)
		tp.SendInput(platform.KeyEvent{Key: k, Text: k, Down: true})
		tp.SendInput(platform.KeyEvent{Key: k, Down: false})
	}
}

func (tp *testPage) key(k string, mods platform.Mods) {
	tp.SendInput(platform.KeyEvent{Key: k, Mods: mods, Down: true})
	tp.SendInput(platform.KeyEvent{Key: k, Mods: mods, Down: false})
}

// server serves a map of path -> (content type, body); entries with a
// "delay:" prefix in the body sleep first.
type server struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string
	body map[string]string
}

func newServer(t *testing.T, pages map[string]string) *server {
	s := &server{body: map[string]string{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Method+" "+r.URL.RequestURI())
		s.body[r.URL.Path] = string(b)
		s.mu.Unlock()
		if r.URL.Path == "/echo" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<title>echo</title><pre id=out>%s %s %s</pre>", r.Method, r.URL.RawQuery, b)
			return
		}
		if r.URL.Path == "/img.png" {
			img := image.NewRGBA(image.Rect(0, 0, 20, 10))
			for i := range img.Pix {
				img.Pix[i] = 200
			}
			w.Header().Set("Content-Type", "image/png")
			png.Encode(w, img)
			return
		}
		c, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct := "text/html"
		if strings.HasSuffix(r.URL.Path, ".js") {
			ct = "text/javascript"
		} else if strings.HasSuffix(r.URL.Path, ".css") {
			ct = "text/css"
		}
		if strings.HasPrefix(c, "delay:") {
			nl := strings.IndexByte(c, '\n')
			d, _ := time.ParseDuration(c[6:nl])
			c = c[nl+1:]
			time.Sleep(d)
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, c)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

// ---------------------------------------------------------------------------

func TestNavigationAndHistory(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<title>A</title><a id=l href="/b">to b</a>`,
		"/b": `<title>B</title><p>b</p><a id=frag href="#sec">frag</a><div style="height:3000px"></div><h2 id=sec>Sec</h2>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/a")
	if got := tp.url(); got != s.URL+"/a" {
		t.Fatalf("url %q", got)
	}
	tp.click("l")
	tp.waitFor("navigation to /b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.Loaded() })
	tp.idle()
	// fragment navigation: no reload, scroll moves
	tp.click("frag")
	tp.waitFor("fragment", func(d *Doc) bool { _, y := d.Scroll(); return strings.HasSuffix(d.URL(), "/b#sec") && y > 1000 })
	nreq := len(s.requests())
	tp.Back()
	tp.waitFor("back to /b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") })
	if len(s.requests()) != nreq {
		t.Errorf("fragment back reloaded the page")
	}
	tp.Back()
	tp.waitFor("back to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") && d.Loaded() })
	tp.Forward()
	tp.waitFor("forward to /b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.Loaded() })
	tp.do(func(d *Doc) {
		n, idx := d.HistoryLen()
		if n != 3 || idx != 1 {
			t.Errorf("history %d %d", n, idx)
		}
	})
	tp.Reload()
	tp.waitFor("reload", func(d *Doc) bool { return d.Loaded() })
}

// TestSameURLNavigationReplaces: navigating to the active document's URL
// (location.href = location.href, a consent banner's "Reject" reload)
// reloads without adding a session history entry, so Back does not land
// on the same page again (HTML navigate: historyHandling "replace").
func TestSameURLNavigationReplaces(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<title>A</title><a id=l href="/b">to b</a>`,
		"/b": `<title>B</title><button id=same onclick="location.href = location.href">same</button><a id=self href="/b">self</a><a id=c href="/c">c</a><a id=frag href="#x">x</a><p id=x>x</p>`,
		"/c": `<title>C</title>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.click("l")
	tp.waitFor("navigation to /b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.Loaded() })
	tp.idle()
	hist := func(want int) {
		t.Helper()
		tp.do(func(d *Doc) {
			if n, idx := d.HistoryLen(); n != want || idx != want-1 {
				t.Errorf("history %d %d, want %d %d", n, idx, want, want-1)
			}
		})
	}
	hist(2)
	for _, id := range []string{"same", "self"} {
		nreq := len(s.requests())
		tp.click(id)
		tp.waitFor("reload of /b by "+id, func(d *Doc) bool { return len(s.requests()) > nreq && d.Loaded() })
		tp.idle()
		hist(2)
	}
	// a fragment navigation adds an entry once; to the same fragment again
	// it replaces
	for range 2 {
		tp.click("frag")
		tp.waitFor("fragment", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b#x") })
		tp.idle()
		hist(3)
	}
	tp.click("c")
	tp.waitFor("navigation to /c", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/c") && d.Loaded() })
	hist(4)
	tp.Back()
	tp.waitFor("back to /b#x", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b#x") && d.Loaded() })
	tp.Back()
	tp.waitFor("back to /b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.Loaded() })
	tp.Back()
	tp.waitFor("back to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") && d.Loaded() })
}

func TestErrorPages(t *testing.T) {
	s := newServer(t, map[string]string{})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/missing")
	var txt string
	tp.do(func(d *Doc) { txt = d.Document().Body().TextContent() })
	if !strings.Contains(txt, "404") && !strings.Contains(strings.ToLower(txt), "not found") {
		t.Errorf("404 body not shown: %q", txt)
	}
	tp.load("http://127.0.0.1:1/")
	tp.do(func(d *Doc) { txt = d.Document().Title() })
	if txt == "" {
		t.Errorf("no error page title")
	}
}

func TestScriptOrdering(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><html><head>
<script>console.log("inline1")</script>
<script src="/slow.js"></script>
<script>console.log("inline2")</script>
<script defer src="/d1.js"></script>
<script async src="/async.js"></script>
<script type="module">console.log("module-inline")</script>
<script defer src="/d2.js"></script>
<script nomodule>console.log("nomodule")</script>
<script type="text/plain">console.log("plain")</script>
</head><body><script>console.log("body")</script></body></html>`,
		"/slow.js":  "delay:150ms\nconsole.log('slow-ext')",
		"/d1.js":    "delay:100ms\nconsole.log('defer1')",
		"/d2.js":    "console.log('defer2')",
		"/async.js": "console.log('async')",
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	got := tp.logs.get("log ")
	var noAsync []string
	for _, g := range got {
		if g != "async" {
			noAsync = append(noAsync, g)
		}
	}
	want := []string{"inline1", "slow-ext", "inline2", "body", "defer1", "module-inline", "defer2"}
	if strings.Join(noAsync, ",") != strings.Join(want, ",") {
		t.Fatalf("order %v, want %v", got, want)
	}
	if !tp.logs.has("log async") {
		t.Errorf("async script did not run")
	}
	ev := tp.logs.get("event ")
	dcl, load := -1, -1
	for i, e := range ev {
		if e == "DOMContentLoaded" {
			dcl = i
		}
		if e == "load" {
			load = i
		}
	}
	if dcl < 0 || load < dcl {
		t.Errorf("lifecycle events %v", ev)
	}
}

func TestDocumentWrite(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body><script>document.write('<p id="w">written</p><script>console.log("nested")<\/script>')</script><p id="after">after</p></body>`,
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		w := d.Document().GetElementByID("w")
		a := d.Document().GetElementByID("after")
		if w == nil || a == nil || w.TextContent() != "written" {
			t.Fatalf("document.write output missing")
		}
		if !w.Precedes(a) {
			t.Errorf("written content not before following markup")
		}
	})
	if !tp.logs.has("log nested") {
		t.Errorf("script written by document.write did not run: %v", tp.logs.get(""))
	}
}

func TestDynamicScriptsAndStyles(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p":      `<body><div id=box>box</div></body>`,
		"/dyn.js": "console.log('dynamic-external')",
		"/s.css":  "#box { width: 123px; display:block }",
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		doc := d.Document()
		sc := doc.CreateElement("script")
		sc.SetTextContent("console.log('dynamic-inline')")
		doc.Body().AppendChild(sc)
		ext := doc.CreateElement("script")
		ext.SetAttribute("src", "/dyn.js")
		doc.Body().AppendChild(ext)
		link := doc.CreateElement("link")
		link.SetAttribute("rel", "stylesheet")
		link.SetAttribute("href", "/s.css")
		doc.Head().AppendChild(link)
		st := doc.CreateElement("style")
		st.SetTextContent("#box { height: 77px }")
		doc.Head().AppendChild(st)
	})
	if !tp.logs.has("log dynamic-inline") {
		t.Errorf("inline dynamic script did not run synchronously")
	}
	tp.waitFor("dynamic external script", func(d *Doc) bool { return tp.logs.has("log dynamic-external") })
	tp.waitFor("dynamic stylesheet", func(d *Doc) bool {
		bb, ok := d.Layout().BorderBox(d.Document().GetElementByID("box"))
		return ok && bb.W() == 123 && bb.H() == 77
	})
	if !tp.logs.has("event load:link") {
		t.Errorf("no load event on link: %v", tp.logs.get("event"))
	}
}

func TestImportsAndMedia(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p":         `<link rel=stylesheet href="/a.css"><link rel=stylesheet media="print" href="/print.css"><style>@import "/c.css";</style><div id=x></div><div id=y></div>`,
		"/a.css":     `@import url(b.css); #x { height: 10px }`,
		"/b.css":     `#x { width: 55px; display:block }`,
		"/c.css":     `#y { width: 66px; display:block; height:5px }`,
		"/print.css": `#x { width: 999px !important }`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("x"))
		if bb.W() != 55 || bb.H() != 10 {
			t.Errorf("x box %v", bb)
		}
		bb, _ = d.Layout().BorderBox(d.Document().GetElementByID("y"))
		if bb.W() != 66 {
			t.Errorf("y box %v", bb)
		}
	})
}

func TestImageLoadEvents(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<img id=ok src="/img.png"><img id=bad src="/nope.png"><img id=ss srcset="/img.png?1x 1x, /img.png?2x 2x">`,
	})
	tp := newTestPage(t, true, func(c *Config) { c.DPR = 2; c.Width = 1600; c.Height = 1200 })
	tp.load(s.URL + "/p")
	if !tp.logs.has("event load:img#ok") || !tp.logs.has("event error:img#bad") || !tp.logs.has("event load:img#ss") {
		t.Fatalf("events: %v", tp.logs.get("event"))
	}
	found := false
	for _, r := range s.requests() {
		if strings.Contains(r, "/img.png?2x") {
			found = true
		}
		if strings.Contains(r, "?1x") {
			t.Errorf("1x candidate fetched at DPR 2")
		}
	}
	if !found {
		t.Errorf("2x srcset candidate not fetched: %v", s.requests())
	}
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("ok"))
		if bb.W() != 20 || bb.H() != 10 {
			t.Errorf("image box %v", bb)
		}
		// load event before the window load event
		ev := tp.logs.get("event ")
		il, wl := -1, -1
		for i, e := range ev {
			if e == "load:img#ok" {
				il = i
			}
			if e == "load" {
				wl = i
			}
		}
		if il > wl {
			t.Errorf("img load after window load: %v", ev)
		}
	})
	// dynamic image
	tp.do(func(d *Doc) {
		img := d.Document().CreateElement("img")
		img.SetAttribute("id", "dyn")
		img.SetAttribute("src", "/img.png?dyn")
		d.Document().Body().AppendChild(img)
	})
	tp.waitFor("dynamic img load", func(d *Doc) bool { return tp.logs.has("event load:img#dyn") })
}

func TestFormSubmitGET(t *testing.T) {
	s := newServer(t, map[string]string{
		"/f": `<form action="/echo" method="get"><input name="q" value="a b&c"><input type=checkbox name=c checked><input type=checkbox name=d><select name=s><option>x<option selected>y</select><input type=submit id=go name=go value=Go></form>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/f")
	tp.click("go")
	tp.waitFor("echo", func(d *Doc) bool { return strings.Contains(d.URL(), "/echo") && d.Loaded() })
	u := tp.url()
	if !strings.HasSuffix(u, "/echo?q=a+b%26c&c=on&s=y&go=Go") {
		t.Errorf("GET url %q", u)
	}
}

func TestFormSubmitPOST(t *testing.T) {
	s := newServer(t, map[string]string{
		"/f": `<form action="/echo" method="post"><input id=name name="name"><textarea name=t>l1
l2</textarea><input type=radio name=r value=1><input type=radio name=r value=2 checked><button id=b>Send</button></form>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/f")
	tp.click("name")
	tp.typeText("Bob")
	tp.key("Enter", 0)
	tp.waitFor("echo", func(d *Doc) bool { return strings.Contains(d.URL(), "/echo") && d.Loaded() })
	s.mu.Lock()
	body := s.body["/echo"]
	s.mu.Unlock()
	if body != "name=Bob&t=l1%0D%0Al2&r=2" {
		t.Errorf("POST body %q", body)
	}
	found := false
	for _, r := range s.requests() {
		if r == "POST /echo" {
			found = true
		}
	}
	if !found {
		t.Errorf("no POST: %v", s.requests())
	}
}

func TestTypingInput(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<input id=i value="ab"><textarea id=ta></textarea><input id=cb type=checkbox><label id=lab for=cb>label</label>`,
	})
	clip := &memClipboard{}
	tp := newTestPage(t, true, func(c *Config) { c.Clipboard = clip })
	tp.load(s.URL + "/p")
	tp.click("i")
	tp.key("End", 0)
	tp.typeText("cd")
	tp.key("ArrowLeft", 0)
	tp.key("Backspace", 0)
	tp.key("Home", 0)
	tp.typeText("X")
	tp.key("a", primaryMod())
	tp.key("c", primaryMod())
	tp.waitFor("value", func(d *Doc) bool { return d.Document().GetElementByID("i").Value() == "Xabd" })
	if clip.s != "Xabd" {
		t.Errorf("clipboard %q", clip.s)
	}
	n := 0
	for _, e := range tp.logs.get("event ") {
		if e == "input:input#i" {
			n++
		}
	}
	if n != 4 {
		t.Errorf("input events %d %v", n, tp.logs.get("event"))
	}
	// change on blur
	tp.click("ta")
	tp.typeText("hi")
	tp.key("Enter", 0)
	tp.typeText("x")
	tp.waitFor("textarea", func(d *Doc) bool { return d.Document().GetElementByID("ta").Value() == "hi\nx" })
	if !tp.logs.has("event change:input#i") {
		t.Errorf("no change event: %v", tp.logs.get("event"))
	}
	// label toggles the checkbox
	tp.click("lab")
	tp.waitFor("checkbox", func(d *Doc) bool { return d.Document().GetElementByID("cb").Checked() })
	// Tab focus navigation
	tp.key("Tab", platform.ModShift)
	tp.waitFor("focus", func(d *Doc) bool { return d.Document().Focused() == d.Document().GetElementByID("ta") })
}

type memClipboard struct{ s string }

func (m *memClipboard) ReadClipboard() (string, error) { return m.s, nil }
func (m *memClipboard) WriteClipboard(s string) error  { m.s = s; return nil }

func TestLinkTargetBlankAndMiddleClick(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<a id=a href="/x" target=_blank>x</a> <a id=b href="/y">y</a>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.click("a")
	x, y := tp.center("b")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonMiddle, Buttons: 4})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonMiddle})
	tp.waitFor("tabs", func(d *Doc) bool {
		tp.mu.Lock()
		defer tp.mu.Unlock()
		return len(tp.tabs) == 2
	})
	if !strings.HasSuffix(tp.tabs[0], "/x") || !strings.HasSuffix(tp.tabs[1], "/y") {
		t.Errorf("tabs %v", tp.tabs)
	}
	if !strings.HasSuffix(tp.url(), "/p") {
		t.Errorf("page navigated")
	}
}

func TestRunawayScript(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<script>console.log("before")</script><script>while(true){}</script><script>console.log("after"); setTimeout(function(){console.log("timer")}, 10)</script>`,
	})
	tp := newTestPage(t, true, func(c *Config) { c.ScriptTimeLimit = 300 * time.Millisecond })
	start := time.Now()
	tp.load(s.URL + "/p")
	tp.waitFor("timer after runaway", func(d *Doc) bool { return tp.logs.has("log timer") })
	if !tp.logs.has("log after") {
		t.Errorf("later script did not run")
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	// still responsive to input
	tp.Eval("console.log('alive')")
	tp.waitFor("alive", func(d *Doc) bool { return tp.logs.has("log alive") })
}

func TestTimersOrderAndRAF(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<script>
setTimeout(function(){console.log("t30")}, 30);
setTimeout(function(){console.log("t10")}, 10);
setTimeout(function(){console.log("t0a")}, 0);
setTimeout(function(){console.log("t0b")}, 0);
Promise.resolve().then(function(){console.log("micro")});
requestAnimationFrame(function(ts){console.log("raf " + (typeof ts))});
console.log("sync");
</script>`,
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	tp.waitFor("t30", func(d *Doc) bool { return tp.logs.has("log t30") })
	var order []string
	for _, l := range tp.logs.get("log ") {
		if l != "raf number" {
			order = append(order, l)
		}
	}
	if strings.Join(order, ",") != "sync,micro,t0a,t0b,t10,t30" {
		t.Errorf("order %v", order)
	}
	tp.waitFor("raf", func(d *Doc) bool { return tp.logs.has("log raf number") })
}

func TestScrollingAndKeyboard(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body style="margin:0"><div style="height:5000px">tall</div>
<div id=sc style="overflow:auto;height:100px;width:200px;position:absolute;top:0;left:0"><div style="height:1000px">inner</div></div></body>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 120})
	tp.waitFor("wheel scroll", func(d *Doc) bool { _, y := d.Scroll(); return y == 120 })
	tp.key("End", 0)
	tp.waitFor("End", func(d *Doc) bool { _, y := d.Scroll(); return y == 5000-600 })
	tp.key("Home", 0)
	tp.waitFor("Home", func(d *Doc) bool { _, y := d.Scroll(); return y == 0 })
	// wheel over the scrollable element scrolls it, not the viewport
	tp.SendInput(platform.WheelEvent{X: 50, Y: 50, DY: 80})
	tp.waitFor("element scroll", func(d *Doc) bool {
		x, y := d.Layout().ScrollPosition(d.Document().GetElementByID("sc"))
		return x == 0 && y == 80
	})
	tp.key("PageDown", 0)
	tp.waitFor("PageDown", func(d *Doc) bool { _, y := d.Scroll(); return y > 400 && y < 600 })
	// drag the viewport scrollbar thumb to the bottom
	tp.key("Home", 0)
	tp.waitFor("Home", func(d *Doc) bool { _, y := d.Scroll(); return y == 0 })
	tp.SendInput(platform.MouseEvent{X: 796, Y: 20, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 796, Y: 900, Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 796, Y: 900, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("scrollbar drag", func(d *Doc) bool { _, y := d.Scroll(); return y == 5000-600 })
}

func TestSelectKeyboardAndPopup(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<select id=s><option>one<option>two<option disabled>three<option>four</select>`,
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	tp.click("s") // opens popup
	tp.key("ArrowDown", 0)
	tp.key("Enter", 0)
	tp.waitFor("select two", func(d *Doc) bool { return d.Document().GetElementByID("s").SelectedIndex() == 1 })
	tp.key("ArrowDown", 0) // closed select: cycles, skipping disabled
	tp.waitFor("select four", func(d *Doc) bool { return d.Document().GetElementByID("s").SelectedIndex() == 3 })
	if !tp.logs.has("event change:select#s") {
		t.Errorf("no change event")
	}
}

func TestRenderFrameAndHover(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<style>body{margin:0} #a{width:100px;height:100px;background:rgb(255,0,0)} #a:hover{background:rgb(0,0,255)}</style><div id=a></div><a id=l href="/zz" style="display:block;cursor:pointer">link</a>`,
	})
	var mu sync.Mutex
	var last color.RGBA
	var status string
	var cursor platform.Cursor
	tp := newTestPage(t, false, func(c *Config) {
		c.OnFrame = func(img *image.RGBA, dirty image.Rectangle) {
			mu.Lock()
			last = img.RGBAAt(50, 50)
			mu.Unlock()
		}
		c.OnStatus = func(s string) { mu.Lock(); status = s; mu.Unlock() }
		c.OnCursor = func(c platform.Cursor) { mu.Lock(); cursor = c; mu.Unlock() }
	})
	tp.load(s.URL + "/p")
	tp.waitFor("red frame", func(d *Doc) bool { mu.Lock(); defer mu.Unlock(); return last == color.RGBA{255, 0, 0, 255} })
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseMove})
	tp.waitFor("hover frame", func(d *Doc) bool { mu.Lock(); defer mu.Unlock(); return last == color.RGBA{0, 0, 255, 255} })
	x, y := tp.center("l")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.waitFor("status", func(d *Doc) bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.HasSuffix(status, "/zz") && cursor == platform.CursorPointer
	})
}

func TestScreenshotFull(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body style="margin:0"><div style="height:1500px;background:rgb(0,128,0)"></div></body>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	img, err := tp.ScreenshotFull(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if img.Rect.Dy() != 1500 || img.RGBAAt(10, 1400) != (color.RGBA{0, 128, 0, 255}) {
		t.Errorf("full screenshot %v %v", img.Rect, img.RGBAAt(10, 1400))
	}
}

func TestNoGoroutineLeak(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p":        `<link rel=stylesheet href="/slow.css"><img src="/slowimg"><script src="/slow.js"></script>`,
		"/slow.css": "delay:2s\nbody{}",
		"/slow.js":  "delay:2s\n",
	})
	before := runtime.NumGoroutine()
	for i := 0; i < 3; i++ {
		p := NewPage(Config{Width: 300, Height: 200})
		p.Navigate(s.URL + "/p")
		time.Sleep(50 * time.Millisecond)
		p.Navigate("about:blank")
		time.Sleep(20 * time.Millisecond)
		p.Close()
	}
	s.CloseClientConnections()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before+2 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	buf := make([]byte, 1<<16)
	n := runtime.Stack(buf, true)
	t.Errorf("goroutines: before %d after %d\n%s", before, runtime.NumGoroutine(), buf[:n])
}

func TestPanicContained(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load("about:blank")
	tp.Page.post("dom-manipulation", func() { panic("boom") })
	tp.load("data:text/html,<p id=x>ok</p>")
	tp.do(func(d *Doc) {
		if d.Document().GetElementByID("x") == nil {
			t.Error("page dead after panic")
		}
	})
}

var _ = dom.ElementNode

func TestTLSErrorAndContentTypes(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secret") }))
	defer ts.Close()
	tp := newTestPage(t, false)
	tp.load(ts.URL)
	var title string
	tp.do(func(d *Doc) { title = d.Document().Title() })
	if title != "Secure connection failed" {
		t.Errorf("TLS error title %q", title)
	}
	tp.load("data:text/plain,hello%20<b>")
	tp.do(func(d *Doc) {
		pre := d.Document().Body().FirstElementChild()
		if pre == nil || pre.LocalName != "pre" || pre.TextContent() != "hello <b>" {
			t.Errorf("plain text page wrong")
		}
	})
	s := newServer(t, map[string]string{"/v": "<p>src</p>"})
	tp.load("view-source:" + s.URL + "/v")
	tp.do(func(d *Doc) {
		if !strings.Contains(d.Document().Body().TextContent(), "<p>src</p>") {
			t.Errorf("view-source wrong")
		}
	})
	tp.load(s.URL + "/img.png")
	tp.do(func(d *Doc) {
		if len(d.Document().Images()) != 1 {
			t.Errorf("image document has no img")
		}
	})
}

func TestStopDuringBlockingScript(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p":       `<p id=a>a</p><script src="/hang.js"></script><p id=b>b</p>`,
		"/hang.js": "delay:3s\n",
	})
	tp := newTestPage(t, true)
	tp.Navigate(s.URL + "/p")
	time.Sleep(300 * time.Millisecond) // parser now blocked on hang.js
	start := time.Now()
	tp.Stop()
	tp.waitFor("loop responsive", func(d *Doc) bool { return d.Document().GetElementByID("a") != nil })
	if time.Since(start) > 3*time.Second {
		t.Errorf("Stop took %v", time.Since(start))
	}
	s.CloseClientConnections()
}

func TestPushStateAndPopState(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<p>x</p>`})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		if err := d.ds.p.pushState("st1", "", "/q?x=1", false); err != nil {
			t.Fatal(err)
		}
		if err := d.ds.p.pushState(nil, "", "https://evil.example/", false); err == nil {
			t.Error("cross-origin pushState allowed")
		}
	})
	if !strings.HasSuffix(tp.url(), "/q?x=1") {
		t.Fatalf("url %s", tp.url())
	}
	n := len(s.requests())
	tp.Back()
	tp.waitFor("popstate", func(d *Doc) bool { return tp.logs.has("event popstate:window") })
	if !strings.HasSuffix(tp.url(), "/p") || len(s.requests()) != n {
		t.Errorf("traversal reloaded or wrong url %s", tp.url())
	}
}

func TestHostilePages(t *testing.T) {
	deep := strings.Repeat("<div>", 5000) + "x" + strings.Repeat("</div>", 5000)
	bomb := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x01\x00\x00\x00\x01\x00\x00\x08\x02\x00\x00\x00\x00\x00\x00\x00"
	s := newServer(t, map[string]string{
		"/deep":     deep,
		"/imgs":     `<img src="/bomb.png"><img src="data:image/png;base64,AAAA"><img src="/deep"><div style="background:url(/bomb.png)">x</div>`,
		"/bomb.png": bomb,
		"/css":      `<style>` + strings.Repeat("a{b:c}", 20000) + `@import "/css"; @font-face{font-family:x;src:url(/deep)}</style><p style="font-family:x">t</p>`,
		"/write":    `<script>for (var i=0;i<2000;i++) document.write("<p>"+i)</script>`,
		"/loop":     `<script>function f(){ setTimeout(f, 0) } f(); while(1){}</script><p id=ok>ok</p>`,
	})
	tp := newWebPage(t, func(c *Config) { c.ScriptTimeLimit = 200 * time.Millisecond })
	for _, p := range []string{"/deep", "/imgs", "/css", "/write", "/loop"} {
		tp.Navigate(s.URL + p)
		tp.waitFor("load "+p, func(d *Doc) bool { return strings.HasSuffix(d.URL(), p) && d.Loaded() })
		if _, err := tp.Snapshot(true); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}
