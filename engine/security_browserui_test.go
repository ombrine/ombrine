package engine

import (
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/platform"
)

// Browser-UI integrity (navui.go): address bar, page-opened tabs, form
// resubmission, JavaScript dialogs, fullscreen activation and terminal
// output escaping. docs/security-status.md items 3 and 8 and the next tier.

// urlRecorder records Config.OnURL.
type urlRecorder struct {
	mu   sync.Mutex
	urls []string
}

func (r *urlRecorder) config(c *Config) {
	c.OnURL = func(s string) { r.mu.Lock(); r.urls = append(r.urls, s); r.mu.Unlock() }
}

func (r *urlRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.urls) == 0 {
		return ""
	}
	return r.urls[len(r.urls)-1]
}

func (r *urlRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.urls)
}

// shownState returns the committed URL and the pending browser-initiated
// URL ("" if none), read on the loop.
func shownState(tp *testPage) (committed, pending string) {
	tp.do(func(d *Doc) {
		p := d.ds.p
		committed = p.urlStr
		p.mu.Lock()
		if p.nav.shownWhilePending(p.rel.snap.Load() != nil) {
			pending = p.nav.displayURL()
		}
		p.mu.Unlock()
	})
	return
}

// TestAddressBarSpoofPendingNavigation: the attacker page tries to
// replace the user's pending (slow) navigation with its own document from
// a timer and from beforeunload; the user's navigation wins and the
// address bar shows its URL while pending and after the commit.
func TestAddressBarSpoofPendingNavigation(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/evil": {body: `<title>evil</title><script>
addEventListener('beforeunload', function(){ location.href = '/evil2' });
setTimeout(function(){ location.href = '/evil' }, 250);
setTimeout(function(){ history.back() }, 300);
setTimeout(function(){ location.reload() }, 350);
</script>`},
		"A/evil2": {body: `<title>evil2</title>`},
		"B/bank": {fn: func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(700 * time.Millisecond)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<title>bank</title>bank`)
		}},
	})
	rec := &urlRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(sites.A.URL + "/evil")
	bank := sites.B.URL + "/bank"
	tp.Navigate(bank)
	waitUntil(t, "pending URL shown", func() bool { return rec.last() == bank })
	time.Sleep(450 * time.Millisecond) // the attacker's timers fire meanwhile
	if c, p := shownState(tp); p != bank || !strings.HasSuffix(c, "/evil") {
		t.Errorf("while pending: committed %q pending %q", c, p)
	}
	if rec.last() != bank {
		t.Errorf("address bar %q while the user's navigation is pending", rec.last())
	}
	tp.waitFor("bank commit", func(d *Doc) bool { return d.URL() == bank && d.Loaded() })
	reSettle(tp)
	if got := tp.url(); got != bank {
		t.Fatalf("document %q, want the user's %q", got, bank)
	}
	if rec.last() != bank {
		t.Errorf("address bar %q after commit", rec.last())
	}
	if len(sites.seen("A", "GET", "/evil2")) != 0 {
		t.Errorf("beforeunload navigation replaced the user's navigation")
	}
	if len(tp.logs.get("warn Navigation to ")) == 0 {
		t.Errorf("no console warning for the ignored navigations: %v", tp.logs.get(""))
	}
}

// TestAddressBarRevertsWhenPendingDropped: a typed URL is shown only while
// its navigation is pending; Stop, a typed javascript: URL and a
// same-document navigation leave the committed URL in the address bar.
func TestAddressBarRevertsWhenPendingDropped(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a":    `<title>A</title><div id=x style="height:3000px"></div>`,
		"/slow": "delay:2s\n<title>slow</title>",
	})
	rec := &urlRecorder{}
	tp := newWebPage(t, rec.config)
	a := s.URL + "/a"
	tp.load(a)
	waitUntil(t, "committed", func() bool { return rec.last() == a })

	tp.Navigate(s.URL + "/slow")
	waitUntil(t, "pending shown", func() bool { return rec.last() == s.URL+"/slow" })
	tp.Stop()
	waitUntil(t, "reverted after Stop", func() bool { return rec.last() == a })

	n := rec.count()
	tp.Navigate("javascript:void 0")
	waitUntil(t, "forced notify after javascript:", func() bool { return rec.count() > n && rec.last() == a })

	// a page that navigates to its own URL still re-sends the URL
	n = rec.count()
	tp.Eval(`location.href = location.href`)
	waitUntil(t, "same-URL commit notifies", func() bool { return rec.count() > n })
	if rec.last() != a {
		t.Errorf("address bar %q", rec.last())
	}

	// pushState by the page while the user's navigation is pending: the
	// pending URL stays shown
	tp.Navigate(s.URL + "/slow")
	waitUntil(t, "pending shown 2", func() bool { return rec.last() == s.URL+"/slow" })
	tp.Eval(`history.pushState(null, '', '/pushed')`)
	time.Sleep(100 * time.Millisecond)
	if rec.last() != s.URL+"/slow" {
		t.Errorf("pushState replaced the pending URL: %q", rec.last())
	}
	tp.Stop()
	waitUntil(t, "committed pushed URL", func() bool { return rec.last() == s.URL+"/pushed" })
}

// TestAddressBarInvariant runs random sequences of browser- and
// page-initiated navigations: whenever the page is idle the URL reported
// to the UI equals the committed URL of the current document (or the URL
// of the pending browser-initiated navigation).
func TestAddressBarInvariant(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a":    `<title>A</title><a id=l href="/b">b</a>`,
		"/b":    `<title>B</title><script>setTimeout(function(){ if (location.search == '?go') location.href = '/c' }, 30)</script>`,
		"/c":    `<title>C</title>`,
		"/slow": "delay:300ms\n<title>slow</title>",
		"/post": `<form id=f method=post action="/echo"><input name=q value=1></form>`,
	})
	rec := &urlRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/a")
	r := rand.New(rand.NewSource(7))
	ops := []func(){
		func() { tp.Navigate(s.URL + "/a") },
		func() { tp.Navigate(s.URL + "/b?go") },
		func() { tp.Navigate(s.URL + "/slow") },
		func() { tp.Navigate(s.URL + "/c#frag") },
		func() { tp.Navigate("javascript:void 0") },
		func() { tp.Back() },
		func() { tp.Forward() },
		func() { tp.Reload() },
		func() { tp.Stop() },
		func() { tp.Eval(`location.href = '/c?x=' + Math.random()`) },
		func() { tp.Eval(`history.back()`) },
		func() { tp.Eval(`history.pushState(null, '', '/p' + Math.floor(Math.random()*9))`) },
		func() { tp.Eval(`location.hash = 'h' + Math.floor(Math.random()*9)`) },
		func() { tp.Eval(`location.reload()`) },
		func() { tp.Eval(`document.getElementById('f') && document.getElementById('f').submit()`) },
		func() { tp.Navigate(s.URL + "/post") },
	}
	check := func(step int) {
		t.Helper()
		var committed, pending string
		ok := false
		deadline := time.Now().Add(testTimeout)
		for time.Now().Before(deadline) {
			tp.idle()
			committed, pending = shownState(tp)
			want := committed
			if pending != "" {
				want = pending
			}
			time.Sleep(20 * time.Millisecond)
			if rec.last() == want {
				ok = true
				break
			}
		}
		if !ok {
			t.Fatalf("step %d: address bar %q, committed %q, pending %q", step, rec.last(), committed, pending)
		}
	}
	for i := 0; i < 60; i++ {
		n := 1 + r.Intn(3)
		for j := 0; j < n; j++ {
			ops[r.Intn(len(ops))]()
			if r.Intn(2) == 0 {
				time.Sleep(time.Duration(r.Intn(60)) * time.Millisecond)
			}
		}
		check(i)
	}
}

// TestNewTabKeepsInitiator: a cross-site tab opened by a page navigates
// with the opener as initiator, so SameSite=Strict cookies are not sent
// and Sec-Fetch-Site is cross-site; a typed navigation still sends them.
func TestNewTabKeepsInitiator(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: `<a id=l target=_blank href="{BL}/target">open</a>`},
		"B/set": {fn: func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "strict", Value: "1", Path: "/", SameSite: http.SameSiteStrictMode})
			http.SetCookie(w, &http.Cookie{Name: "lax", Value: "1", Path: "/", SameSite: http.SameSiteLaxMode})
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "set")
		}},
		"B/target": {body: `<title>target</title>`},
	})
	var mu sync.Mutex
	var reqs []NewTabRequest
	tp := newWebPage(t, func(c *Config) {
		c.OnNewTab = func(r NewTabRequest) { mu.Lock(); reqs = append(reqs, r); mu.Unlock() }
	})
	tp.load(sites.BL + "/set")
	tp.load(sites.A.URL + "/opener")
	tp.click("l")
	waitUntil(t, "OnNewTab", func() bool { mu.Lock(); defer mu.Unlock(); return len(reqs) == 1 })
	mu.Lock()
	r := reqs[0]
	mu.Unlock()
	if r.URL != sites.BL+"/target" || r.Initiator != sites.A.URL+"/opener" || r.Sandbox.On {
		t.Fatalf("OnNewTab %+v", r)
	}
	if n := len(tp.tabs); n != 0 {
		t.Errorf("OnOpenTab also called: %v", tp.tabs)
	}
	// the UI opens the tab with the same loader (cookie jar) and
	// NavigateFrom
	tab := newTestPage(t, false, func(c *Config) { c.Loader = tp.loader })
	tab.NavigateFrom(r.URL, r.Initiator)
	tab.waitFor("target", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/target") && d.Loaded() })
	got := sites.seen("B", "GET", "/target")
	if len(got) != 1 {
		t.Fatalf("requests %v", got)
	}
	ck := got[0].hdr.Get("Cookie")
	if strings.Contains(ck, "strict=1") || !strings.Contains(ck, "lax=1") {
		t.Errorf("popup navigation cookies %q: want lax only", ck)
	}
	if sfs := got[0].hdr.Get("Sec-Fetch-Site"); sfs != "cross-site" {
		t.Errorf("Sec-Fetch-Site %q", sfs)
	}
	if ref := got[0].hdr.Get("Referer"); !strings.HasPrefix(ref, sites.A.URL) {
		t.Errorf("Referer %q", ref)
	}
	// control: typed navigation sends the strict cookie
	tab.load(sites.BL + "/target")
	got = sites.seen("B", "GET", "/target")
	if len(got) != 2 || !strings.Contains(got[1].hdr.Get("Cookie"), "strict=1") {
		t.Errorf("typed navigation cookies %v", got[len(got)-1].hdr.Get("Cookie"))
	}
	// NavigateFrom applies the page-initiated policy (no data: tabs)
	tab.NavigateFrom("data:text/html,x", sites.A.URL+"/opener")
	reSettle(tab)
	if u := tab.url(); strings.HasPrefix(u, "data:") {
		t.Errorf("NavigateFrom opened %q", u)
	}
}

// TestFormResubmissionInterstitial: back/forward and reload to a POST
// entry (including history.back() from another site's page) show an
// interstitial instead of re-sending the POST; only its Continue link,
// clicked by the user, sends it again.
func TestFormResubmissionInterstitial(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"B/form": {body: `<form id=f method=post action="/do"><input name=amount value=100><button id=go>pay</button></form>`},
		"B/do":   {body: `<title>done</title>paid`},
		"A/next": {body: `<title>next</title><a id=l href="#">x</a>`},
	})
	tp := newWebPage(t)
	tp.load(sites.B.URL + "/form")
	tp.click("go")
	tp.waitFor("post", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/do") && d.Loaded() })
	posts := func() int { return len(sites.seen("B", "POST", "/do")) }
	if posts() != 1 {
		t.Fatalf("posts %d", posts())
	}
	tp.load(sites.A.URL + "/next")
	// history.back() from the other site's page
	tp.Eval(`history.back()`)
	var title string
	tp.waitFor("interstitial", func(d *Doc) bool { title = d.Document().Title(); return strings.HasSuffix(d.URL(), "/do") && d.Loaded() })
	reSettle(tp)
	tp.do(func(d *Doc) { title = d.Document().Title() })
	if title != "Confirm Form Resubmission" || posts() != 1 {
		t.Fatalf("after history.back(): title %q, posts %d", title, posts())
	}
	// the interstitial is opaque and the page cannot click Continue for
	// the user: a forged navigation to the action URL is refused
	var token string
	tp.do(func(d *Doc) { token = d.ds.p.sec.resubToken })
	if token == "" {
		t.Fatal("no token")
	}
	tp.Forward()
	tp.waitFor("forward", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/next") && d.Loaded() })
	tp.Eval(`location.href = 'about:resubmit?token=` + token + `'`)
	reSettle(tp)
	tp.Back()
	tp.waitFor("interstitial 2", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/do") && d.Loaded() })
	reSettle(tp)
	if posts() != 1 {
		t.Fatalf("POST replayed without confirmation: %d", posts())
	}
	// Reload also asks
	tp.Reload()
	reSettle(tp)
	tp.do(func(d *Doc) { title = d.Document().Title() })
	if title != "Confirm Form Resubmission" || posts() != 1 {
		t.Fatalf("after reload: title %q, posts %d", title, posts())
	}
	// the user confirms
	var link string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") {
				n.SetAttribute("id", "continue")
				link, _ = n.GetAttribute("href")
			}
			return true
		})
	})
	if !strings.HasPrefix(link, "about:resubmit?token=") {
		t.Fatalf("continue link %q", link)
	}
	waitInputDelay(t, tp)
	tp.click("continue")
	tp.waitFor("resubmitted", func(d *Doc) bool { return d.Document().Title() == "done" })
	if posts() != 2 {
		t.Fatalf("posts after Continue: %d", posts())
	}
	if got := sites.seen("B", "POST", "/do"); got[1].body != "amount=100" {
		t.Errorf("resubmitted body %q", got[1].body)
	}
}

// dialogRecorder answers Config.OnJSDialog.
type dialogRecorder struct {
	mu     sync.Mutex
	reqs   []DialogRequest
	answer func(DialogRequest) DialogResult
}

func (r *dialogRecorder) config(c *Config) {
	c.OnJSDialog = func(req DialogRequest) DialogResult {
		r.mu.Lock()
		r.reqs = append(r.reqs, req)
		a := r.answer
		r.mu.Unlock()
		if a == nil {
			return DialogResult{OK: true, Value: "v"}
		}
		return a(req)
	}
}

func (r *dialogRecorder) list() []DialogRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]DialogRequest(nil), r.reqs...)
}

func TestJSDialogsHeadlessAnswerNegative(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<script>alert('hi'); console.log('confirm:' + confirm('ok?')); console.log('prompt:' + prompt('name?', 'def'))</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("logs", func(d *Doc) bool { return hasLog(tp, "prompt:null") })
	if !hasLog(tp, "confirm:false") {
		t.Errorf("logs %v", tp.logs.get(""))
	}
	if !tp.logs.has("info [alert] hi") {
		t.Errorf("alert not logged: %v", tp.logs.get(""))
	}
}

func TestJSDialogsUIAndAbuseProtections(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/p": {body: `<title>p</title>
<iframe src="{B}/x"></iframe><iframe src="/same"></iframe>
<iframe sandbox="allow-scripts allow-same-origin" src="/same?sb"></iframe>
<iframe sandbox="allow-scripts allow-same-origin allow-modals" src="/same?modals"></iframe>
<script>console.log('c1:' + confirm('one')); console.log('p1:' + prompt('two', 'd'))</script>`},
		"B/x":    {body: `<script>console.log('xo:' + confirm('cross'))</script>`},
		"A/same": {body: `<script>console.log('so' + location.search + ':' + confirm('same' + location.search))</script>`},
	})
	rec := &dialogRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(sites.A.URL + "/p")
	reSettle(tp)
	for _, want := range []string{"c1:true", "p1:v", "so:true", "so?modals:true", "so?sb:false"} {
		if !hasLog(tp, want) {
			t.Errorf("missing %q: %v", want, tp.logs.get("log "))
		}
	}
	var kinds []string
	for _, r := range rec.list() {
		kinds = append(kinds, r.Kind+":"+r.Message)
		if r.Origin != sites.A.URL || r.Closed == nil {
			t.Errorf("request %+v", r)
		}
	}
	if len(rec.list()) != 4 || reLogs(tp, "xo:") != "false" {
		t.Errorf("dialogs %v (cross-origin frame must be suppressed); xo %q", kinds, reLogs(tp, "xo:"))
	}
	if l := rec.list(); len(l) > 0 && l[0].OfferSuppress || len(l) > 1 && !l[1].OfferSuppress {
		t.Errorf("OfferSuppress: %v", l)
	}
	// "prevent this page from creating additional dialogs"
	rec.mu.Lock()
	rec.answer = func(DialogRequest) DialogResult { return DialogResult{OK: true, Suppress: true} }
	rec.mu.Unlock()
	n := len(rec.list())
	tp.Eval(`console.log('s1:' + confirm('a')); console.log('s2:' + confirm('b')); console.log('s3:' + prompt('c'))`)
	tp.waitFor("suppressed", func(d *Doc) bool { return hasLog(tp, "s3:null") })
	if len(rec.list()) != n+1 || !hasLog(tp, "s1:true") || !hasLog(tp, "s2:false") {
		t.Errorf("suppression: %d dialogs, logs %v", len(rec.list())-n, tp.logs.get("log s"))
	}
	// a new document may show dialogs again
	rec.mu.Lock()
	rec.answer = nil
	rec.mu.Unlock()
	tp.load(sites.A.URL + "/same")
	tp.waitFor("new doc", func(d *Doc) bool { return hasLog(tp, "so:true") && len(rec.list()) == n+2 })
}

func TestJSDialogAbortAndTimeLimit(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<title>p</title>`})
	rec := &dialogRecorder{}
	fs := &platRecorder{}
	tp := newWebPage(t, rec.config, fs.config, func(c *Config) { c.ScriptTimeLimit = time.Second })
	tp.load(s.URL + "/p")
	// the user takes longer than the script time limit to answer: the
	// script goes on, and the page is not reported busy meanwhile
	var busy time.Duration
	rec.mu.Lock()
	rec.answer = func(DialogRequest) DialogResult {
		time.Sleep(1500 * time.Millisecond)
		busy = tp.Busy()
		return DialogResult{OK: true}
	}
	rec.mu.Unlock()
	tp.Eval(`console.log('t1:' + confirm('slow')); console.log('after')`)
	tp.waitFor("after", func(d *Doc) bool { return hasLog(tp, "after") })
	if busy != 0 {
		t.Errorf("Busy() = %v during a dialog", busy)
	}
	// Abort (the user navigated or closed the tab): the script ends and
	// further dialogs are suppressed
	rec.mu.Lock()
	rec.answer = func(DialogRequest) DialogResult { return DialogResult{Abort: true} }
	rec.mu.Unlock()
	n := len(rec.list())
	tp.Eval(`confirm('x'); console.log('not reached')`)
	time.Sleep(200 * time.Millisecond)
	tp.Eval(`console.log('later:' + confirm('y'))`)
	tp.waitFor("later", func(d *Doc) bool { return hasLog(tp, "later:false") })
	if hasLog(tp, "not reached") || len(rec.list()) != n+1 {
		t.Errorf("abort: logs %v, dialogs %d", tp.logs.get("log "), len(rec.list())-n)
	}
}

func TestJSDialogLeavesFullscreen(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<button id=b style="width:100px;height:30px">go</button><div id=d>d</div><script>
document.getElementById('b').onclick = function(){
  document.getElementById('d').requestFullscreen().then(function(){ console.log('fs'); setTimeout(function(){ alert('hi'); console.log('alerted:' + !!document.fullscreenElement) }, 50) });
};</script>`,
	})
	rec := &dialogRecorder{}
	fs := &platRecorder{}
	tp := newWebPage(t, rec.config, fs.config)
	tp.load(s.URL + "/p")
	tp.click("b")
	tp.waitFor("alerted", func(d *Doc) bool { return hasLog(tp, "alerted:false") })
	if c := fs.fsCalls(); len(c) != 2 || !c[0] || c[1] {
		t.Errorf("OnFullscreen calls %v (a dialog must leave fullscreen first)", c)
	}
}

// TestFullscreenActivationAndReentry: requestFullscreen consumes the
// gesture; after the user leaves fullscreen a new gesture is needed and
// re-entry is rate-limited.
func TestFullscreenActivationAndReentry(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0"><button id=b style="width:100px;height:30px">go</button>
<button id=n style="width:100px;height:30px">nothing</button><div id=d>d</div>
<script>
function req(tag) {
  document.getElementById('d').requestFullscreen().then(function(){ console.log(tag + ':ok') }, function(e){ console.log(tag + ':rejected') });
}
document.getElementById('b').onclick = function(){
  req('first');
  document.exitFullscreen().then(function(){ req('second') });
};
</script>`,
	})
	old := fsReentryDelay
	fsReentryDelay = 300 * time.Millisecond
	t.Cleanup(func() { fsReentryDelay = old })
	fs := &platRecorder{}
	tp := newWebPage(t, fs.config)
	tp.load(s.URL + "/p")
	tp.click("b")
	tp.waitFor("second", func(d *Doc) bool { return hasLog(tp, "second:rejected") })
	if !hasLog(tp, "first:ok") {
		t.Fatalf("logs %v", tp.logs.get(""))
	}
	// the gesture was consumed: no popup either
	tp.Eval(`window.open('/p')`)
	reSettle(tp)
	if len(tp.tabs) != 0 {
		t.Errorf("popup opened with a consumed gesture: %v", tp.tabs)
	}
	// enter with a fresh gesture, then the user leaves (Escape)
	tp.Eval(`document.getElementById('b').onclick = function(){ req('again') }`)
	tp.click("b")
	tp.waitFor("again", func(d *Doc) bool { return hasLog(tp, "again:ok") })
	tp.key("Escape", 0)
	tp.waitFor("exited", func(d *Doc) bool { return d.ds.p.plat.fsEl == nil })
	// a click right after the exit is within the re-entry delay
	tp.click("b")
	tp.waitFor("blocked", func(d *Doc) bool { return len(tp.logs.get("log again:rejected")) == 1 })
	// a gesture made before the user's exit cannot be used afterwards
	tp.Eval(`document.getElementById('n').onclick = function(){ setTimeout(function(){ req('stale') }, 900) }`)
	time.Sleep(700 * time.Millisecond) // the delay after the 2nd exit is 600ms
	tp.click("n")
	time.Sleep(100 * time.Millisecond)
	tp.Eval(`document.getElementById('d').requestFullscreen().then(function(){ console.log('x:ok') }, function(){ console.log('x:rejected') })`)
	tp.waitFor("x", func(d *Doc) bool { return hasLog(tp, "x:ok") })
	tp.SetFullscreenState(false) // the user leaves through the UI (F11, window manager)
	tp.waitFor("stale", func(d *Doc) bool { return hasLog(tp, "stale:rejected") })
	if hasLog(tp, "stale:ok") {
		t.Errorf("re-entered with a gesture from before the exit")
	}
	_ = platform.KeyEvent{}
}

func TestTerminalSafe(t *testing.T) {
	cases := map[string]string{
		"plain text\nline 2\tx": "plain text\nline 2\tx",
		"\x1b]52;c;aGk=\x07":    `\x1b]52;c;aGk=\x07`,
		"a\rb":                  `a\x0db`,
		"del\x7f":               `del\x7f`,
		"c1\u009b31m":           `c1\u{009b}31m`,
		"bidi\u202eevil":        `bidi\u{202e}evil`,
		"bad\xffutf8":           "bad\uFFFDutf8",
		"héllo 世界":              "héllo 世界",
	}
	for in, want := range cases {
		// a UTF-8 terminal (TerminalSafe follows the test's locale: an
		// ssh session to a Mac has none)
		if got := terminalSafe(in, false); got != want {
			t.Errorf("TerminalSafe(%q) = %q, want %q", in, got, want)
		}
	}
}
