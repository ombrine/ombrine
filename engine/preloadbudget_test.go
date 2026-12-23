package engine

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// preloadServer serves /p (the page from pageFn), /big (size zero bytes,
// gzip-compressed on the wire, cacheable), /big2?i (the same, uncached)
// and /r?i (a redirect to /big).
func preloadServer(t *testing.T, size int, page func() string) (*httptest.Server, *atomic.Int64) {
	var zb bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&zb, gzip.BestCompression)
	zw.Write(make([]byte, size))
	zw.Close()
	gz := zb.Bytes()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(page()))
		case "/r":
			http.Redirect(w, r, "/big", http.StatusFound)
		case "/big", "/big2":
			hits.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			if r.URL.Path == "/big" {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(gz)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// preloadHeld sums the bodies held by the document's preload cache.
func preloadHeld(d *Doc) (n int, bytes int64) {
	for _, f := range d.ds.preloads {
		n++
		if f.ready() && f.resp != nil {
			bytes += int64(len(f.resp.Body))
		}
	}
	for _, c := range d.ds.corsPreloads {
		n++
		if c.fut.ready() && c.fut.resp != nil {
			bytes += int64(len(c.fut.resp.Body))
		}
	}
	return
}

// Unconsumed preloads are bounded: <link rel=preload> to many distinct
// URLs of one small gzip response that inflates to 4 MiB used to keep
// every body for the document's lifetime (100 links of 8 MiB: 800 MiB).
func TestPreloadUnconsumedBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("inflates 240 MiB")
	}
	const n, size = 60, 4 << 20
	srv, _ := preloadServer(t, size, func() string {
		var b strings.Builder
		b.WriteString("<!DOCTYPE html>")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "<link rel=preload as=fetch href=/r?%d>", i)
		}
		return b.String()
	})
	tp := newWebPage(t)
	tp.load(srv.URL + "/p")
	var held, acct int64
	var entries int
	tp.do(func(d *Doc) {
		entries, held = preloadHeld(d)
		acct = d.ds.pl.held
	})
	runtime.GC()
	t.Logf("%d links: %d entries, %d MiB held (%d MiB accounted)", n, entries, held>>20, acct>>20)
	if held > maxPreloadHeldBytes || acct != held {
		t.Errorf("preloads hold %d bytes, accounted %d (budget %d)", held, acct, maxPreloadHeldBytes)
	}
}

// Preload keys ignore the fragment (as Chromium's): links that differ in
// it share one fetch and one entry.
func TestPreloadKeyIgnoresFragment(t *testing.T) {
	srv, hits := preloadServer(t, 1<<10, func() string {
		var b strings.Builder
		b.WriteString("<!DOCTYPE html>")
		for i := 0; i < 30; i++ {
			fmt.Fprintf(&b, "<link rel=preload as=fetch href=/big2#%d>", i)
		}
		return b.String()
	})
	tp := newWebPage(t)
	tp.load(srv.URL + "/p")
	var entries int
	tp.do(func(d *Doc) { entries, _ = preloadHeld(d) })
	if entries != 1 || hits.Load() != 1 {
		t.Errorf("30 links to one URL with fragments: %d entries, %d fetches; want 1 and 1", entries, hits.Load())
	}
}

// After the load event an unconsumed preload is dropped once it has been
// unused for preloadUnusedAfter, with Chromium's console warning for
// <link rel=preload>; a consumed one is not warned about.
func TestPreloadUnusedDropped(t *testing.T) {
	old := preloadUnusedAfter
	preloadUnusedAfter = 50 * time.Millisecond
	t.Cleanup(func() { preloadUnusedAfter = old })
	srv, _ := preloadServer(t, 1<<10, func() string {
		return `<!DOCTYPE html><link rel=preload as=fetch href=/big2?a crossorigin><link rel=preload as=image href=/big2?b>
<link rel=preload as=image href=/big2?used><img src=/big2?used>`
	})
	tp := newWebPage(t)
	tp.load(srv.URL + "/p")
	tp.waitFor("preloads dropped", func(d *Doc) bool {
		n, _ := preloadHeld(d)
		return n == 0 && len(d.ds.pl.ents) == 0
	})
	tp.waitFor("warnings", func(d *Doc) bool {
		return len(tp.logs.get("warn The resource")) >= 2
	})
	for _, w := range tp.logs.get("warn The resource") {
		if !strings.Contains(w, "was preloaded using link preload but not used") || strings.Contains(w, "?used") {
			t.Errorf("warning %q", w)
		}
	}
}

// A burst of fetches queued before any response arrived cannot take a
// document past its byte cap: the fetcher refuses queued jobs once the
// bodies received reach maxBytesPerDoc (100 images of 8 MiB used to keep
// 800 MiB against the 256 MiB cap).
func TestDocByteCapAtDequeue(t *testing.T) {
	if testing.Short() {
		t.Skip("inflates up to 300 MiB")
	}
	const n, size = 100, 4 << 20
	srv, hits := preloadServer(t, size, func() string {
		var b strings.Builder
		b.WriteString("<!DOCTYPE html>")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "<img src=/big2?%d>", i)
		}
		return b.String()
	})
	tp := newWebPage(t)
	tp.load(srv.URL + "/p")
	var got int64
	tp.do(func(d *Doc) { got = docBytesOf(d.ds.ctx).n.Load() })
	t.Logf("%d images of %d MiB: %d fetched, %d MiB received", n, size>>20, hits.Load(), got>>20)
	if got > maxBytesPerDoc+maxConcurrent*size {
		t.Errorf("document received %d MiB (cap %d MiB)", got>>20, maxBytesPerDoc>>20)
	}
	if hits.Load() >= n {
		t.Errorf("all %d images were fetched", n)
	}
}
