package engine

import (
	"browser/dom"
	"context"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

// The fetcher starts queued jobs highest priority first: with the
// origin's six slots busy, a style sheet queued after images and a
// script runs before them when a slot frees.
func TestFetcherPriorityOrder(t *testing.T) {
	f := newFetcher(nil)
	ctx := context.Background()
	release := make(chan struct{})
	var mu sync.Mutex
	var order []string
	job := func(name string, block bool) func(context.Context) (*netload.Response, error) {
		return func(context.Context) (*netload.Response, error) {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			if block {
				<-release
			}
			return nil, nil
		}
	}
	u, _ := url.Parse("http://a.test/x")
	var futs []*future
	for i := 0; i < maxPerHost; i++ {
		futs = append(futs, f.startFunc(ctx, u, netload.DestImage, prioLow, job("busy", true), nil))
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		mu.Lock()
		n := len(order)
		mu.Unlock()
		if n == maxPerHost {
			break
		}
	}
	futs = append(futs,
		f.startFunc(ctx, u, netload.DestImage, prioLow, job("img", false), nil),
		f.startFunc(ctx, u, netload.DestScript, prioHigh, job("script", false), nil),
		f.startFunc(ctx, u, netload.DestStyle, prioVeryHigh, job("style", false), nil))
	release <- struct{}{} // one slot frees: the rest run one after another
	for _, fu := range futs[maxPerHost:] {
		fu.wait(ctx, 5*time.Second)
	}
	mu.Lock()
	got := strings.Join(order[maxPerHost:], ",")
	mu.Unlock()
	close(release)
	for _, fu := range futs {
		fu.wait(ctx, 5*time.Second)
	}
	for deadline := time.Now().Add(5 * time.Second); f.inflight.Load() != 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if got != "style,script,img" {
		t.Errorf("start order after the busy jobs = %s, want style,script,img", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.total != 0 || len(f.active) != 0 || f.lowActive != 0 || f.styles != 0 || f.important != 0 {
		t.Errorf("counters not back to zero: total=%d active=%v low=%d styles=%d important=%d", f.total, f.active, f.lowActive, f.styles, f.important)
	}
}

// A job whose context is cancelled after pump admitted it gives its slot
// back (it used to leak the per-host and global counts).
func TestFetcherCancelledAdmittedJob(t *testing.T) {
	f := newFetcher(nil)
	u, _ := url.Parse("http://a.test/x")
	for i := 0; i < 3*maxConcurrent; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		fu := f.startFunc(ctx, u, netload.DestImage, prioLow, func(context.Context) (*netload.Response, error) { return nil, nil }, nil)
		cancel()
		fu.wait(context.Background(), 5*time.Second)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.inflight.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.total != 0 || len(f.active) != 0 || f.lowActive != 0 {
		t.Errorf("slots leaked: total=%d active=%v low=%d", f.total, f.active, f.lowActive)
	}
}

// loading=lazy images far below the viewport are not fetched until the
// page scrolls near them; eager and near lazy images load at once, and
// the load event does not wait for deferred ones.
func TestLazyImages(t *testing.T) {
	s := newServer(t, map[string]string{
		"/lazy": `<!DOCTYPE html><body style="margin:0">
<img src="/img.png?eager" width=20 height=10>
<img src="/img.png?near" loading=lazy width=20 height=10>
<div style="height:6000px"></div>
<img src="/img.png?far" loading="LAZY" width=20 height=10>
<img src="/img.png?hidden" loading=lazy style="display:none">`,
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/lazy")
	has := func(q string) bool {
		for _, r := range s.requests() {
			if strings.HasSuffix(r, "?"+q) {
				return true
			}
		}
		return false
	}
	if !has("eager") || !has("near") {
		t.Fatalf("eager/near images not fetched: %v", s.requests())
	}
	if has("far") || has("hidden") {
		t.Fatalf("lazy images far from the viewport fetched at load: %v", s.requests())
	}
	tp.do(func(d *Doc) { d.ds.scrollTo(0, 5500); d.ds.p.dirty = true })
	tp.waitFor("far lazy image after scrolling", func(*Doc) bool { return has("far") })
	tp.idle()
	if has("hidden") {
		t.Errorf("display:none lazy image fetched: %v", s.requests())
	}
	tp.do(func(d *Doc) {
		var hidden *dom.Node
		for _, n := range d.ds.doc.GetElementsByTagName("img") {
			if v, _ := n.GetAttribute("src"); strings.HasSuffix(v, "?hidden") {
				hidden = n
			}
		}
		if st := d.ds.imageState(hidden); st != imgLoading {
			t.Errorf("deferred lazy image state %v, want loading (img.complete false)", st)
		}
		// an image in the list of available images is used at once
		img := d.ds.doc.CreateElement("img")
		img.SetAttribute("loading", "lazy")
		img.SetAttribute("src", "/img.png?eager")
		d.ds.doc.Body().AppendChild(img)
		if st := d.ds.imageState(img); st != imgOK {
			t.Errorf("lazy image of an available URL: state %v, want available", st)
		}
		hidden.SetAttribute("loading", "eager") // no longer lazy: loads
	})
	tp.waitFor("lazy image switched to eager", func(*Doc) bool { return has("hidden") })
	// without scripting, loading=lazy is ignored (HTML)
	tp2 := newTestPage(t, false)
	tp2.load(s.URL + "/lazy")
	n := 0
	for _, r := range s.requests() {
		if strings.HasSuffix(r, "?far") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("scripting disabled: far lazy image fetched %d times in total, want 2", n)
	}
}

// The preload scanner starts images (src, srcset, <picture>), font
// preloads and module scripts found after a slow parser-blocking script
// before that script has arrived, and the parser reuses those fetches.
func TestPreloadScannerFindsSubresources(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	var scriptDone atomic.Bool
	early := map[string]bool{}
	pngData := func() []byte {
		var b strings.Builder
		img := image.NewRGBA(image.Rect(0, 0, 4, 4))
		png.Encode(&b, img)
		return []byte(b.String())
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.RequestURI()]++
		if !scriptDone.Load() {
			early[r.URL.RequestURI()] = true
		}
		mu.Unlock()
		switch {
		case r.URL.Path == "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!DOCTYPE html><html><head>
<script src="/slow.js"></script>
<link rel=preload href="/f.woff2" as=font type="font/woff2" crossorigin>
<script type=module src="/mod.js"></script>
</head><body>
<img src="/a.png">
<img srcset="/b1.png 1x, /b2.png 2x" src="/b0.png">
<picture><source srcset="/c.png" type="image/webp"><img src="/c0.png"></picture>
<picture><source srcset="/d.png" type="image/x-unknown"><img src="/d0.png"></picture>
<img src="/lazy.png" loading=lazy style="margin-top:9000px">
</body></html>`))
		case r.URL.Path == "/slow.js":
			time.Sleep(400 * time.Millisecond)
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte("var x = 1;"))
			scriptDone.Store(true)
		case r.URL.Path == "/mod.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte("export {};"))
		case strings.HasSuffix(r.URL.Path, ".png"):
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, true)
	tp.load(srv.URL + "/page")
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/a.png", "/b1.png", "/c.png", "/d0.png", "/f.woff2", "/mod.js"} {
		if !early[p] {
			t.Errorf("%s was not requested before the blocking script arrived (requests %v)", p, counts)
		}
	}
	for _, p := range []string{"/a.png", "/b1.png", "/c.png", "/d0.png", "/mod.js"} {
		if counts[p] != 1 {
			t.Errorf("%s fetched %d times, want 1 (preload reused)", p, counts[p])
		}
	}
	for _, p := range []string{"/b0.png", "/b2.png", "/c0.png", "/d.png", "/lazy.png"} {
		if counts[p] != 0 {
			t.Errorf("%s fetched, want not", p)
		}
	}
}

// An https origin whose protocol is unknown gets one request until its
// connection is up: a burst of images to an HTTP/2 server opens one
// connection, and the rest run on it concurrently.
func TestFetcherSingleDialForNewOrigin(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			w.Header().Set("Content-Type", "text/html")
			var b strings.Builder
			b.WriteString("<!DOCTYPE html><body>")
			for i := 0; i < 12; i++ {
				b.WriteString(`<img src="/img` + itoa(i) + `.png" width=4 height=4>`)
			}
			w.Write([]byte(b.String()))
			return
		}
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		png.Encode(w, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	tp := newTestPage(t, true, func(c *Config) {
		c.Loader = &netload.Loader{Client: srv.Client()}
	})
	tp.load(srv.URL + "/page")
	if n := conns.Load(); n != 1 {
		t.Errorf("%d connections to the HTTP/2 server, want 1", n)
	}
}

// A streamed document commits and is parsed before its body ends: the
// style sheet in its head is requested and the start of the body is in
// the DOM while the server still holds back the rest; the finished
// document is the same as a buffered load. Stop during the stream ends
// the fetch.
func TestStreamedDocument(t *testing.T) {
	release := make(chan struct{})
	var cssEarly atomic.Bool
	var sent atomic.Bool
	tail := strings.Repeat("<p class=t>tail é</p>", 3000) + "<div id=end></div></body></html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/s.css":
			if !sent.Load() {
				cssEarly.Store(true)
			}
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte("p{color:red}"))
		case "/doc", "/stop":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><link rel=stylesheet href="/s.css"></head><body><h1 id=head>Héllo</h1>` + strings.Repeat("x", 5000)))
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			sent.Store(true)
			w.Write([]byte(tail))
		}
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, true)
	tp.Navigate(srv.URL + "/doc")
	tp.waitFor("head of the streamed document", func(d *Doc) bool {
		return d.ds != nil && d.ds.doc.GetElementByID("head") != nil
	})
	tp.do(func(d *Doc) {
		if d.ds.parseDone || d.ds.doc.GetElementByID("end") != nil {
			t.Errorf("document finished before its body did")
		}
	})
	// the body is held back until release: the sheet must be requested
	// meanwhile
	tp.waitFor("style sheet request while the body is held back", func(*Doc) bool { return cssEarly.Load() })
	close(release)
	tp.idle()
	tp.do(func(d *Doc) {
		doc := d.ds.doc
		ps := 0
		for _, n := range doc.GetElementsByTagName("p") {
			if n.TextContent() == "tail é" {
				ps++
			}
		}
		if doc.GetElementByID("end") == nil || ps != 3000 || doc.CharacterSet != "UTF-8" {
			t.Errorf("streamed document incomplete: end=%v p=%d charset=%s", doc.GetElementByID("end") != nil, ps, doc.CharacterSet)
		}
		if h := doc.GetElementByID("head"); h == nil || h.TextContent() != "Héllo" {
			t.Errorf("head text wrong")
		}
	})

	// Stop while the body is still coming: the page finishes loading
	// with what arrived and the request is cancelled.
	release = make(chan struct{})
	sent.Store(false)
	tp.Navigate(srv.URL + "/stop")
	tp.waitFor("head of the second document", func(d *Doc) bool {
		return d.ds != nil && strings.HasSuffix(d.ds.url.Path, "/stop") && d.ds.doc.GetElementByID("head") != nil
	})
	tp.Stop()
	tp.idle()
	tp.do(func(d *Doc) {
		if !d.ds.loadFired || d.ds.doc.GetElementByID("end") != nil {
			t.Errorf("after Stop: loaded=%v, end present=%v", d.ds.loadFired, d.ds.doc.GetElementByID("end") != nil)
		}
	})
	close(release)
}

// <link rel=preload> and rel=modulepreload elements, parser- and
// script-inserted, fetch and fire load (dogfood: React 19 holds Next.js
// navigations until a preload fires load); an unknown as fetches nothing
// and fires nothing; the consumer of a preload reuses its fetch.
func TestLinkPreloadElements(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><head><script>var ev={};function rec(i,t){ev[i]=(ev[i]?ev[i]+',':'')+t}</script>
<link id=p0 rel=preload as=style href="/a.css" onload="rec('p0','load')" onerror="rec('p0','error')">
</head><body><script>
function add(id, attrs){var l=document.createElement('link');l.id=id;for(var k in attrs)l.setAttribute(k,attrs[k]);
l.onload=function(){rec(id,'load')};l.onerror=function(){rec(id,'error')};document.head.appendChild(l)}
add('p1',{rel:'preload',as:'style',href:'/b.css'});
add('p2',{rel:'preload',as:'script',href:'/c.js'});
add('p3',{rel:'modulepreload',href:'/m.js'});
add('p4',{rel:'preload',as:'bogus',href:'/x'});
add('p5',{rel:'preload',as:'style',href:'/missing.css'});
add('p6',{rel:'preload',as:'style',href:'/a.css',media:'(max-width: 1px)'});
</script></body>`))
		case "/a.css", "/b.css":
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte("p{}"))
		case "/c.js", "/m.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte("export default 1"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tp := newWebPage(t)
	tp.load(srv.URL + "/")
	tp.idle()
	// keys sorted: the events of different URLs fire in fetch completion
	// order (networking tasks), and object keys keep insertion order
	got := evalJS(tp, `(function(){var o={};Object.keys(ev).sort().forEach(function(k){o[k]=ev[k]});return o})()`)
	want := `{"p0":"load","p1":"load","p2":"load","p3":"load","p5":"error"}`
	if got != want {
		t.Errorf("events %s, want %s", got, want)
	}
	// the stylesheet consumer reuses the preload
	evalJS(tp, `(function(){var l=document.createElement('link');l.rel='stylesheet';l.href='/b.css';document.head.appendChild(l)})()`)
	tp.idle()
	mu.Lock()
	defer mu.Unlock()
	if counts["/x"] != 0 || counts["/b.css"] != 1 || counts["/a.css"] != 1 || counts["/m.js"] != 1 {
		t.Errorf("fetch counts %v", counts)
	}
}

// A module's static imports are fetched together, not one at a time, and
// the event loop keeps running meanwhile.
func TestModuleGraphParallel(t *testing.T) {
	var inflight, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><p id=out>loading</p><script>var ticks=0;var iv=setInterval(function(){ticks++},10)</script>
<script type=module src="/m/entry.js"></script>`))
			return
		case strings.HasPrefix(r.URL.Path, "/m/"):
		default:
			http.NotFound(w, r)
			return
		}
		n := inflight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
		inflight.Add(-1)
		w.Header().Set("Content-Type", "text/javascript")
		if r.URL.Path == "/m/entry.js" {
			var b strings.Builder
			for i := 0; i < 6; i++ {
				fmt.Fprintf(&b, "import d%d from './dep%d.js';\n", i, i)
			}
			b.WriteString("window.__sum = d0+d1+d2+d3+d4+d5; window.__ticks = ticks; clearInterval(iv);\n")
			w.Write([]byte(b.String()))
			return
		}
		var i int
		fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/m/dep"), "%d", &i)
		fmt.Fprintf(w, "import './shared.js'; export default %d;", i)
	}))
	t.Cleanup(srv.Close)
	tp := newWebPage(t)
	start := time.Now()
	tp.load(srv.URL + "/")
	for deadline := time.Now().Add(20 * time.Second); evalJS(tp, `window.__sum`) != "15"; {
		if time.Now().After(deadline) {
			t.Fatalf("module graph not evaluated")
		}
		time.Sleep(20 * time.Millisecond)
	}
	el := time.Since(start)
	if p := peak.Load(); p < 4 {
		t.Errorf("at most %d module fetches in flight, want the imports together", p)
	}
	if el > 2*time.Second*raceSlowdown {
		t.Errorf("graph took %v", el)
	}
	if ticks := evalJS(tp, `window.__ticks`); ticks == "0" {
		t.Errorf("the event loop did not run while the graph was fetched")
	}
}
