package engine

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/platform"
)

// Regression tests for the independent (Neon) review of engine/ and ui/
// (engine/TODO.md, "Independent review (Neon) findings").

// clickContinue clicks the Continue link of the form resubmission
// interstitial.
func clickContinue(t *testing.T, tp *testPage) {
	t.Helper()
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") {
				n.SetAttribute("id", "continue")
			}
			return true
		})
	})
	waitInputDelay(t, tp)
	tp.click("continue")
}

func docTitle(tp *testPage) string {
	var s string
	tp.do(func(d *Doc) { s = d.Document().Title() })
	return s
}

// TestNeonPOSTResubmitRedirectAndInitiator (finding 1): a POST that a 302
// turned into a GET leaves a GET entry (reload is a plain GET, never a
// POST of the attacker's body to the redirect target), and a confirmed
// resubmission of a cross-site POST keeps its initiator (Sec-Fetch-Site
// cross-site, no SameSite=Strict cookie) instead of becoming
// browser-initiated.
func TestNeonPOSTResubmitRedirectAndInitiator(t *testing.T) {
	var sites *reSites
	sites = newReSites(t, map[string]reRoute{
		"B/set": {fn: func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "strict", Value: "S", Path: "/", SameSite: http.SameSiteStrictMode})
			http.SetCookie(w, &http.Cookie{Name: "lax", Value: "L", Path: "/", SameSite: http.SameSiteLaxMode})
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<title>set</title>")
		}},
		"B/prg":    {body: `<title>prg</title>`},
		"B/direct": {body: `<title>direct</title>`},
		"A/start": {body: `<title>attacker</title>
<form method=post action="/bounce"><input name=cmd value=delete_all><button id=go style="width:80px;height:30px">go</button></form>
<form method=post action="{BL}/direct"><input name=cmd value=transfer><button id=go2 style="width:80px;height:30px">go2</button></form>`},
		"A/bounce": {fn: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, sites.BL+"/prg", http.StatusFound)
		}},
	})
	tp := newWebPage(t)
	tp.load(sites.BL + "/set")

	// PRG: POST /bounce -> 302 -> GET /prg
	tp.load(sites.A.URL + "/start")
	tp.click("go")
	tp.waitFor("prg", func(d *Doc) bool { return d.Document().Title() == "prg" && d.Loaded() })
	var method string
	tp.do(func(d *Doc) { method = d.ds.p.hist[d.ds.p.histIdx].method })
	if method != "" {
		t.Errorf("entry after a 302 POST->GET redirect has method %q", method)
	}
	tp.Reload()
	reSettle(tp)
	if ti := docTitle(tp); ti != "prg" {
		t.Errorf("reload of the PRG target shows %q (want a plain reload)", ti)
	}
	if got := sites.seen("B", "POST", "/prg"); len(got) != 0 {
		t.Fatalf("the redirected form body was POSTed to the redirect target: %+v", got)
	}
	if got := sites.seen("B", "GET", "/prg"); len(got) != 2 {
		t.Errorf("GET /prg requests %d, want 2", len(got))
	}

	// direct cross-site POST: reload asks, Continue resends it with the
	// original initiator
	tp.load(sites.A.URL + "/start")
	tp.click("go2")
	tp.waitFor("direct", func(d *Doc) bool { return d.Document().Title() == "direct" && d.Loaded() })
	tp.Reload()
	reSettle(tp)
	if ti := docTitle(tp); ti != "Confirm Form Resubmission" {
		t.Fatalf("reload of a POST entry shows %q", ti)
	}
	clickContinue(t, tp)
	waitUntil(t, "resubmitted", func() bool { return len(sites.seen("B", "POST", "/direct")) == 2 })
	got := sites.seen("B", "POST", "/direct")
	for i, r := range got {
		ck, sfs := r.hdr.Get("Cookie"), r.hdr.Get("Sec-Fetch-Site")
		if strings.Contains(ck, "strict=S") || sfs != "cross-site" || r.body != "cmd=transfer" {
			t.Errorf("POST %d: cookies %q, Sec-Fetch-Site %q, body %q", i, ck, sfs, r.body)
		}
	}
}

// TestNeonFullscreenReportsOrigin (finding 2): OnFullscreen carries the
// origin of the fullscreen document, not the URL the address bar shows
// for a pending browser-initiated navigation.
func TestNeonFullscreenReportsOrigin(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/fs": {body: `<title>fs</title><body style="margin:0">
<button id=b style="width:200px;height:60px" onclick="document.body.requestFullscreen()">go</button>`},
		"B/slow": {fn: func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<title>slow</title>")
		}},
	})
	var mu sync.Mutex
	var origins []string
	rec := &urlRecorder{}
	tp := newWebPage(t, rec.config, func(c *Config) {
		c.OnFullscreen = func(on bool, origin string) {
			mu.Lock()
			if on {
				origins = append(origins, origin)
			}
			mu.Unlock()
		}
	})
	tp.load(sites.A.URL + "/fs")
	slow := sites.BL + "/slow"
	tp.Navigate(slow)
	waitUntil(t, "pending URL shown", func() bool { return rec.last() == slow })
	tp.click("b")
	waitUntil(t, "fullscreen", func() bool { mu.Lock(); defer mu.Unlock(); return len(origins) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if origins[0] != sites.A.URL {
		t.Errorf("fullscreen origin %q, want %q (address bar shows %q)", origins[0], sites.A.URL, rec.last())
	}
}

// TestNeonActivationOncePerInput (finding 3): the pointerdown and
// mousedown of one click are one activation (a popup opened on
// pointerdown leaves none for mousedown); bare modifier keys and key
// auto-repeat do not activate; an ordinary key does.
func TestNeonActivationOncePerInput(t *testing.T) {
	s := newServer(t, map[string]string{
		"/": `<body style="margin:0"><button id=b style="width:200px;height:60px">x</button><script>
var b = document.getElementById('b');
b.addEventListener('pointerdown', function(){ window.open('/p1') });
b.addEventListener('mousedown', function(){ window.open('/p2') });
addEventListener('keydown', function(e){ window.open('/k-' + e.key + (e.repeat ? '-repeat' : '')) });
</script>`,
	})
	var mu sync.Mutex
	var tabs []string
	tp := newWebPage(t, func(c *Config) {
		c.OnNewTab = func(r NewTabRequest) {
			mu.Lock()
			tabs = append(tabs, r.URL[strings.LastIndex(r.URL, "/"):])
			mu.Unlock()
		}
	})
	tp.load(s.URL + "/")
	get := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), tabs...) }
	tp.click("b")
	tp.idle()
	if got := get(); len(got) != 1 || got[0] != "/p1" {
		t.Fatalf("one click opened %v, want [/p1]", got)
	}
	tp.SendInput(platform.KeyEvent{Key: "Control", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "Shift", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "Control"})
	tp.SendInput(platform.KeyEvent{Key: "Shift"})
	tp.idle()
	if got := get(); len(got) != 1 {
		t.Fatalf("modifier keys opened %v", got[1:])
	}
	tp.SendInput(platform.KeyEvent{Key: "a", Text: "a", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "a", Text: "a", Down: true, Repeat: true})
	tp.SendInput(platform.KeyEvent{Key: "a", Text: "a", Down: true, Repeat: true})
	tp.SendInput(platform.KeyEvent{Key: "a"})
	tp.idle()
	if got := get(); len(got) != 2 || got[1] != "/k-a" {
		t.Fatalf("key press + auto-repeat opened %v, want one /k-a", got[1:])
	}
}

// TestNeonHistoryBoundedAndNotFlooding (findings 4 and 5): fragment
// navigations through links are capped like every other history append,
// and history.replaceState in a loop does not flood OnHistory.
func TestNeonHistoryBoundedAndNotFlooding(t *testing.T) {
	s := newServer(t, map[string]string{
		"/": `<title>hist</title><a id=a href="#0">x</a><script>
var pad = 'A'.repeat(4096), a = document.getElementById('a');
for (var i = 0; i < 600; i++) { a.setAttribute('href', '#' + i + '_' + pad); a.click(); }
for (var i = 0; i < 5000; i++) history.replaceState(null, '', '');
document.title = 'done';
</script>`,
	})
	var mu sync.Mutex
	hist := 0
	tp := newWebPage(t, func(c *Config) {
		c.OnHistory = func(bk, fw bool) { mu.Lock(); hist++; mu.Unlock() }
	})
	tp.load(s.URL + "/")
	tp.waitFor("done", func(d *Doc) bool { return d.Document().Title() == "done" })
	var n, idx int
	tp.do(func(d *Doc) { n, idx = d.HistoryLen() })
	if n > maxHistEntries || idx != n-1 {
		t.Errorf("history length %d (index %d), cap %d", n, idx, maxHistEntries)
	}
	mu.Lock()
	defer mu.Unlock()
	if hist > 10 {
		t.Errorf("OnHistory called %d times", hist)
	}
}

// TestNeonHistoryByteBudget (finding 5): huge entries are bounded by
// bytes, not only by count; the current entry always stays.
func TestNeonHistoryByteBudget(t *testing.T) {
	old := maxHistBytes
	maxHistBytes = 1 << 20
	t.Cleanup(func() { maxHistBytes = old })
	// each pushState parses its 25 KB URL: under the race detector the
	// loop can outlast the test pages' 5 s script time limit, which cut
	// it short (a flake, not a data race)
	tp := newWebPage(t, func(c *Config) { c.ScriptTimeLimit = 5 * time.Second * raceSlowdown })
	tp.load("about:blank")
	tp.Eval(`var pad = 'B'.repeat(25 << 10); for (var i = 0; i < 150; i++) history.pushState(null, '', '#' + i + pad)`)
	tp.idle()
	tp.do(func(d *Doc) {
		p := d.ds.p
		total := 0
		for _, e := range p.hist {
			total += len(e.url.String())
		}
		if total > maxHistBytes || len(p.hist) > 45 || p.histIdx != len(p.hist)-1 || !strings.HasPrefix(p.hist[p.histIdx].url.Fragment, "149") {
			t.Errorf("history: %d entries, %d bytes, index %d, last %.20q", len(p.hist), total, p.histIdx, p.hist[p.histIdx].url.String())
		}
	})
}

// TestNeonNoDialogsWhileUnloading (finding 7): alert/confirm/prompt are
// ignored during beforeunload, pagehide and unload.
func TestNeonNoDialogsWhileUnloading(t *testing.T) {
	s := newServer(t, map[string]string{
		"/u": `<title>u</title><script>
addEventListener('beforeunload', function(){ prompt('from-beforeunload') });
addEventListener('pagehide', function(){ alert('from-pagehide') });
addEventListener('unload', function(){ confirm('from-unload') });
</script>`,
		"/next": `<title>next</title>`,
	})
	rec := &dialogRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/u")
	tp.Eval(`alert('while-live')`)
	tp.idle()
	tp.load(s.URL + "/next")
	tp.waitFor("next", func(d *Doc) bool { return d.Document().Title() == "next" })
	var msgs []string
	for _, r := range rec.list() {
		msgs = append(msgs, r.Message)
	}
	if len(msgs) != 1 || msgs[0] != "while-live" {
		t.Errorf("dialogs %v, want only [while-live]", msgs)
	}
}

// TestNeonInvalidPageNavigation (finding 8): a page navigating to an
// unparsable URL while the user's navigation is pending neither commits
// an error page with its text nor disturbs the pending navigation; a
// typed invalid URL still shows the error page.
func TestNeonInvalidPageNavigation(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a":    `<title>a</title>`,
		"/slow": "delay:1s\n<title>slow</title>",
	})
	rec := &urlRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/a")
	tp.Eval(`window.open("http://[::1/SPOOFED_TEXT", "_self")`)
	reSettle(tp)
	if u := tp.url(); u != s.URL+"/a" {
		t.Fatalf("page-initiated invalid navigation committed %q", u)
	}
	slow := s.URL + "/slow"
	tp.Navigate(slow)
	waitUntil(t, "pending", func() bool { return rec.last() == slow })
	tp.Eval(`window.open("http://[::1/SPOOFED_TEXT", "_self")`)
	time.Sleep(100 * time.Millisecond)
	if u, _ := shownState(tp); u != s.URL+"/a" {
		t.Errorf("committed %q while the user's navigation is pending", u)
	}
	tp.waitFor("slow", func(d *Doc) bool { return d.Document().Title() == "slow" && d.Loaded() })
	// the user's own invalid input: error page
	tp.Navigate("http://[::1/typed")
	tp.waitFor("error page", func(d *Doc) bool { return d.URL() == "about:error" })
}

// TestNeonPreloadDestination (finding 9): a preload is reused only for its
// own destination (a style preload of the script's URL: the script must
// not get that Sec-Fetch-Dest: style response), and markup inside
// <template>, attribute values (and other raw-text or inert elements) is
// not preloaded.
func TestNeonPreloadDestination(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/page": {body: `<!DOCTYPE html><html><head>
<template><link rel="stylesheet" href="/t.css"></template>
<textarea><script src="/ta.js"></script></textarea>
<script>/* <link rel=stylesheet href="/s.css"> */</script>
<link rel=preload as=style href="/asset">
</head><body><div title='<link rel=stylesheet href="/attr.css">'></div>
<script src="/asset"></script></body></html>`},
		"A/asset": {fn: func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Sec-Fetch-Dest") != "script" {
				w.Header().Set("Content-Type", "text/css")
				fmt.Fprint(w, "body{}")
				return
			}
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, `document.title = 'script-dest'`)
		}},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/page")
	tp.waitFor("script ran", func(d *Doc) bool { return d.Document().Title() == "script-dest" })
	var dests []string
	for _, r := range sites.seen("A", "GET", "/asset") {
		dests = append(dests, r.hdr.Get("Sec-Fetch-Dest"))
	}
	if len(dests) != 2 || dests[1] != "script" && dests[0] != "script" {
		t.Errorf("/asset fetched with destinations %v, want style (preload) and script", dests)
	}
	for _, p := range []string{"/t.css", "/ta.js", "/s.css", "/attr.css"} {
		if n := len(sites.seen("A", "", p)); n != 0 {
			t.Errorf("%s fetched %d times (inert or raw-text markup)", p, n)
		}
	}
}

// TestNeonSkipTemplateNesting: nested templates keep their contents
// inert until the outermost one ends, in linear time.
func TestNeonSkipTemplateNesting(t *testing.T) {
	tp := newTestPage(t, true)
	tp.load("about:blank")
	got := scanForTest(t, tp, `a<template>b<template><img src=/in.png></template><img src=/in2.png></template><img src=/out.png>`, 1)
	if len(got) != 1 || !strings.HasSuffix(got[0], "/out.png") {
		t.Errorf("nested: %q", got)
	}
	if got := scanForTest(t, tp, "<template><template><img src=/x.png>", 1); len(got) != 0 {
		t.Errorf("unterminated: %q", got)
	}
	big := strings.Repeat("<template>", 100000) + "</template>"
	start := time.Now()
	scanForTest(t, tp, big, 1)
	if d := time.Since(start); d > time.Second*raceSlowdown {
		t.Errorf("scan took %v", d)
	}
}

// TestNeonSameDocumentBackCancelsPending (finding 10): the user's Back to
// a same-document entry cancels the user's pending navigation.
func TestNeonSameDocumentBackCancelsPending(t *testing.T) {
	s := newServer(t, map[string]string{
		"/push": `<title>push</title><script>history.pushState(null, '', '/push2')</script>`,
		"/slow": "delay:1500ms\n<title>slow</title>",
	})
	rec := &urlRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/push")
	tp.waitFor("push2", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/push2") })
	slow := s.URL + "/slow"
	tp.Navigate(slow)
	waitUntil(t, "pending", func() bool { return rec.last() == slow })
	tp.Back()
	waitUntil(t, "address bar shows the traversed entry", func() bool { return rec.last() == s.URL+"/push" })
	time.Sleep(1700 * time.Millisecond)
	tp.idle()
	if u := tp.url(); u != s.URL+"/push" {
		t.Errorf("the cancelled navigation committed: %q", u)
	}
	if rec.last() != s.URL+"/push" {
		t.Errorf("address bar %q", rec.last())
	}
}

// TestNeonStoppedDecodeReleasesBudget (finding 11.1): a decode that
// finishes after Page.Stop returns its bytes to the image budgets.
func TestNeonStoppedDecodeReleasesBudget(t *testing.T) {
	s := newServer(t, map[string]string{"/": `<title>i</title>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	var before int64
	tp.do(func(d *Doc) { before = d.ds.p.mem.imgBytes.Load() })
	release := make(chan struct{})
	var ds *docState
	tp.do(func(d *Doc) {
		ds = d.ds
		inner := newFuture("x")
		inner.resolve(nil, nil)
		var res decoded
		fut := ds.decodeAfter(inner, func(*future) {
			<-release
			if ds.reserveImageBytes(1 << 20) {
				res = decoded{ok: true, cost: 1 << 20}
			}
		})
		ds.onDoneOr(fut, "networking", func() { t.Error("completion ran after Stop") }, func() {
			if res.cost > 0 {
				ds.releaseImageBytes(res.cost)
			}
		})
	})
	tp.Stop()
	tp.idle()
	close(release)
	waitUntil(t, "budget released", func() bool {
		var n int64
		tp.do(func(d *Doc) { n = d.ds.p.mem.imgBytes.Load() })
		return n == before
	})
}

// TestNeonSVGRasterEvictable (finding 11.2): cached SVG rasters are
// discarded by makeImageRoom like decoded bitmaps.
func TestNeonSVGRasterEvictable(t *testing.T) {
	s := newServer(t, map[string]string{"/": `<title>i</title>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.do(func(d *Doc) {
		ds := d.ds
		p := ds.p
		e := &imgEntry{url: "svg-test", rasterCost: 4 << 20}
		if !ds.reserveImageBytes(e.rasterCost) {
			t.Fatal("reserve")
		}
		e.raster = placeholderRGBA(1, 1)
		ds.images[e.url] = e
		before := p.mem.imgBytes.Load()
		need := pageImageBudget.Load() - before + 1
		if !p.makeImageRoom(need, nil) {
			t.Fatal("nothing discarded")
		}
		if e.raster != nil || e.rasterCost != 0 || p.mem.imgBytes.Load() != before-4<<20 {
			t.Errorf("raster kept: %v cost %d bytes %d", e.raster != nil, e.rasterCost, p.mem.imgBytes.Load())
		}
		delete(ds.images, e.url)
	})
}

// TestNeonErrorPagesNoScripts (finding 12): error pages and the form
// resubmission interstitial never run scripts.
func TestNeonErrorPagesNoScripts(t *testing.T) {
	s := newServer(t, map[string]string{
		"/form": `<form id=f method=post action="/do"><input name=x value=1><button id=go style="width:80px;height:30px">go</button></form>`,
		"/do":   `<title>done</title>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/form")
	tp.click("go")
	tp.waitFor("done", func(d *Doc) bool { return d.Document().Title() == "done" && d.Loaded() })
	tp.Reload()
	reSettle(tp)
	tp.do(func(d *Doc) {
		if d.Document().Title() != "Confirm Form Resubmission" {
			t.Fatalf("title %q", d.Document().Title())
		}
		if d.ds.scripting || d.Document().ScriptingEnabled {
			t.Errorf("the interstitial runs scripts")
		}
	})
	tp.Navigate("http://127.0.0.1:1/unreachable")
	tp.waitFor("error page", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/unreachable") && d.Loaded() })
	tp.do(func(d *Doc) {
		if d.ds.scripting {
			t.Errorf("the network error page runs scripts")
		}
	})
}

// TestNeonDialogKeepsOtherInterrupts (S1): an engine interrupt that
// arrives while a dialog is open (the page is closed) is not cleared with
// the time-limit interrupt that fired during the dialog, so the script
// after the dialog cannot run on forever.
func TestNeonDialogKeepsOtherInterrupts(t *testing.T) {
	s := newServer(t, map[string]string{"/": `<title>d</title><script>
setTimeout(function(){ alert('x'); for (;;) {} }, 50)</script>`})
	tp := newWebPage(t, func(c *Config) {
		c.ScriptTimeLimit = 300 * time.Millisecond
		c.OnDialog = func(kind, msg, def string) (string, bool) {
			time.Sleep(600 * time.Millisecond) // the time limit fires meanwhile
			return "", true
		}
	})
	tp.Navigate(s.URL + "/")
	waitUntil(t, "dialog open", func() bool { return tp.sec.inDialog.Load() })
	closed := make(chan struct{})
	go func() { tp.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hangs: the close interrupt was cleared after the dialog")
	}
}
