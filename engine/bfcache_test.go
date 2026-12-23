package engine

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/profile"
	"browser/webapi"
)

// bfServer serves pages by path; a body may start with header lines
// "H: name: value\n" and "delay: dur\n".
type bfServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newBFServer(t *testing.T, pages map[string]string) *bfServer {
	s := &bfServer{hits: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		s.mu.Unlock()
		c, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct := "text/html; charset=utf-8"
		if strings.HasSuffix(r.URL.Path, ".js") {
			ct = "text/javascript"
		}
		for {
			switch {
			case strings.HasPrefix(c, "H: "):
				nl := strings.IndexByte(c, '\n')
				k, v, _ := strings.Cut(c[3:nl], ": ")
				w.Header().Set(k, v)
				c = c[nl+1:]
				continue
			case strings.HasPrefix(c, "delay: "):
				nl := strings.IndexByte(c, '\n')
				d, _ := time.ParseDuration(c[7:nl])
				c = c[nl+1:]
				select {
				case <-time.After(d):
				case <-r.Context().Done():
					return
				}
				continue
			}
			break
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, c)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *bfServer) hit(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

// bfPageA records page transitions in window.L (JS state) and in
// sessionStorage (survives a reload).
const bfPageA = `<!doctype html><html><head><title>A</title><script>
window.L = [];
function rec(s) { L.push(s); sessionStorage.setItem('log', (sessionStorage.getItem('log') || '') + s + ' '); }
addEventListener('pageshow', function(e) { rec('show:' + e.persisted); });
addEventListener('pagehide', function(e) { rec('hide:' + e.persisted); });
document.addEventListener('freeze', function() { rec('freeze'); });
document.addEventListener('resume', function() { rec('resume'); });
document.addEventListener('visibilitychange', function() { rec('vis:' + document.visibilityState); });
</script></head><body style="margin:0"><input id=q><a id=go href="/b">b</a><div style="height:3000px"></div>
%s</body></html>`

const bfPageB = `<!doctype html><title>B</title><p>b</p>`

func bfPages(extraA string) map[string]string {
	return map[string]string{"/a": fmt.Sprintf(bfPageA, extraA), "/b": bfPageB, "/c": bfPageB, "/d": bfPageB}
}

// goBack presses Back and waits until the page shows path and is idle.
func (tp *testPage) goBackTo(path string) {
	tp.t.Helper()
	tp.Back()
	tp.waitFor("back to "+path, func(d *Doc) bool { return strings.HasSuffix(d.URL(), path) && d.ds.loadFired })
	tp.idle()
}

func bfLen(tp *testPage) int {
	n := 0
	tp.do(func(d *Doc) { n = d.BFCacheLen() })
	return n
}

func notRestored(tp *testPage) string {
	return evalJS(tp, `performance.getEntriesByType('navigation')[0].notRestoredReasons && performance.getEntriesByType('navigation')[0].notRestoredReasons.reasons.map(function(r){return r.reason}).join()`)
}

func TestBFCacheRestoresDocumentAndJSState(t *testing.T) {
	s := newBFServer(t, bfPages(`<script>
window.counter = 0;
setInterval(function() { counter++; }, 10);
</script>`))
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.Eval(`window.tag = 'kept'; document.getElementById('q').value = 'typed text'; document.getElementById('q').focus();
		scrollTo(0, 500); setTimeout(function() { rec('timer'); }, 150); L.length = 0`)
	tp.idle()
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("bfcache entries after leaving /a: %d, want 1", n)
	}
	var cnt0 string
	time.Sleep(400 * time.Millisecond) // the 150 ms timer must not fire while frozen
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 1 {
		t.Errorf("/a fetched %d times, want 1 (restored from the bfcache)", got)
	}
	if got := evalJS(tp, `[window.tag, document.getElementById('q').value, document.activeElement.id, Math.round(scrollY)].join()`); got != `"kept,typed text,q,500"` {
		t.Errorf("restored state = %s", got)
	}
	// pagehide(persisted) -> hidden -> freeze; resume -> visible -> pageshow(persisted); the timer after
	if got := evalJS(tp, `L.join(' ')`); got != `"hide:true vis:hidden freeze resume vis:visible show:true timer"` {
		t.Errorf("events = %s", got)
	}
	if got := evalJS(tp, `performance.getEntriesByType('navigation')[0].type`); got != `"navigate"` {
		t.Errorf("navigation type after a bfcache restore = %s, want the original navigate", got)
	}
	_ = cnt0
	// the interval keeps running after the restore
	c1 := evalJS(tp, `counter`)
	time.Sleep(100 * time.Millisecond)
	if c2 := evalJS(tp, `counter`); c2 == c1 {
		t.Errorf("interval stopped after the restore (counter %s)", c1)
	}
	// Forward restores /b from the cache too
	tp.Forward()
	tp.waitFor("forward to /b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") })
	tp.idle()
	if got := s.hit("/b"); got != 1 {
		t.Errorf("/b fetched %d times, want 1", got)
	}
	var title string
	tp.do(func(d *Doc) { title = d.ds.doc.Title() })
	if title != "B" {
		t.Errorf("title after Forward = %q", title)
	}
}

func TestBFCacheTimersAndTasksFrozen(t *testing.T) {
	s := newBFServer(t, bfPages(`<script>
window.ticks = 0; window.frozenTicks = -1;
setInterval(function() { ticks++; }, 5);
requestAnimationFrame(function f() { window.raf = (window.raf || 0) + 1; requestAnimationFrame(f); });
addEventListener('pagehide', function() { window.atHide = ticks; window.rafHide = window.raf; });
addEventListener('pageshow', function(e) { if (e.persisted) { window.frozenTicks = ticks - atHide; window.frozenRaf = window.raf - rafHide; } });
</script>`))
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	time.Sleep(50 * time.Millisecond)
	// a message posted to the page while it is frozen waits for the restore
	tp.Eval(`window.ch = new MessageChannel(); ch.port1.onmessage = function(e) { rec('msg:' + e.data); };
		addEventListener('pagehide', function() { ch.port2.postMessage('late'); }); L.length = 0`)
	tp.idle()
	tp.load(s.URL + "/b")
	time.Sleep(300 * time.Millisecond)
	tp.goBackTo("/a")
	if got := evalJS(tp, `[frozenTicks, frozenRaf]`); got != `[0,0]` {
		t.Errorf("timer ticks / animation frames while frozen = %s, want [0,0]", got)
	}
	if got := evalJS(tp, `L.join(' ')`); !strings.HasSuffix(got, `show:true msg:late"`) {
		t.Errorf("events = %s: the message must be delivered after pageshow", got)
	}
}

func TestBFCacheWorkerFrozen(t *testing.T) {
	pages := bfPages(`<script>
window.gap = 0; window.last = 0;
var w = new Worker('/w.js');
w.onmessage = function(e) { if (last && e.data - last > gap) gap = e.data - last; last = e.data; };
</script>`)
	pages["/w.js"] = `setInterval(function() { postMessage(Date.now()); }, 10);`
	s := newBFServer(t, pages)
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/a") // never idle: the worker posts every 10 ms
	tp.waitFor("/a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") && d.ds.loadFired })
	time.Sleep(100 * time.Millisecond)
	tp.Navigate(s.URL + "/b")
	tp.waitFor("/b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.ds.loadFired })
	if n := bfLen(tp); n != 1 {
		t.Fatalf("a page with a dedicated worker was not cached")
	}
	time.Sleep(400 * time.Millisecond)
	tp.Back()
	tp.waitFor("back to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") })
	time.Sleep(100 * time.Millisecond)
	// a frozen worker posts nothing: its timestamps jump over the freeze
	var gap float64
	tp.do(func(d *Doc) {
		v, err := d.ds.win.(*webWindow).Eval("gap")
		if err == nil {
			gap = v.Float()
		}
	})
	if gap < 300 {
		t.Errorf("worker kept running while frozen (largest gap %v ms)", gap)
	}
}

func TestBFCacheFrames(t *testing.T) {
	other := newBFServer(t, map[string]string{"/f": `<!doctype html><script>window.ft = 'cross';
addEventListener('pagehide', function(e) { parent.postMessage('fhide:' + e.persisted, '*'); });
addEventListener('pageshow', function(e) { parent.postMessage('fshow:' + e.persisted, '*'); });</script>`})
	pages := bfPages(`<iframe id=same src="/same"></iframe><iframe id=x src="` + other.URL + `/f"></iframe>
<script>addEventListener('message', function(e) { rec(e.data); });</script>`)
	pages["/same"] = `<!doctype html><p>same</p>`
	s := newBFServer(t, pages)
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.Eval(`frames[0].tag = 'frame state'; L.length = 0`)
	tp.idle()
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("page with frames not cached")
	}
	tp.goBackTo("/a")
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	if got := evalJS(tp, `frames[0].tag`); got != `"frame state"` {
		t.Errorf("same-origin frame state = %s", got)
	}
	if other.hit("/f") != 1 || s.hit("/same") != 1 {
		t.Errorf("frames reloaded: /f %d, /same %d", other.hit("/f"), s.hit("/same"))
	}
	// the cross-origin frame's pagehide message arrives after the restore
	// (its task waited), then its pageshow message
	if got := evalJS(tp, `L.filter(function(s){return /^f(hide|show)/.test(s)}).join(' ')`); got != `"fhide:true fshow:true"` {
		t.Errorf("frame events = %s", got)
	}
}

func TestBFCacheBlockers(t *testing.T) {
	cases := []struct {
		name, extraA, reason string
		mod                  func(map[string]string)
	}{
		{"unload", `<script>addEventListener('unload', function() {});</script>`, "masked", nil}, // Chromium: unload-listener is masked
		{"onunload", `<script>onunload = function() {};</script>`, "masked", nil},
		{"no-store-fetch", `<script>fetch('/ns').then(function(r) { return r.text(); });</script>`, "masked,response-cache-control-no-store,response-cache-control-no-store-with-js-network-request",
			func(p map[string]string) {
				p["/a"] = "H: Cache-Control: private, no-store\n" + p["/a"]
				p["/ns"] = "H: Cache-Control: no-store\nx"
			}},
		{"no-store-cookie-before", `<script>document.cookie = 'c=' + Math.random();</script>`, "response-cache-control-no-store",
			func(p map[string]string) { p["/a"] = "H: Cache-Control: no-store\n" + p["/a"] }},
		{"fetch", `<script>function startIt() { fetch('/slow'); }</script>`, "outstanding-network-request-fetch",
			func(p map[string]string) { p["/slow"] = "delay: 3s\nx" }},
		{"xhr", `<script>function startIt() { var x = new XMLHttpRequest(); x.open('GET', '/slow'); x.send(); }</script>`,
			"outstanding-network-request-xhr", func(p map[string]string) { p["/slow"] = "delay: 3s\nx" }},
		{"websocket", `<script>function startIt() { window.ws = new WebSocket(location.origin.replace('http', 'ws') + '/slow'); }</script>`, "websocket",
			func(p map[string]string) { p["/slow"] = "delay: 3s\nx" }},
		{"status", ``, "http-status-not-ok", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pages := bfPages(c.extraA)
			if c.mod != nil {
				c.mod(pages)
			}
			start := "/a"
			if c.name == "status" {
				start = "/missing"
				pages["/b"] = bfPageB
			}
			s := newBFServer(t, pages)
			tp := newWebPage(t)
			tp.load(s.URL + start)
			if c.name == "status" {
				tp.load(s.URL + "/b")
				if n := bfLen(tp); n != 0 {
					t.Fatalf("a 404 page was cached")
				}
				tp.goBackTo("/missing")
				if got := notRestored(tp); got != `"`+c.reason+`"` {
					t.Errorf("notRestoredReasons = %s, want %s", got, c.reason)
				}
				return
			}
			tp.Eval(`if (window.startIt) startIt(); location.href = '/b'`)
			tp.waitFor("/b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.ds.loadFired })
			tp.idle()
			if n := bfLen(tp); n != 0 {
				t.Fatalf("cached despite %s", c.reason)
			}
			tp.goBackTo("/a")
			if got := s.hit("/a"); got != 2 {
				t.Errorf("/a fetched %d times, want 2 (reloaded)", got)
			}
			if got := notRestored(tp); !strings.Contains(got, c.reason) {
				t.Errorf("notRestoredReasons = %s, want %s", got, c.reason)
			}
			if got := evalJS(tp, `[sessionStorage.getItem('log'), performance.getEntriesByType('navigation')[0].type]`); got != `["show:false hide:false show:false ","back_forward"]` {
				t.Errorf("log, type = %s", got)
			}
		})
	}
	t.Run("eligible", func(t *testing.T) {
		s := newBFServer(t, bfPages(`<script>new BroadcastChannel('x').onmessage = function() {};</script>`))
		tp := newWebPage(t)
		tp.load(s.URL + "/a")
		if got := evalJS(tp, `performance.getEntriesByType('navigation')[0].notRestoredReasons`); got != "null" {
			t.Errorf("notRestoredReasons of a plain navigation = %s, want null", got)
		}
		tp.load(s.URL + "/b")
		if n := bfLen(tp); n != 1 {
			t.Fatalf("eligible page not cached")
		}
	})
}

func TestBFCacheEviction(t *testing.T) {
	t.Run("limit", func(t *testing.T) {
		old := bfMaxEntries
		bfMaxEntries = 2
		t.Cleanup(func() { bfMaxEntries = old })
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t)
		for _, p := range []string{"/a", "/b", "/c", "/d"} {
			tp.load(s.URL + p)
		}
		if n := bfLen(tp); n != 2 {
			t.Errorf("entries = %d, want 2", n)
		}
		tp.Eval(`history.go(-3)`)
		tp.waitFor("back to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") && d.ds.loadFired })
		tp.idle()
		if got := notRestored(tp); got != `"cache-limit"` {
			t.Errorf("notRestoredReasons = %s, want cache-limit", got)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		old := bfTimeout
		bfTimeout = 100 * time.Millisecond
		t.Cleanup(func() { bfTimeout = old })
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t)
		tp.load(s.URL + "/a")
		tp.load(s.URL + "/b")
		time.Sleep(300 * time.Millisecond)
		if n := bfLen(tp); n != 0 {
			t.Errorf("entries after the timeout = %d", n)
		}
		tp.goBackTo("/a")
		if got := notRestored(tp); got != `"timeout"` {
			t.Errorf("notRestoredReasons = %s, want timeout", got)
		}
	})
	t.Run("broadcastchannel", func(t *testing.T) {
		s := newBFServer(t, map[string]string{
			"/a": fmt.Sprintf(bfPageA, `<script>new BroadcastChannel('bf').onmessage = function() { rec('got'); };</script>`),
			"/b": `<!doctype html><script>addEventListener('load', function() { setTimeout(function() { new BroadcastChannel('bf').postMessage(1); }, 10); });</script>`,
		})
		tp := newWebPage(t)
		tp.load(s.URL + "/a")
		tp.load(s.URL + "/b")
		tp.waitFor("eviction", func(d *Doc) bool { return d.BFCacheLen() == 0 })
		tp.goBackTo("/a")
		if got := notRestored(tp); got != `"broadcastchannel-message"` {
			t.Errorf("notRestoredReasons = %s, want broadcastchannel-message", got)
		}
	})
	t.Run("site-data-cleared", func(t *testing.T) {
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t)
		tp.load(s.URL + "/a")
		tp.load(s.URL + "/b")
		bfSiteDataCleared()
		tp.goBackTo("/a")
		if got := notRestored(tp); got != `"cache-flushed"` {
			t.Errorf("notRestoredReasons = %s, want cache-flushed", got)
		}
	})
	t.Run("forward-entries-dropped", func(t *testing.T) {
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t)
		tp.load(s.URL + "/a")
		tp.load(s.URL + "/b")
		tp.goBackTo("/a") // /b cached
		if n := bfLen(tp); n != 1 {
			t.Fatalf("entries = %d, want 1 (/b)", n)
		}
		tp.load(s.URL + "/c") // drops the /b entry: /b evicted, /a cached
		if n := bfLen(tp); n != 1 {
			t.Errorf("entries = %d, want 1 (/a)", n)
		}
	})
	t.Run("script-while-frozen", func(t *testing.T) {
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t)
		tp.load(s.URL + "/a")
		tp.load(s.URL + "/b")
		// engine code running script in the frozen window evicts it
		tp.do(func(d *Doc) {
			be := d.ds.p.bf.entries[0]
			be.ds.win.ExecuteScript(nil, "window.ran = true", "test")
		})
		tp.waitFor("eviction", func(d *Doc) bool { return d.BFCacheLen() == 0 })
		tp.goBackTo("/a")
		if got := notRestored(tp); got != `"javascript-execution"` {
			t.Errorf("notRestoredReasons = %s, want javascript-execution", got)
		}
	})
}

// A page-initiated history.back() restores from the cache too, and a
// traversal to another entry of the cached document (pushState) restores
// it and then traverses within it.
func TestBFCacheScriptTraversalAndPushState(t *testing.T) {
	s := newBFServer(t, bfPages(""))
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.Eval(`history.pushState({n: 1}, '', '/a?1'); window.tag = 'x'; addEventListener('popstate', function(e) { rec('pop:' + JSON.stringify(e.state)); }); L.length = 0`)
	tp.idle()
	tp.load(s.URL + "/b")
	tp.Eval(`history.go(-2)`)
	tp.waitFor("back to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") })
	tp.idle()
	if got := evalJS(tp, `[window.tag, L.join(' ')]`); got != `["x","hide:true vis:hidden freeze resume vis:visible show:true pop:null"]` {
		t.Errorf("state, events = %s", got)
	}
	if s.hit("/a") != 1 {
		t.Errorf("/a reloaded")
	}
}

// An IndexedDB upgrade in another tab sends versionchange to a cached
// page's open connection: the page is evicted (closing the connection), so
// the upgrade is not blocked by a page the user left.
func TestBFCacheIndexedDBVersionChangeEvicts(t *testing.T) {
	prof := profile.OpenInMemory()
	s := newBFServer(t, map[string]string{
		"/a": fmt.Sprintf(bfPageA, `<script>var r = indexedDB.open('bfdb', 1); r.onsuccess = function() { window.db = r.result; rec('open1'); };</script>`),
		"/b": bfPageB,
		"/up": `<!doctype html><script>var r = indexedDB.open('bfdb', 2);
r.onsuccess = function() { console.log('upgraded:' + r.result.version); };
r.onblocked = function() { console.log('blocked'); };</script>`,
	})
	withProf := func(c *Config) { c.Profile = prof }
	tp := newWebPage(t, withProf)
	tp.load(s.URL + "/a")
	tp.Eval(`if (window.db) console.log('open1'); else r.addEventListener('success', function() { console.log('open1'); });`)
	tp.waitFor("db open", func(d *Doc) bool { return len(tp.logs.get("log open1")) > 0 })
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("page with an open IndexedDB connection not cached")
	}
	tp2 := newWebPage(t, withProf)
	tp2.load(s.URL + "/up")
	tp2.waitFor("upgrade", func(d *Doc) bool { return len(tp2.logs.get("log upgraded:2")) > 0 })
	tp.waitFor("eviction", func(d *Doc) bool { return d.BFCacheLen() == 0 })
	tp.goBackTo("/a")
	if got := notRestored(tp); got != `"indexeddb-event"` {
		t.Errorf("notRestoredReasons = %s, want indexeddb-event", got)
	}
}

// Chromium 156's no-store policy (oracle: interact/bfcache-no-store-*): a
// Cache-Control: no-store document is restored unless its cookies changed
// or one of its fetch()/XHR requests received a no-store response.
func TestBFCacheNoStore(t *testing.T) {
	pages := bfPages("")
	pages["/a"] = "H: Cache-Control: no-store\n" + pages["/a"]
	s := newBFServer(t, pages)
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("a no-store page without cookie changes or JS requests was not cached")
	}
	tp.goBackTo("/a")
	if s.hit("/a") != 1 {
		t.Errorf("no-store page reloaded, want restored")
	}
	// a cookie of the page changes while it is cached: not restored
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("not cached the second time")
	}
	tp.Eval(`document.cookie = 'changed=1'`)
	tp.idle()
	tp.goBackTo("/a")
	if s.hit("/a") != 2 {
		t.Errorf("no-store page restored after its cookies changed")
	}
	if got := notRestored(tp); got != `"response-cache-control-no-store"` {
		t.Errorf("notRestoredReasons = %s", got)
	}
}

// A dedicated worker inside a long task when its page enters the cache:
// one that makes requests is parked in its next request (none reaches the
// network while frozen) and resumes after Back; one that only spins
// cannot be parked and gets the page evicted, which terminates it.
func TestBFCacheBusyWorkerParkedOrEvicted(t *testing.T) {
	pages := bfPages(`<script>var w = new Worker('/w.js'); w.onmessage = function(e) { window.up = 1; };</script>`)
	pages["/w.js"] = `postMessage(1); for (;;) { var x = new XMLHttpRequest(); x.open('GET', '/beacon', false); try { x.send(); } catch (e) {} }`
	pages["/beacon"] = `ok`
	pages["/spin"] = `<!doctype html><script>for (var i = 0; i < 2; i++) new Worker('/spin.js').onmessage = function() { window.up = (window.up || 0) + 1; };</script>`
	pages["/spin.js"] = `postMessage(1); for (;;) {}`
	s := newBFServer(t, pages)
	up := func(d *Doc) float64 {
		w := webWin(d)
		if w == nil {
			return 0
		}
		v, err := w.Eval("window.up || 0")
		if err != nil {
			return 0
		}
		return v.Float()
	}
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/a")
	tp.waitFor("worker up", func(d *Doc) bool { return d.ds.loadFired && up(d) == 1 })
	tp.Navigate(s.URL + "/b")
	tp.waitFor("/b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.ds.loadFired })
	time.Sleep(50 * time.Millisecond)
	n0 := s.hit("/beacon")
	time.Sleep(300 * time.Millisecond)
	if n := s.hit("/beacon") - n0; n != 0 {
		t.Errorf("a frozen page's worker made %d requests", n)
	}
	if n := bfLen(tp); n != 1 {
		t.Fatalf("a worker parked in a request got the page evicted (cache %d)", n)
	}
	n1 := s.hit("/beacon")
	tp.Back()
	tp.waitFor("back to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") })
	deadline := time.Now().Add(testTimeout)
	for s.hit("/beacon") == n1 {
		if time.Now().After(deadline) {
			t.Fatalf("the worker did not resume after Back")
		}
		time.Sleep(5 * time.Millisecond)
	}

	tp.Navigate(s.URL + "/spin")
	tp.waitFor("spinning workers", func(d *Doc) bool {
		return strings.HasSuffix(d.URL(), "/spin") && up(d) == 2
	})
	var spin *webapi.Window
	tp.do(func(d *Doc) { spin = webWin(d) })
	tp.Navigate(s.URL + "/c")
	tp.waitFor("/c", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/c") && d.ds.loadFired })
	for spin.LiveWorkers() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("spinning workers of a cached page still alive: %d", spin.LiveWorkers())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// history.pushState() in the pagehide (or unload) handler of the document
// a traversal leaves is ignored: it must not truncate the entries under
// the traversal (the target index was out of range afterwards and every
// later navigation panicked).
func TestBFCachePushStateInPagehideDuringTraversal(t *testing.T) {
	for _, unload := range []bool{false, true} {
		extra := ""
		if unload {
			extra = `addEventListener('unload', function() {});` // not cacheable: unloaded instead
		}
		pages := map[string]string{
			"/a": `<!doctype html><title>A</title><p>a</p>`,
			"/x": `<!doctype html><title>X</title><p>x</p>`,
			"/c": `<!doctype html><title>C</title><p>c</p>`,
			"/b": `<!doctype html><title>B</title><script>` + extra + `addEventListener('pagehide', function() { if (window.arm) history.pushState(null, '', '/b2'); });</script><p>b</p>`,
		}
		s := newBFServer(t, pages)
		tp := newWebPage(t)
		tp.load(s.URL + "/b")
		tp.load(s.URL + "/x")
		tp.load(s.URL + "/a")
		tp.goBackTo("/x")
		tp.goBackTo("/b")
		tp.Eval(`window.arm = 1; history.go(2)`)
		tp.waitFor("forward to /a", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/a") && d.ds.loadFired })
		tp.idle()
		var idx, n int
		tp.do(func(d *Doc) { idx, n = d.ds.p.histIdx, len(d.ds.p.hist) })
		if idx != 2 || n != 3 {
			t.Errorf("unload=%v: history index %d of %d after the traversal, want 2 of 3", unload, idx, n)
		}
		tp.load(s.URL + "/c")
		if got := evalJS(tp, `[location.pathname, history.length, document.title]`); got != `["/c",4,"C"]` {
			t.Errorf("unload=%v: after a navigation: %s", unload, got)
		}
		tp.do(func(d *Doc) {
			if d.ds.p.panics != 0 {
				t.Errorf("unload=%v: %d panics", unload, d.ds.p.panics)
			}
		})
	}
}
