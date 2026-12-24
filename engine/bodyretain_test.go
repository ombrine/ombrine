package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
	"weak"

	"browser/internal/retain"
	"browser/netload"
)

// bodyWatch is a fetch observer that remembers, weakly, the body of
// every response the loader handed out.
type bodyWatch struct {
	mu sync.Mutex
	m  map[string]weak.Pointer[byte] // by URL path
}

func (w *bodyWatch) ObserveFetch(ctx context.Context, req *netload.Request) (func(*netload.Response, error), error) {
	return func(resp *netload.Response, err error) {
		if resp == nil || resp.URL == nil || len(resp.Body) == 0 {
			return
		}
		w.mu.Lock()
		w.m[resp.URL.Path] = weak.Make(&resp.Body[0])
		w.mu.Unlock()
	}, nil
}

func (w *bodyWatch) add(name string, p *byte) {
	w.mu.Lock()
	w.m[name] = weak.Make(p)
	w.mu.Unlock()
}

// alive lists the watched bodies that are still reachable.
func (w *bodyWatch) alive() (names []string, addrs []uintptr) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for name, wp := range w.m {
		if p := wp.Value(); p != nil {
			names = append(names, name)
			addrs = append(addrs, uintptr(unsafe.Pointer(p)))
		}
	}
	sort.Strings(names)
	return names, addrs
}

func (w *bodyWatch) seen(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.m[name]
	return ok
}

// A loaded document must not keep the bytes it was made from: the raw
// bodies of its scripts and style sheets (decoded and compiled or
// parsed long ago) and the text of its own markup. They used to stay
// for the document's lifetime: executed deferred scripts through the
// array of docState.deferred (with their compiled code), consumed
// preloads through preloadMem.order, style sheets through
// sheetLoad.fut, the markup through the preload scanner's attribute
// storage. Measured on real sites: 17 MB of bodies and 28 MB of
// compiled code for one bsky.app tab, 36 MB of bodies and 8 MB of
// markup in a ten-tab mix.
func TestLoadedDocumentReleasesSourceBytes(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("collection timing is meaningless under the race detector")
	}
	const big = 1 << 20
	pad := strings.Repeat("x", big)
	js := func(name string) string { return "/*" + pad + "*/ console.log('ran:" + name + "')" }
	var attrs strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&attrs, `<a href="#s%d" title="title %d" class="k%d" data-n="%d">link %d</a> `, i, i, i%7, i, i)
	}
	pieces := []string{
		`<!DOCTYPE html><html><head><meta charset="utf-8"><title>retain</title>
<meta name="referrer" content="strict-origin-when-cross-origin">
<link rel="stylesheet" href="/big.css">
<link rel="preload" as="script" href="/pre.js">
<script defer src="/defer.js"></script>
<script type="module" src="/mod.js"></script>
<script async src="/async.js"></script>
<script src="/sync.js"></script>
</head><body><p id="p">text</p>`,
		attrs.String() + `<picture><source srcset="/none-2x.png 2x" media="(min-width: 99999px)"><source srcset="/none-1x.png" media="(min-width: 1px)" type="image/png"><img alt="" width="1" height="1"></picture>
<img srcset="/i1.png 1x, /i2.png 2x" sizes="(max-width: 600px) 100vw, 50vw" src="/i0.png" alt="" width="1" height="1">`,
		`<!--` + pad + `--><div id="end" title="last" data-k="v">end</div>
<script>console.log("markup-in");
setTimeout(function () { var s = document.createElement("script"); s.src = "/pre.js"; document.head.appendChild(s); }, 300);</script>
</body></html>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			for _, p := range pieces {
				w.Write([]byte(p))
				w.(http.Flusher).Flush()
				time.Sleep(30 * time.Millisecond)
			}
		case "/big.css":
			w.Header().Set("Content-Type", "text/css")
			w.Header().Set("Cache-Control", "max-age=600")
			w.Write([]byte("@import url(/imp.css);\n/*" + pad + "*/\n#p{color:rgb(1,2,3)}"))
		case "/imp.css":
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte("/*" + pad + "*/\n#end{color:rgb(4,5,6)}"))
		case "/defer.js", "/mod.js", "/async.js", "/sync.js", "/pre.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Cache-Control", "max-age=600")
			w.Write([]byte(js(strings.TrimSuffix(r.URL.Path[1:], ".js"))))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	watch := &bodyWatch{m: map[string]weak.Pointer[byte]{}}
	l := netload.NewLoader()
	l.Observer = watch
	var tp *testPage
	tp = newWebPage(t, func(c *Config) {
		c.Loader = l
		logs := c.OnConsole
		c.OnConsole = func(level, msg string) {
			logs(level, msg)
			// on the loop goroutine, while the last piece is parsed: the
			// text the parser and the preload scanner work on
			if msg == "markup-in" && tp != nil && tp.Page.cur != nil {
				if src := tp.Page.cur.parseSrc; len(src) > big {
					watch.add("markup", unsafe.StringData(src))
				}
			}
		}
	})
	tp.load(srv.URL + "/p")
	for _, name := range []string{"sync", "defer", "mod", "async", "pre"} {
		deadline := time.Now().Add(testTimeout)
		for !tp.logs.has("log ran:"+name) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !tp.logs.has("log ran:" + name) {
			t.Fatalf("script %s did not run; logs: %.300v", name, tp.logs.get(""))
		}
	}
	tp.idle()
	for _, name := range []string{"/big.css", "/imp.css", "/defer.js", "/mod.js", "/async.js", "/sync.js", "/pre.js", "markup"} {
		if !watch.seen(name) {
			t.Fatalf("%s was not observed (the test no longer measures it)", name)
		}
	}

	// the document is alive and styled by both sheets; its loads still
	// answer what is asked of them after the bytes went
	var links, imports int
	var clean, known, scanFreed, orderClean bool
	tp.do(func(d *Doc) {
		ds := d.ds
		for link, sl := range ds.sheets {
			links++
			if !sl.applied || sl.sheet == nil || len(sl.sheet.Rules) == 0 || sl.fut == nil || sl.fut.resp == nil || sl.fut.resp.Body != nil {
				t.Errorf("<link> sheet load after the load event: applied=%v sheet=%v", sl.applied, sl.sheet != nil)
			}
			clean, known = ds.sheetOriginClean(link)
		}
		for _, sl := range ds.imports {
			imports++
			if !sl.applied || sl.fut == nil || sl.fut.resp == nil || sl.fut.resp.Body != nil {
				t.Errorf("@import sheet load after the load event: applied=%v", sl.applied)
			}
		}
		scanFreed = ds.stream != nil && cap(ds.stream.scan.attrBuf) == 0 && ds.stream.scan.sources == nil
		orderClean = true
		for _, f := range ds.pl.order {
			if f != nil && ds.pl.ents[f] == nil {
				orderClean = false // a consumed preload still listed
			}
		}
		if n := len(ds.deferred); n != 0 {
			t.Errorf("%d deferred scripts left after the load", n)
		}
	})
	if links != 1 || imports != 1 {
		t.Errorf("%d <link> and %d @import sheet loads, want 1 and 1", links, imports)
	}
	if !clean || !known {
		t.Errorf("sheetOriginClean of the same-origin <link> after the load = (%v, %v), want (true, true)", clean, known)
	}
	if !scanFreed {
		t.Error("the preload scanner still holds its attribute storage after the stream ended")
	}
	if !orderClean {
		t.Error("a consumed preload is still listed in preloadMem.order")
	}

	deadline := time.Now().Add(leakWait)
	var names []string
	var addrs []uintptr
	for {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		if names, addrs = watch.alive(); len(names) == 0 || time.Now().After(deadline) {
			break
		}
	}
	if len(names) > 0 {
		why, err := retain.Why(addrs[:min(len(addrs), 4)]...)
		if err != nil {
			why = "retain: " + err.Error()
		}
		t.Errorf("the loaded document keeps the bytes of %v alive (1 MiB each); kept by:\n%s", names, why)
	}
	runtime.KeepAlive(tp)
}

func TestFutureWithoutBody(t *testing.T) {
	u := mustURL(t, "https://a.test/x.css")
	resp := &netload.Response{URL: u, Status: 200, Header: http.Header{"X-A": {"1"}}, Body: []byte("body"), ContentType: "text/css"}
	f := newFuture("https://a.test/x.css")
	f.refPol, f.sriInteg = "origin", "sha256-x"
	if got := f.withoutBody(); got != f {
		t.Error("a pending future must be returned as is")
	}
	f.resolve(resp, nil)
	g := f.withoutBody()
	if g == f || g.resp == resp || g.resp.Body != nil {
		t.Fatalf("withoutBody did not make a bodiless copy: %+v", g.resp)
	}
	if string(resp.Body) != "body" || f.resp != resp {
		t.Error("the original future or response was modified")
	}
	if !g.ready() || g.err != nil || g.url != f.url || g.nt != f.nt || g.refPol != "origin" || g.sriInteg != "sha256-x" ||
		g.resp.URL != u || g.resp.Status != 200 || g.resp.Header.Get("X-A") != "1" || g.resp.ContentType != "text/css" {
		t.Errorf("the copy lost data: %+v %+v", g, g.resp)
	}
	if h := g.withoutBody(); h != g {
		t.Error("a bodiless future must be returned as is")
	}
	e := newFuture("u")
	e.resolve(nil, context.Canceled)
	if e.withoutBody() != e {
		t.Error("a failed future must be returned as is")
	}
	var nilf *future
	if nilf.withoutBody() != nil {
		t.Error("nil future")
	}
}
