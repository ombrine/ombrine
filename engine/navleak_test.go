package engine

import (
	"context"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"browser/contentblock"
	"browser/internal/retain"
	"browser/netload"
	"browser/platform"
	"browser/profile"
	"browser/webapi"
)

// Retainers found with "membench nav" (one tab through ten recorded
// sites, then closed): the live heap grew from 0.6 GB to 3.3 GB, 19
// destroyed documents stayed reachable while the tab was open, and 1.9 GB
// stayed after the tab was closed.

// TestPolicyStateDoesNotKeepDestroyedDocuments: the GPU WebGL and
// hardware video policies remember which documents asked
// (pageGPU.decided, pageHWV.blocked, and the top-level document of the
// last ask). They were pruned only once 64 documents had asked, so every
// document that created a WebGL context stayed reachable, with its
// frames, DOM, style and script heap, after the tab had left it and after
// the back/forward cache had evicted it.
func TestPolicyStateDoesNotKeepDestroyedDocuments(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	s := newServer(t, map[string]string{
		"/a": `<!doctype html><p>a</p><iframe src="/f"></iframe><script>window.big = new Array(1000).fill("x")</script>`,
		"/f": `<!doctype html><p>frame</p>`,
		"/b": `<!doctype html><p>b</p>`,
	})
	tp := newWebPage(t)
	var w docWatch
	const n = 4
	for i := 0; i < n; i++ {
		tp.load(fmt.Sprintf("%s/a?%d", s.URL, i))
		tp.do(func(d *Doc) {
			p := d.ds.p
			for _, ds := range p.allDocs() {
				w.add(ds)
				p.gpuNoteDecision(ds, false) // what creating a WebGL context in ds does
				p.hwvNoteBlocked(ds)         // and a video that needs a hardware decoder
				p.hwv.top.Store(ds.topDoc())
			}
		})
	}
	tp.load(s.URL + "/b")
	// (the eviction path: the documents are destroyed)
	tp.do(func(d *Doc) { d.ds.p.bfFlush("cache-limit") })
	if w.created.Load() < 2*n {
		t.Fatalf("only %d documents tracked", w.created.Load())
	}
	if lost := w.wait(0); lost > 0 {
		t.Errorf("%d of %d destroyed documents are still reachable; %s", lost, w.created.Load(), w.why())
	}
	tp.do(func(d *Doc) {
		p := d.ds.p
		if len(p.gpu.decided) != 0 || len(p.hwv.blocked) != 0 || p.gpu.webglTop.Load() != nil || p.hwv.top.Load() != nil {
			t.Errorf("policy state after the documents were destroyed: %d GPU decisions, %d blocked videos, tops %v %v",
				len(p.gpu.decided), len(p.hwv.blocked), p.gpu.webglTop.Load() != nil, p.hwv.top.Load() != nil)
		}
	})
}

// watchBackend is a capture backend whose device watchers are counted
// and, like the real ones (a goroutine per subscription, or a list),
// keep their callback until cancelled.
type watchBackend struct {
	platform.CaptureBackend
	mu   sync.Mutex
	next int
	fns  map[int]func()
}

func (b *watchBackend) WatchDevices(fn func()) (cancel func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	id := b.next
	b.fns[id] = fn
	return func() {
		b.mu.Lock()
		delete(b.fns, id)
		b.mu.Unlock()
	}
}

func (b *watchBackend) active() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.fns)
}

// pageFreed waits until the page behind wp is collected and reports what
// keeps it otherwise.
func pageFreed(t *testing.T, what string, wp weak.Pointer[Page]) {
	t.Helper()
	deadline := time.Now().Add(leakWait)
	for wp.Value() != nil && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if a := retain.Addr(wp.Value()); a != 0 {
		why, err := retain.Why(a)
		t.Errorf("%s: the closed page is still reachable:\n%s%v", what, why, err)
	}
}

// TestDeviceWatcherDoesNotKeepClosedPage: a document that touches
// navigator.mediaDevices subscribes the page to the platform's device
// changes. The subscription was only cancelled by a task posted to the
// page's loop, which a closing page no longer runs: the platform's
// watcher (a goroutine on Linux) kept the closed page, and everything it
// still referenced, for the rest of the run.
func TestDeviceWatcherDoesNotKeepClosedPage(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	set := fakeCapture(t)
	wb := &watchBackend{CaptureBackend: set, fns: map[int]func(){}}
	restore := platform.SetCaptureBackend(wb)
	defer restore()
	s := newServer(t, map[string]string{
		"/md": `<!doctype html><p>devices</p><script>
if (navigator.mediaDevices) navigator.mediaDevices.ondevicechange = function(){};
console.log("md:" + !!navigator.mediaDevices)</script>`,
		"/b": `<!doctype html><p>b</p>`,
	})
	open := func() *Page {
		p := NewPage(Config{Width: 400, Height: 300, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second})
		p.Navigate(s.URL + "/md")
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		p.WaitIdle(ctx)
		return p
	}

	// closed while the document is current
	p := open()
	if wb.active() != 1 {
		t.Fatalf("%d device watchers after navigator.mediaDevices, want 1", wb.active())
	}
	wp := weak.Make(p)
	p.Close()
	p = nil
	if n := wb.active(); n != 0 {
		t.Errorf("%d device watchers after the page closed, want 0", n)
	}
	pageFreed(t, "closed with the document current", wp)

	// the document is destroyed first (evicted from the back/forward
	// cache): its page stops watching
	p = open()
	p.Navigate(s.URL + "/b")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	p.WaitIdle(ctx)
	p.Do(ctx, func(d *Doc) { d.ds.p.bfFlush("cache-limit") })
	if n := wb.active(); n != 0 {
		t.Errorf("%d device watchers after the document was destroyed, want 0", n)
	}
	wp = weak.Make(p)
	p.Close()
	p = nil
	pageFreed(t, "closed after the document was destroyed", wp)
}

// tabChoices stands for a ui tab: it holds its page, and its method is
// the page's Config.SiteJSTier (ui tabJS.lookup).
type tabChoices struct {
	page  *Page
	calls int
	mu    sync.Mutex
}

func (c *tabChoices) lookup(*url.URL) (profile.JSTier, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return profile.JSBlocked, true
}

// TestSWRegistryDoesNotKeepFirstPage: the profile's service worker
// registry is configured from the first page that needs it and lives as
// long as any page of the profile. Its settings held that page's
// Config.SiteJSTier, the first tab's own callback, so the first tab of
// a session and its page were never freed after the tab was closed. The
// callback still answers while that page is open.
func TestSWRegistryDoesNotKeepFirstPage(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	if windowFactory == nil {
		t.Skip("webapi not linked")
	}
	prof := profile.OpenInMemory()
	defer prof.Close()
	s := newServer(t, map[string]string{"/p": `<!doctype html><p>page</p><script>window.x = 1</script>`})
	open := func(tc *tabChoices) *Page {
		cfg := Config{Width: 400, Height: 300, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second, Profile: prof}
		if tc != nil {
			cfg.SiteJSTier = tc.lookup
		}
		p := NewPage(cfg)
		if tc != nil {
			tc.page = p
		}
		p.Navigate(s.URL + "/p")
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		p.WaitIdle(ctx)
		return p
	}
	tc := &tabChoices{}
	first := open(tc)
	reg := first.swRegistry()
	if reg == nil {
		t.Fatal("no service worker registry")
	}
	second := open(nil) // keeps the registry alive
	defer second.Close()
	if second.swRegistry() != reg {
		t.Fatal("the pages of one profile do not share the registry")
	}
	// while the first page is open, its tab's choice applies
	var cfg webapi.SWConfig
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	first.Do(ctx, func(d *Doc) { cfg = d.ds.p.swConfig() })
	key := webapi.SWKey{TopSite: "https://a.example", Origin: "https://a.example"}
	script, _ := url.Parse("https://a.example/sw.js")
	if cfg.ScriptAllowed(key, script) {
		t.Error("the open page's JavaScript choice (blocked) was not applied")
	}
	tc.mu.Lock()
	calls := tc.calls
	tc.mu.Unlock()
	if calls == 0 {
		t.Error("the open page's SiteJSTier was not asked")
	}
	wp := weak.Make(first)
	first.Close()
	// once closed, its choices no longer apply
	if !cfg.ScriptAllowed(key, script) {
		t.Error("a closed page's JavaScript choice still applies to the registry")
	}
	first, tc = nil, nil
	pageFreed(t, "first page of the profile", wp)
	runtime.KeepAlive(cfg)
	runtime.KeepAlive(reg)
}

// TestStreamedFetchResponseDoesNotKeepClosedPage: a Response whose body
// streamed in (fetch of anything not complete at its headers) has a
// cleanup that closes the network side when the Response is garbage.
// The cleanup's argument referenced the window (the resource timing
// callback), so a window that kept such a Response reachable (a variable,
// a cache of responses) was kept by its own cleanup: after the page was
// closed, its window, script heap, documents and Page were never freed,
// and no heap dump showed why.
func TestStreamedFetchResponseDoesNotKeepClosedPage(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	if windowFactory == nil {
		t.Skip("webapi not linked")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><p>fetch</p><script>
window.kept = [];
function get(u, done) { return fetch(u).then(function(r) { window.kept.push(r); return done ? r.text() : null }) }
Promise.all([get("/stream", true), get("/stream?unread", false)]).then(function(a) { console.log("read:" + a[0].length) });
</script>`)
		case "/stream":
			w.Header().Set("Content-Type", "text/plain")
			for i := 0; i < 4; i++ {
				io.WriteString(w, strings.Repeat("x", 1000))
				w.(http.Flusher).Flush()
				time.Sleep(20 * time.Millisecond)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var logs logRecorder
	p := NewPage(Config{Width: 400, Height: 300, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second, OnConsole: logs.add})
	p.Navigate(srv.URL + "/")
	deadline := time.Now().Add(testTimeout)
	for len(logs.get("log read:4000")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(logs.get("log read:4000")) == 0 {
		t.Fatalf("the streamed body was not read: %v", logs.get(""))
	}
	var w docWatch
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	w.addPage(ctx, p)
	cancel()
	wp := weak.Make(p)
	p.Close()
	p = nil
	pageFreed(t, "page that kept streamed Responses", wp)
	if lost := w.wait(0); lost > 0 {
		t.Errorf("%d documents of the closed page are still alive; %s", lost, w.why())
	}
}

// TestWindowProxyCacheDoesNotKeepClosedFrames: a window caches the
// WindowProxy of every other window it has seen (iframe.contentWindow,
// frames[i], event.source), keyed by that window. Entries were never
// dropped, so the top window of a page whose frames reload (ads, embeds,
// a single-page app's hidden frames) kept every document those frames
// ever showed until the page itself was left. The proxy of a closed
// window still keeps its identity while script holds it.
func TestWindowProxyCacheDoesNotKeepClosedFrames(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><button id="go" style="width:200px;height:50px">go</button><iframe id="f" src="/f?0"></iframe><script>
var n = 0, f = document.getElementById("f"), first = null;
f.onload = function() {
  var w = f.contentWindow;        // a WindowProxy in this window's cache
  if (n == 0) first = w;          // kept by script: stays the same object
  console.log("frame:" + n + ":" + w.length + ":" + (frames[0] === w));
};
document.getElementById("go").onclick = function() { n++; f.src = "/f?" + n };
function check() { console.log("first:" + first.closed + ":" + (first === first.window ? "self" : "other")) }
</script>`,
		"/f": `<!doctype html><p>frame</p><script>window.big = new Array(1000).fill("x")</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	var w docWatch
	seen := map[weak.Pointer[docState]]bool{}
	note := func() {
		tp.do(func(d *Doc) {
			for _, ds := range d.ds.p.allDocs() {
				if k := weak.Make(ds); !seen[k] {
					seen[k] = true
					w.add(ds)
				}
			}
		})
	}
	const n = 8
	for i := 0; i <= n; i++ {
		if i > 0 {
			tp.click("go")
		}
		want := fmt.Sprintf("log frame:%d:0:true", i)
		tp.waitFor(want, func(*Doc) bool { return len(tp.logs.get(want)) > 0 })
		note()
	}
	if got := w.created.Load(); got != n+2 {
		t.Fatalf("%d documents tracked, want %d", got, n+2)
	}
	// alive: the top document, the frame's current document, and the
	// frame's first one, whose WindowProxy the page's script still holds
	if alive := w.wait(3); alive > 3 {
		t.Errorf("%d of %d documents are alive, want 3 (top, current frame, the one script holds); %s", alive, w.created.Load(), w.why())
	}
}

// TestFrameNavigationContextDoesNotKeepDocument: the context of a frame
// navigation carried the frame element. A timer of a context derived
// from it (a fetch timeout) stays in the runtime's timer heap until its
// deadline, also once stopped, so the element's document, with its frame
// tree, DOM and script heap, stayed alive for that long after the page
// had left it: minutes for the slow requests of real pages.
func TestFrameNavigationContextDoesNotKeepDocument(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	s := newServer(t, map[string]string{
		"/a": `<!doctype html><p>a</p><iframe id="f" src="/f"></iframe>`,
		"/f": `<!doctype html><p>frame</p>`,
		"/b": `<!doctype html><p>b</p>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	var w docWatch
	tp.do(func(d *Doc) {
		for _, ds := range d.ds.p.allDocs() {
			w.add(ds)
		}
		// what a fetch of the frame's navigation leaves behind: a timeout
		// far in the future on a context derived from the navigation's
		// (never cancelled here: cancelling stops the timer, which the
		// runtime removes from its heap whenever it gets to it)
		el := d.ds.doc.GetElementByID("f")
		if el == nil {
			t.Fatal("no frame element")
		}
		ctx, cancel := context.WithTimeout(withSWFrame(context.Background(), el), time.Hour)
		t.Cleanup(cancel)
		_ = ctx
	})
	tp.load(s.URL + "/b")
	tp.do(func(d *Doc) { d.ds.p.bfFlush("cache-limit") })
	if lost := w.wait(0); lost > 0 {
		t.Errorf("%d of %d destroyed documents are still reachable; %s", lost, w.created.Load(), w.why())
	}
}

// TestClosedPageKeepsNoDocument: a closed Page that something still
// references (a tab record, a queued callback, a registry) is a few
// kilobytes, not its last document: the compositor's scroll latency
// state kept the document last presented.
func TestClosedPageKeepsNoDocument(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	s := newServer(t, map[string]string{
		"/a": `<!doctype html><body style="margin:0;background:#0a0"><p>a</p><div style="height:3000px"></div><script>window.big = new Array(1000).fill("x")</script>`,
	})
	for _, mobile := range []bool{false, true} {
		closedPageKeepsNoDocument(t, s.URL+"/a", mobile)
	}
}

func closedPageKeepsNoDocument(t *testing.T, u string, mobile bool) {
	tp := newWebPage(t, func(c *Config) { c.MobileViewport = mobile }) // (a phone's visual viewport state names its document too)
	tp.load(u)
	tp.waitPixel("the page painted", 300, 200, color.RGBA{0, 0xaa, 0, 0xff})
	tp.SendInput(platform.WheelEvent{X: 100, Y: 100, DY: 120})
	tp.waitFor("scrolled", func(d *Doc) bool { return d.ds.scrollY > 0 })
	tp.idle()
	var w docWatch
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	w.addPage(ctx, tp.Page)
	cancel()
	tp.Close()
	if lost := w.wait(0); lost > 0 {
		t.Errorf("mobile viewport %v: %d documents of the closed page are still alive while the Page is referenced; %s", mobile, lost, w.why())
	}
	runtime.KeepAlive(tp)
}

// TestContentBlockerDoesNotKeepClosedPage: a page registers with the
// content blocker to hear of new filter lists. The blocker drops a
// listener only when it is next called, at the next change of the lists
// or of the user's filters, which in most runs never comes: every tab
// that had loaded a web page stayed in memory after it was closed (on a
// phone, 240 MB of script heap, images and styles behind one closed tab).
func TestContentBlockerDoesNotKeepClosedPage(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	s := newServer(t, map[string]string{
		"/a": `<!doctype html><p>a</p><script>window.big = new Array(1000).fill("x")</script>`,
	})
	if windowFactory == nil {
		t.Skip("webapi not linked")
	}
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	p := NewPage(Config{Width: 400, Height: 300, ScriptingEnabled: true, Loader: l})
	p.Navigate(s.URL + "/a")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	err := p.WaitIdle(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if !p.cb.listening.Load() {
		t.Fatal("the page did not register with the content blocker")
	}
	if n := svc.Listeners(); n != 1 {
		t.Fatalf("content blocker listeners = %d, want 1", n)
	}
	wp := weak.Make(p)
	p.Close()
	p = nil
	if n := svc.Listeners(); n != 0 {
		t.Errorf("content blocker listeners after the page closed = %d, want 0", n)
	}
	pageFreed(t, "page registered with the content blocker", wp)
	runtime.KeepAlive(svc)
	runtime.KeepAlive(l)
}

// TestConnTraceDoesNotKeepFetchJob: the connection trace that learns an
// origin's protocol is a value of the request's context, which the HTTP
// transport keeps with the connection it dialled for the request. Its
// closure held the fetch job, whose request carries the document's
// redirect hooks: destroyed documents and a closed page stayed alive
// behind pooled connections (on a phone, 12 documents a minute after
// the tab was closed).
func TestConnTraceDoesNotKeepFetchJob(t *testing.T) {
	f := newFetcher(netload.NewLoader())
	u, err := url.Parse("https://example.test/x")
	if err != nil {
		t.Fatal(err)
	}
	wj, wd, ctx := connTraceOfDroppedJob(f, u)
	tr := httptrace.ContextClientTrace(ctx)
	if tr == nil || tr.GotConn == nil {
		t.Fatal("no connection trace for an origin of unknown protocol")
	}
	deadline := time.Now().Add(10 * time.Second)
	for (wj.Value() != nil || wd.Value() != nil) && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if wj.Value() != nil || wd.Value() != nil {
		t.Errorf("the context of a request keeps its fetch job (%v) and what the job references (%v)", wj.Value() != nil, wd.Value() != nil)
	}
	// the trace still does its work
	tr.GotConn(httptrace.GotConnInfo{})
	f.mu.Lock()
	got := f.proto["example.test"]
	f.mu.Unlock()
	if got != protoH1 {
		t.Errorf("protocol recorded = %d, want %d", got, protoH1)
	}
	runtime.KeepAlive(ctx)
}

// traceDoc stands for what a request's hooks reference. (It has a
// pointer and is larger than 16 bytes: the allocator packs smaller
// pointer-free objects together, and a weak pointer to one of them
// stays set for as long as its neighbours live.)
type traceDoc struct {
	self *traceDoc
	n    int
	pad  [48]byte
}

// connTraceOfDroppedJob returns the trace context of a fetch job that
// nothing else references any more, with weak pointers to the job and to
// what it references. Not inlined: the job must not stay on the caller's
// frame.
//
//go:noinline
func connTraceOfDroppedJob(f *fetcher, u *url.URL) (weak.Pointer[fetchJob], weak.Pointer[traceDoc], context.Context) {
	d := &traceDoc{}
	d.self = d
	j := &fetchJob{ctx: context.Background(), host: "example.test"}
	j.req.URL = u
	j.done = func() { d.n++ }
	return weak.Make(j), weak.Make(d), f.connTrace(context.Background(), j)
}
