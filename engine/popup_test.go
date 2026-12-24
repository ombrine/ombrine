package engine

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// popupHarness is an opener page whose window.open tabs become real
// pages (as the UI does: same loader, Page.NavigateNewTab, OnScriptClose
// closes the page).
type popupHarness struct {
	t      *testing.T
	opener *testPage
	reqs   chan NewTabRequest
	mu     sync.Mutex
	pops   []*testPage
}

func newPopupHarness(t *testing.T) *popupHarness {
	h := &popupHarness{t: t, reqs: make(chan NewTabRequest, 16)}
	h.opener = newWebPage(t, func(c *Config) {
		c.OnNewTab = func(r NewTabRequest) { h.reqs <- r }
		c.OnScriptClose = func() { go h.opener.Close() }
	})
	return h
}

// popup waits for the next new-tab request and starts its page.
func (h *popupHarness) popup() (*testPage, NewTabRequest) {
	h.t.Helper()
	var r NewTabRequest
	select {
	case r = <-h.reqs:
	case <-time.After(testTimeout):
		h.t.Fatal("no OnNewTab")
	}
	var pp *testPage
	pp = newWebPage(h.t, func(c *Config) {
		c.Loader = h.opener.loader
		c.OnNewTab = func(r NewTabRequest) { h.reqs <- r }
		c.OnScriptClose = func() { go pp.Close() }
	})
	pp.NavigateNewTab(r)
	h.mu.Lock()
	h.pops = append(h.pops, pp)
	h.mu.Unlock()
	return pp, r
}

func (h *popupHarness) noRequest() {
	h.t.Helper()
	select {
	case r := <-h.reqs:
		h.t.Fatalf("unexpected OnNewTab %+v", r)
	case <-time.After(200 * time.Millisecond):
	}
}

// popClosed reports whether tp's page was closed.
func popClosed(tp *testPage) bool {
	tp.Page.mu.Lock()
	defer tp.Page.mu.Unlock()
	return tp.Page.closed
}

// popEval runs src in tp's top-level document.
func popEval(tp *testPage, src string) {
	tp.do(func(d *Doc) { d.ds.runScript(nil, src, "test:eval", false) })
}

// popWait waits for a console.log line of tp equal to want.
func popWait(t *testing.T, tp *testPage, want string) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		for _, l := range tp.logs.get("log ") {
			if l == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no log %q; logs: %q", want, tp.logs.get(""))
}

const popOpener = `<!DOCTYPE html><button id=b style="width:200px;height:50px" onclick="go()">open</button>
<script>
var w = null, w2 = null;
function go() { w = window.open(target, name, feat); console.log('opened ' + (w !== null)); }
var target = '{B}/popup', name = 'pop', feat = '';
addEventListener('message', e => {
  console.log('got ' + e.data + ' ' + e.origin + ' ' + (e.source === w));
  if (e.data === 'hello') w.postMessage({v: 'back'}, '{B}');
});
</script>`

func TestPopupOpenPostMessageClose(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"B/popup": {body: `<script>
console.log('popup opener ' + (window.opener !== null) + ' ' + window.opener.closed);
addEventListener('message', e => console.log('popup got ' + e.data.v + ' ' + e.origin + ' ' + (e.source === window.opener)));
window.opener.postMessage('hello', '*');
</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	h.opener.click("b")
	popWait(t, h.opener, "opened true")
	pp, r := h.popup()
	if r.Popup == nil || r.URL != sites.B.URL+"/popup" {
		t.Fatalf("request %+v", r)
	}
	popWait(t, pp, "popup opener true false")
	popWait(t, h.opener, "got hello "+sites.B.URL+" true")
	popWait(t, pp, "popup got back "+sites.A.URL+" true")
	// cross-origin: other properties throw, location reads throw
	popEval(h.opener, `
try { w.document; console.log('doc no throw') } catch (e) { console.log('doc ' + e.name) }
try { w.location.href; console.log('href no throw') } catch (e) { console.log('href ' + e.name) }
console.log('same ' + (w.window === w) + ' ' + (w.top === w) + ' ' + (w.opener === window) + ' ' + w.closed + ' ' + (w.postMessage === w.postMessage));
w.close();
console.log('closed now ' + w.closed);`)
	popWait(t, h.opener, "doc SecurityError")
	popWait(t, h.opener, "href SecurityError")
	popWait(t, h.opener, "same true true true false true")
	popWait(t, h.opener, "closed now true")
	waitUntil(t, "popup page closed", func() bool { return popClosed(pp) })
	// messages to a closed window are dropped, closed stays true
	popEval(h.opener, `w.postMessage('x', '*'); console.log('after ' + w.closed + ' ' + (w.location === null))`)
	popWait(t, h.opener, "after true true")
}

func TestPopupWindowCloseFromPopup(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener":   {body: popOpener},
		"B/popup":    {body: `<script>location.replace('{A}/callback')</script>`},
		"A/callback": {body: `<script>window.opener.postMessage('done:' + location.pathname, location.origin); window.close();</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	popEval(h.opener, `setInterval(() => { let href = ''; try { href = w && w.location.href } catch (e) { href = 'x' } if (href && href.indexOf('/callback') > 0) console.log('polled ' + href) }, 5)`)
	h.opener.click("b")
	pp, _ := h.popup()
	popWait(t, h.opener, "got done:/callback "+sites.A.URL+" true")
	waitUntil(t, "popup closed itself", func() bool { return popClosed(pp) })
	popEval(h.opener, `console.log('final ' + w.closed)`)
	popWait(t, h.opener, "final true")
}

func TestPopupSameOriginLocation(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"A/same":   {body: `<title>same</title>`},
		"B/other":  {body: `<title>other</title>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	popEval(h.opener, `target = '`+sites.A.URL+`/same?q=1#h'`)
	h.opener.click("b")
	pp, _ := h.popup()
	pp.waitFor("same", func(d *Doc) bool { return strings.Contains(d.URL(), "/same") && d.Loaded() })
	popEval(h.opener, `console.log('loc ' + w.location.href + ' ' + w.location.search + ' ' + w.location.hash + ' ' + w.location.origin + ' ' + w.location.pathname)`)
	popWait(t, h.opener, "loc "+sites.A.URL+"/same?q=1#h ?q=1 #h "+sites.A.URL+" /same")
	// still no document access (other page: cross-origin proxy only)
	popEval(h.opener, `try { w.document; console.log('doc ok') } catch (e) { console.log('doc ' + e.name) }`)
	popWait(t, h.opener, "doc SecurityError")
	// the opener navigates its popup cross-origin; reads then throw
	popEval(h.opener, `w.location = '`+sites.B.URL+`/other'`)
	pp.waitFor("other", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/other") && d.Loaded() })
	popEval(h.opener, `try { console.log('href ' + w.location.href) } catch (e) { console.log('href ' + e.name) }`)
	popWait(t, h.opener, "href SecurityError")
	// location.replace from the opener works cross-origin too
	popEval(h.opener, `w.location.replace('`+sites.A.URL+`/same')`)
	pp.waitFor("same again", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/same") && d.Loaded() })
	popEval(h.opener, `console.log('back ' + w.location.href)`)
	popWait(t, h.opener, "back "+sites.A.URL+"/same")
	// javascript: URLs are never run in another page
	popEval(h.opener, `w.location = 'javascript:console.log(1)'`)
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(strings.Join(pp.logs.get("log "), "\n"), "1") {
		t.Fatal("javascript: URL ran in the popup")
	}
}

func TestPopupNoopenerAndBlocked(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"B/popup":  {body: `<script>console.log('opener ' + window.opener)</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	// without user activation: blocked, null, no tab
	popEval(h.opener, `go()`)
	popWait(t, h.opener, "opened false")
	h.noRequest()
	// noopener: a tab opens, window.open returns null, no opener
	popEval(h.opener, `feat = 'noopener'`)
	h.opener.click("b")
	popWait(t, h.opener, "opened false")
	pp, r := h.popup()
	if r.Popup == nil {
		t.Fatal("no popup link for noopener (window.close must still work)")
	}
	popWait(t, pp, "opener null")
	// noreferrer implies noopener
	popEval(h.opener, `feat = 'width=300, noreferrer'`)
	h.opener.click("b")
	popWait(t, h.opener, "opened false")
	h.popup()
	// window.close() in a noopener popup still closes it
	popEval(pp, `window.close()`)
	waitUntil(t, "noopener popup closed", func() bool { return popClosed(pp) })
}

func TestPopupNamedReuse(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"B/popup":  {body: `<title>one</title>`},
		"B/two":    {body: `<title>two</title>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	h.opener.click("b")
	pp, _ := h.popup()
	pp.waitFor("popup", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/popup") && d.Loaded() })
	// same name, no user activation needed: navigates the same window
	popEval(h.opener, `w2 = window.open('`+sites.B.URL+`/two', 'pop'); console.log('reuse ' + (w2 === w))`)
	popWait(t, h.opener, "reuse true")
	h.noRequest()
	pp.waitFor("two", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/two") && d.Loaded() })
	// an empty URL does not navigate it
	popEval(h.opener, `console.log('reuse2 ' + (window.open('', 'pop') === w))`)
	popWait(t, h.opener, "reuse2 true")
	// _self returns this window
	popEval(h.opener, `console.log('self ' + (window.open('', '_self') === window))`)
	popWait(t, h.opener, "self true")
}

func TestPopupCOOPSevers(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"B/popup":  {hdr: map[string]string{"Cross-Origin-Opener-Policy": "same-origin"}, body: `<script>console.log('popup opener ' + window.opener)</script>`},
		"B/plain":  {body: `<script>console.log('plain opener ' + (window.opener !== null))</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	// control: no COOP keeps the opener
	popEval(h.opener, `target = '`+sites.B.URL+`/plain'; name = '_blank'`)
	h.opener.click("b")
	pp, _ := h.popup()
	popWait(t, pp, "plain opener true")
	popEval(h.opener, `console.log('plain closed ' + w.closed)`)
	popWait(t, h.opener, "plain closed false")
	// COOP: same-origin on the popup severs the relationship
	popEval(h.opener, `target = '`+sites.B.URL+`/popup'`)
	h.opener.click("b")
	pp2, _ := h.popup()
	popWait(t, pp2, "popup opener null")
	popEval(h.opener, `w.postMessage('x', '*'); console.log('coop closed ' + w.closed)`)
	popWait(t, h.opener, "coop closed true")
	if popClosed(pp2) {
		t.Fatal("the severed popup must stay open")
	}
}

func TestPopupProfileIsolation(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"B/popup":  {body: `<script>console.log('opener ' + window.opener)</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	h.opener.click("b")
	var r NewTabRequest
	select {
	case r = <-h.reqs:
	case <-time.After(testTimeout):
		t.Fatal("no OnNewTab")
	}
	// a page with another loader (another profile) does not take it
	pp := newWebPage(t)
	pp.NavigateNewTab(r)
	popWait(t, pp, "opener null")
	popEval(h.opener, `console.log('iso closed ' + w.closed)`)
	popWait(t, h.opener, "iso closed true")
}

func TestPopupParseCOOP(t *testing.T) {
	for _, c := range []struct {
		vals []string
		want string
	}{
		{nil, "unsafe-none"}, {[]string{"same-origin"}, "same-origin"}, {[]string{"same-origin; report-to=\"x\""}, "same-origin"},
		{[]string{"same-origin", "unsafe-none"}, "unsafe-none"}, {[]string{"Same-Origin"}, "unsafe-none"},
		{[]string{"same-origin-allow-popups"}, "same-origin-allow-popups"},
	} {
		if got := parseCOOP(c.vals); got != c.want {
			t.Errorf("COOP %q: %q, want %q", c.vals, got, c.want)
		}
	}
}

func TestPopupFrameOpener(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/top": {body: `<iframe id=f src="{B}/frame" style="width:400px;height:200px;border:0"></iframe>`},
		"B/frame": {body: `<button id=b style="width:300px;height:100px" onclick="go()">open</button><script>
var w;
function go() { w = window.open('{B}/popup', '_blank'); console.log('frame opened ' + (w !== null)); }
addEventListener('message', e => console.log('frame got ' + e.data + ' ' + (e.source === w)));
</script>`},
		"B/popup": {body: `<script>window.opener.postMessage('hi', '*'); console.log('popup opener top ' + (window.opener.top === window.opener))</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/top")
	h.opener.waitFor("frame", func(d *Doc) bool {
		for _, f := range d.ds.frames {
			if f.loadFired {
				return true
			}
		}
		return false
	})
	// click inside the frame's button (frame at the page origin)
	h.opener.clickAt(60, 40)
	popWait(t, h.opener, "frame opened true")
	pp, _ := h.popup()
	popWait(t, h.opener, "frame got hi true")
	popWait(t, pp, "popup opener top true")
}

func TestPopupMessageFloodBounded(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: popOpener},
		"B/popup": {body: `<script>
var big = new Array(200).fill('x'.repeat(1000));
for (let i = 0; i < 6000; i++) window.opener.postMessage(i % 1000 ? 'n' : big, '*');
console.log('flooded');
</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	popEval(h.opener, `var n = 0; addEventListener('message', () => n++)`)
	h.opener.click("b")
	pp, _ := h.popup()
	popWait(t, pp, "flooded")
	time.Sleep(300 * time.Millisecond)
	h.opener.idle()
	popEval(h.opener, `console.log('count ' + (n > 0 && n <= 6000))`)
	popWait(t, h.opener, "count true")
}

// MSAL-style: open about:blank on the click, assign the URL before the
// tab exists, then poll location.href until the same-origin redirect.
func TestPopupEarlyLocationAssign(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/opener": {body: `<button id=b style="width:200px;height:50px" onclick="go()">open</button><script>
var w;
function go() {
  w = window.open('', 'msal', 'width=483,height=600');
  console.log('blank ' + w.location.href);
  w.location.assign('{B}/authorize');
  var t = setInterval(() => {
    let href = '';
    try { href = w.location.href } catch (e) {}
    if (!href || href === 'about:blank') return;
    clearInterval(t);
    console.log('redirected ' + w.location.hash);
    w.close();
  }, 10);
}
</script>`},
		"B/authorize": {body: `<script>location.href = '{A}/redirect#code=42'</script>`},
		"A/redirect":  {body: `<title>redirect</title>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener")
	h.opener.click("b")
	popWait(t, h.opener, "blank about:blank")
	pp, _ := h.popup()
	popWait(t, h.opener, "redirected #code=42")
	waitUntil(t, "popup closed by the opener", func() bool { return popClosed(pp) })
}
