package engine

import (
	"context"
	"image"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"browser/internal/retain"
)

// leakPages exercise the page features that hold process-wide state:
// @font-face (layout's font caches), blob: URLs (the process blob store),
// frames, timers, observers, storage, broadcast channels, workers.
var leakPages = map[string]string{
	"/": `<!doctype html><html><head><style>
@font-face{font-family:F;src:url(/missing.woff2)}
@font-face{font-family:G;src:local(NoSuchFont)}
body{font-family:F,G,sans-serif}
@keyframes k{from{opacity:0}to{opacity:1}} h1{animation:k 1s infinite}
</style></head><body><h1>leak</h1><iframe src="/frame"></iframe><iframe srcdoc="<p>x</p>"></iframe>
<svg width=50 height=50><foreignObject width=50 height=50><div xmlns="http://www.w3.org/1999/xhtml">f</div></foreignObject></svg>
<canvas id=c></canvas>
<script>
window.big = []; for (let i = 0; i < 20000; i++) window.big.push({i: i, s: "s" + i});
for (let i = 0; i < 300; i++) { const p = document.createElement('p'); p.textContent = 'para ' + i; document.body.appendChild(p); }
URL.createObjectURL(new Blob(['x'.repeat(200000)]));
setInterval(function(){}, 30); setTimeout(function(){}, 100000);
requestAnimationFrame(function f(){ requestAnimationFrame(f); });
new IntersectionObserver(function(){}).observe(document.body);
new MutationObserver(function(){}).observe(document.body, {childList: true});
new BroadcastChannel('leak').onmessage = function(){};
localStorage.setItem('k', 'v');
document.getElementById('c').getContext('2d').fillText('t', 1, 10);
fetch('/frame').then(r => r.text());
</script></body></html>`,
	"/frame": `<!doctype html><style>@font-face{font-family:H;src:url(/missing2.woff)} p{font-family:H}</style><p>frame</p><script>setInterval(function(){}, 50)</script>`,
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// docWatch tracks documents until they are collected.
type docWatch struct {
	created, freed atomic.Int64
	mu             sync.Mutex
	docs           []weak.Pointer[docState]
}

func (w *docWatch) add(ds *docState) {
	w.created.Add(1)
	runtime.AddCleanup(ds, func(struct{}) { w.freed.Add(1) }, struct{}{})
	w.mu.Lock()
	w.docs = append(w.docs, weak.Make(ds))
	w.mu.Unlock()
}

// addPage tracks the documents p holds now (its current document, its
// frames and the cached ones).
func (w *docWatch) addPage(ctx context.Context, p *Page) {
	p.Do(ctx, func(d *Doc) {
		for _, ds := range d.ds.p.allDocs() {
			w.add(ds)
		}
	})
}

func (w *docWatch) alive() int64 { return w.created.Load() - w.freed.Load() }

// leakWait is how long the leak tests wait for documents to be
// collected. Only a failing run waits that long: a passing one returns
// as soon as the documents are gone, however loaded the machine is.
const leakWait = 30 * time.Second

// wait collects until at most keep documents are alive or leakWait
// passed, and returns the number alive.
func (w *docWatch) wait(keep int64) int64 {
	deadline := time.Now().Add(leakWait)
	for {
		liveHeap()
		time.Sleep(10 * time.Millisecond) // cleanups run on their own goroutine
		if n := w.alive(); n <= keep || time.Now().After(deadline) {
			return n
		}
	}
}

// why reports what keeps (at most four of) the documents still alive:
// the reference paths from the GC roots (internal/retain).
func (w *docWatch) why() string {
	var addrs []uintptr
	w.mu.Lock()
	for _, d := range w.docs {
		if a := retain.Addr(d.Value()); a != 0 && len(addrs) < 4 {
			addrs = append(addrs, a)
		}
	}
	w.mu.Unlock()
	if len(addrs) == 0 {
		return ""
	}
	s, err := retain.Why(addrs...)
	if err != nil {
		return "retain: " + err.Error()
	}
	return "kept by:\n" + s
}

// TestClosedPagesAreFreed opens and closes pages with the real window
// bindings and checks that every closed page's documents are collected and
// that the heap returns to its baseline. Global caches keyed by a
// document's objects (font databases, nodes) or registries without
// per-page cleanup keep whole pages alive: 70 MB per page on real sites.
func TestClosedPagesAreFreed(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("heap measurements are meaningless under the race detector")
	}
	n := 50
	if testing.Short() {
		n = 12
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := leakPages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(body))
	}))
	defer srv.Close()

	var w docWatch
	open := func(track bool) {
		p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second,
			OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {}})
		p.Navigate(srv.URL + "/")
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		p.WaitIdle(ctx)
		p.Snapshot(false)
		if track {
			w.addPage(ctx, p)
		}
		cancel()
		p.Close() // returns once the page's event loop exited
	}
	// warm up process-wide lazy state (UA sheet, fonts, tables)
	for i := 0; i < 3; i++ {
		open(false)
	}
	base := liveHeap()
	for i := 0; i < n; i++ {
		open(true)
	}
	lost := w.wait(0)
	end := liveHeap()
	t.Logf("%d pages: heap %.1f MB -> %.1f MB; documents freed %d/%d", n, float64(base)/(1<<20), float64(end)/(1<<20), w.freed.Load(), w.created.Load())
	if w.created.Load() < int64(n) {
		t.Fatalf("only %d documents tracked for %d pages", w.created.Load(), n)
	}
	if lost > 0 {
		t.Errorf("%d of %d documents of closed pages were not freed after %v; %s", lost, w.created.Load(), leakWait, w.why())
	}
	if end > base+16<<20 {
		t.Errorf("heap grew from %.1f MB to %.1f MB after %d closed pages", float64(base)/(1<<20), float64(end)/(1<<20), n)
	}
}

// TestNavigatedAwayDocumentsAreFreed navigates one page through many
// documents: every document but the current one and those in the
// back/forward cache must be collected; once the cache is flushed (the
// eviction path), only the current one stays.
func TestNavigatedAwayDocumentsAreFreed(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := leakPages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second,
		OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {}})
	defer p.Close()
	var w docWatch
	const n = 10
	seen := map[*docState]bool{}
	for i := 0; i < n; i++ {
		p.Navigate(srv.URL + "/?n=" + string(rune('a'+i)))
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		p.WaitIdle(ctx)
		p.Snapshot(false)
		p.Do(ctx, func(d *Doc) {
			for _, ds := range d.ds.p.allDocs() {
				if !seen[ds] { // (cached documents are listed again)
					seen[ds] = true
					w.add(ds)
				}
			}
		})
		cancel()
	}
	seen = nil
	// the current document and its two frames stay, and so do the cached
	// ones (bfMaxEntries documents, three each); evicted ones are freed
	cached := 0
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	p.Do(ctx, func(d *Doc) { cached = d.BFCacheLen() })
	if cached != min(bfMaxEntries, n-1) {
		t.Errorf("%d documents in the back/forward cache, want %d", cached, min(bfMaxEntries, n-1))
	}
	keep := int64(3 + 3*cached)
	if lost := w.wait(keep); lost > keep {
		t.Errorf("%d of %d documents navigated away from (or evicted from the bfcache) were not freed", lost-keep, w.created.Load()-keep)
	}
	p.Do(ctx, func(d *Doc) { d.ds.p.bfFlush("cache-limit") })
	if lost := w.wait(3); lost > 3 {
		t.Errorf("%d of %d documents flushed from the back/forward cache were not freed", lost-3, w.created.Load()-3)
	}
}

// TestBFCacheClosedPageFreesCachedDocuments closes pages that hold
// documents in the back/forward cache: they are all collected.
func TestBFCacheClosedPageFreesCachedDocuments(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := leakPages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	var w docWatch
	var cachedTotal atomic.Int64
	for i := 0; i < 4; i++ {
		p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second,
			OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {}})
		for _, q := range []string{"/?x", "/?y", "/?z"} {
			p.Navigate(srv.URL + q)
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			p.WaitIdle(ctx)
			w.addPage(ctx, p)
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		p.Do(ctx, func(d *Doc) { cachedTotal.Add(int64(d.BFCacheLen())) })
		cancel()
		p.Close()
	}
	if cachedTotal.Load() == 0 {
		t.Fatal("nothing was cached")
	}
	if lost := w.wait(0); lost > 0 {
		t.Errorf("%d of %d documents of closed pages (cached ones included) were not freed after %v; %s", lost, w.created.Load(), leakWait, w.why())
	}
	if n := bfProcBytes.Load(); n != 0 {
		t.Errorf("process bfcache byte count %d after closing every page, want 0", n)
	}
}

// TestPendingTimersDoNotKeepClosedPages closes pages that left timers
// pending: a meta refresh an hour away (in the page and in a frame), the
// reader view's second probe (a page without an article), the tile
// cache trim check (a painted page). Their documents must be collected
// before any of those timers fires: a timer callback capturing the page
// or a document strongly keeps a closed page alive until then. The
// short timers are pushed an hour away so that the test does not depend
// on how fast a loaded machine collects.
func TestPendingTimersDoNotKeepClosedPages(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	defer func(r, q time.Duration) { readerReprobeDelay, tileTrimQuiet = r, q }(readerReprobeDelay, tileTrimQuiet)
	readerReprobeDelay, tileTrimQuiet = time.Hour, time.Hour
	pages := map[string]string{
		"/":      `<!doctype html><meta http-equiv=refresh content="3600"><p>not an article</p><iframe src="/frame"></iframe>`,
		"/frame": `<!doctype html><meta http-equiv=refresh content="3600;url=/frame?again"><p>frame</p>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	var w docWatch
	const n = 8
	for i := 0; i < n; i++ {
		p := NewPage(Config{Width: 400, Height: 300, OnFrame: func(*image.RGBA, image.Rectangle) {}})
		p.Navigate(srv.URL + "/")
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		p.WaitIdle(ctx)
		p.Snapshot(false)
		w.addPage(ctx, p)
		cancel()
		p.Close()
	}
	lost := w.wait(0) // (well before any of the timers fires)
	if w.created.Load() < 2*n {
		t.Fatalf("only %d documents tracked for %d pages with a frame", w.created.Load(), n)
	}
	if lost > 0 {
		t.Errorf("%d of %d documents of closed pages with pending timers were not freed; %s", lost, w.created.Load(), w.why())
	}
}
