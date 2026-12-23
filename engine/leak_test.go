package engine

import (
	"context"
	"image"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/metrics"
	"sync/atomic"
	"testing"
	"time"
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

	var created, freed atomic.Int64
	open := func() {
		p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second,
			OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {}})
		p.Navigate(srv.URL + "/")
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		p.WaitIdle(ctx)
		p.Snapshot(false)
		p.Do(ctx, func(d *Doc) {
			for _, ds := range d.ds.p.allDocs() {
				created.Add(1)
				runtime.AddCleanup(ds, func(struct{}) { freed.Add(1) }, struct{}{})
			}
		})
		cancel()
		p.Close()
	}
	// warm up process-wide lazy state (UA sheet, fonts, tables)
	for i := 0; i < 3; i++ {
		open()
	}
	base := liveHeap()
	for i := 0; i < n; i++ {
		open()
	}
	var end uint64
	deadline := time.Now().Add(5 * time.Second)
	for {
		end = liveHeap()
		time.Sleep(20 * time.Millisecond) // cleanups run on their own goroutine
		if freed.Load() >= created.Load()-1 || time.Now().After(deadline) {
			break
		}
	}
	t.Logf("%d pages: heap %.1f MB -> %.1f MB; documents freed %d/%d", n, float64(base)/(1<<20), float64(end)/(1<<20), freed.Load(), created.Load())
	if created.Load() < int64(n) {
		t.Fatalf("only %d documents tracked for %d pages", created.Load(), n)
	}
	// the last page's documents may still be referenced from stacks
	if lost := created.Load() - freed.Load(); lost > 3 {
		t.Errorf("%d of %d documents of closed pages were not freed", lost, created.Load())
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
	var created, freed atomic.Int64
	const n = 10
	for i := 0; i < n; i++ {
		p.Navigate(srv.URL + "/?n=" + string(rune('a'+i)))
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		p.WaitIdle(ctx)
		p.Snapshot(false)
		p.Do(ctx, func(d *Doc) {
			for _, ds := range d.ds.p.allDocs() {
				created.Add(1)
				runtime.AddCleanup(ds, func(struct{}) { freed.Add(1) }, struct{}{})
			}
		})
		cancel()
	}
	waitFreed := func(keep int64) int64 {
		deadline := time.Now().Add(5 * time.Second)
		for {
			liveHeap()
			time.Sleep(20 * time.Millisecond)
			if freed.Load() >= created.Load()-keep || time.Now().After(deadline) {
				return created.Load() - freed.Load()
			}
		}
	}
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
	if lost := waitFreed(keep); lost > keep {
		t.Errorf("%d of %d documents navigated away from (or evicted from the bfcache) were not freed", lost-keep, created.Load()-keep)
	}
	p.Do(ctx, func(d *Doc) { d.ds.p.bfFlush("cache-limit") })
	if lost := waitFreed(3); lost > 3 {
		t.Errorf("%d of %d documents flushed from the back/forward cache were not freed", lost-3, created.Load()-3)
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
	var created, freed, cachedTotal atomic.Int64
	for i := 0; i < 4; i++ {
		p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second,
			OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {}})
		for _, q := range []string{"/?x", "/?y", "/?z"} {
			p.Navigate(srv.URL + q)
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			p.WaitIdle(ctx)
			p.Do(ctx, func(d *Doc) {
				for _, ds := range d.ds.p.allDocs() {
					created.Add(1)
					runtime.AddCleanup(ds, func(struct{}) { freed.Add(1) }, struct{}{})
				}
			})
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
	deadline := time.Now().Add(5 * time.Second)
	for freed.Load() < created.Load()-3 && time.Now().Before(deadline) {
		liveHeap()
		time.Sleep(20 * time.Millisecond)
	}
	if lost := created.Load() - freed.Load(); lost > 3 {
		t.Errorf("%d of %d documents of closed pages (cached ones included) were not freed", lost, created.Load())
	}
	if n := bfProcBytes.Load(); n != 0 {
		t.Errorf("process bfcache byte count %d after closing every page, want 0", n)
	}
}
