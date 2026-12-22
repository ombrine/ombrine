package engine_test

// Concurrency stress tests for the engine and the GUI shell (race/leak/
// deadlock hunting). They are slow and load-sensitive, so they only run
// when BROWSER_STRESS is set:
//
//	BROWSER_STRESS=1 CGO_ENABLED=1 go test -race -run Stress -v ./engine
//
// BROWSER_STRESS=2 (or higher) multiplies the amount of work.
//
// What they do: many pages are opened and closed concurrently on one shared
// Loader; navigations are interrupted mid-load (hanging documents, slow
// stylesheets/scripts/images, multi-chunk documents); scripts keep timers,
// rAF, fetch, XHR, image loads, iframes, WebSockets and history churn going
// while Close runs; every public Page method is called from foreign
// goroutines, including after Close. The ui package is driven through the
// headless platform window. Failures reported: data races (-race), panics,
// Close/Run calls that do not return (a goroutine dump is printed) and
// goroutines left behind after everything is closed.

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
	"browser/ui"
)

func stressLevel(t *testing.T) int {
	v := os.Getenv("BROWSER_STRESS")
	if v == "" {
		t.Skip("set BROWSER_STRESS=1 to run engine stress tests")
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		n = 1
	}
	return n
}

// ---------------------------------------------------------------------------
// test server

type stressServer struct {
	*httptest.Server
	png     []byte
	big     string
	hits    atomic.Int64
	wsConns atomic.Int64
	stop    chan struct{}
}

func sleepCtx(r *http.Request, d time.Duration, stop chan struct{}) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
		return false
	case <-stop:
		return false
	}
}

func msParam(r *http.Request, def int) time.Duration {
	if v, err := strconv.Atoi(r.URL.Query().Get("ms")); err == nil && v >= 0 && v < 60000 {
		return time.Duration(v) * time.Millisecond
	}
	return time.Duration(def) * time.Millisecond
}

const stressScript = `
(function(){
  var n = 0;
  var iv = setInterval(function(){ n++; document.title = 't' + n; if (n > 1000) clearInterval(iv); }, 3);
  function chain(i){ if (i < 200) setTimeout(function(){ chain(i+1) }, 1); }
  chain(0);
  function raf(){ var d = document.getElementById('box'); if (d) d.style.width = (50 + (n % 100)) + 'px'; requestAnimationFrame(raf); }
  requestAnimationFrame(raf);
  for (var i = 0; i < 4; i++) {
    fetch('/slow?ms=' + (i * 40)).then(function(r){ return r.text() }).then(function(t){ window.got = t }).catch(function(){});
    var x = new XMLHttpRequest(); x.open('GET', '/slow?ms=' + (i * 60)); x.onload = function(){}; x.send();
    var im = new Image(); im.src = '/img?ms=' + (i * 50) + '&r=' + Math.random(); document.body && document.body.appendChild(im);
  }
  try { var ac = new AbortController(); fetch('/hang', {signal: ac.signal}).catch(function(){}); setTimeout(function(){ ac.abort() }, 20); } catch (e) {}
  fetch('/hang').catch(function(){});
  try { var ws = new WebSocket('ws://' + location.host + '/ws'); ws.onopen = function(){ ws.send('hi') }; } catch (e) {}
  try { navigator.sendBeacon('/slow?ms=30', 'x'); } catch (e) {}
  for (var j = 0; j < 20; j++) { try { history.pushState({j: j}, '', '?s=' + j); } catch (e) {} }
  var c = document.createElement('canvas'); c.width = 64; c.height = 64;
  var g = c.getContext && c.getContext('2d'); if (g) { g.fillRect(0, 0, 10, 10); try { c.toDataURL(); } catch (e) {} }
  try { createImageBitmap(new Blob([new Uint8Array([137,80,78,71])])).catch(function(){}); } catch (e) {}
  if (document.body) { var f = document.createElement('iframe'); f.src = '/frame'; document.body.appendChild(f); }
  var mo = new MutationObserver(function(){}); mo.observe(document.documentElement, {subtree: true, childList: true, attributes: true});
  setTimeout(function(){ var d = document.getElementById('box'); if (d) d.className = 'wide'; }, 5);
  Promise.resolve().then(function(){ for (var k = 0; k < 50; k++) document.body && document.body.appendChild(document.createElement('span')); });
})();
`

func newStressServer(t *testing.T) *stressServer {
	s := &stressServer{stop: make(chan struct{})}
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
	}
	img.Set(1, 1, color.RGBA{1, 2, 3, 255})
	var buf bytes.Buffer
	png.Encode(&buf, img)
	s.png = buf.Bytes()
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><title>big</title><style>.c{border:1px solid red;padding:2px} .c:nth-child(3n){color:blue}</style><body>")
	for i := 0; b.Len() < 300<<10; i++ {
		fmt.Fprintf(&b, `<div class=c id=d%d><p>Paragraph %d with <a href="/page?id=%d">a link</a> and <b>bold</b> text, <img src="/img?ms=%d&b=%d" width=8 height=8></p></div>`, i, i, i, i%50, i%20)
		if i%400 == 0 {
			b.WriteString("<script>document.body.appendChild(document.createElement('hr')); setTimeout(function(){}, 1)</script>")
		}
	}
	s.big = b.String()

	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		id := r.URL.Query().Get("id")
		fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>p%s</title>
<link rel=stylesheet href="/css?ms=%d">
<style>#box{width:50px;height:20px;background:red;transition:width 50ms linear}#box.wide{width:200px}@keyframes k{from{opacity:0}to{opacity:1}}.a{animation:k 30ms infinite}</style>
<script src="/js?ms=%d"></script>
<script defer src="/js?ms=%d&d=1"></script>
<script async src="/js?ms=%d&a=1"></script>
</head><body><div id=box class=a></div><input id=in value="text"><a id=lnk href="/page?id=%s-x">link</a>
<img src="/img?ms=10"><img srcset="/img?ms=20&1x 1x, /img?ms=20&2x 2x"><img src="/img?ms=300&slow=1">
<iframe src="/frame"></iframe><iframe srcdoc="<script>setInterval(function(){},2)</script>"></iframe>
<svg width=50 height=50><circle r=20 cx=25 cy=25 fill=green><animate attributeName=r from=5 to=20 dur=40ms repeatCount=indefinite /></circle></svg>
<script>%s</script></body></html>`, id, rand.Intn(80), rand.Intn(60), rand.Intn(60), rand.Intn(60), id, stressScript)
	})
	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!DOCTYPE html><body><img src="/img?ms=40&f=1"><script>
setInterval(function(){ document.body.appendChild(document.createElement('i')) }, 4);
fetch('/slow?ms=50').catch(function(){}); fetch('/hang').catch(function(){});
try { parent.postMessage('hi', '*'); } catch (e) {}
</script><iframe src="/slow?ms=80"></iframe>`)
	})
	mux.HandleFunc("/css", func(w http.ResponseWriter, r *http.Request) {
		if !sleepCtx(r, msParam(r, 0), s.stop) {
			return
		}
		w.Header().Set("Content-Type", "text/css")
		w.Write([]byte(`@import url("/css?ms=5&i=1"); body { margin: 3px } p { background: url(/img?ms=15&bg=1) }`))
	})
	mux.HandleFunc("/js", func(w http.ResponseWriter, r *http.Request) {
		if !sleepCtx(r, msParam(r, 0), s.stop) {
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		w.Write([]byte(`window.jsLoaded = (window.jsLoaded || 0) + 1; setTimeout(function(){ fetch('/slow?ms=5').catch(function(){}) }, 1);`))
	})
	mux.HandleFunc("/img", func(w http.ResponseWriter, r *http.Request) {
		if !sleepCtx(r, msParam(r, 0), s.stop) {
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(s.png)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		if !sleepCtx(r, msParam(r, 50), s.stop) {
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("slow body"))
	})
	// /hang sends headers and part of a document, then stalls until the
	// client goes away (or the server shuts down).
	mux.HandleFunc("/hang", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<!DOCTYPE html><title>hang</title><p>partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		sleepCtx(r, 30*time.Second, s.stop)
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(s.big))
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/page?id=r", http.StatusFound)
	})
	// a minimal WebSocket endpoint: handshake, then read until EOF
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if key == "" || !ok {
			http.Error(w, "no", 400)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(h[:]) + "\r\n\r\n")
		rw.Flush()
		s.wsConns.Add(1)
		defer s.wsConns.Add(-1)
		hdone := make(chan struct{})
		defer close(hdone)
		go func() {
			select {
			case <-s.stop:
				conn.Close()
			case <-hdone:
			}
		}()
		buf := make([]byte, 4096)
		for {
			conn.SetReadDeadline(time.Now().Add(30 * time.Second))
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	})
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		close(s.stop)
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

// ---------------------------------------------------------------------------
// leak / deadlock helpers

func goroutineDump() string {
	var b bytes.Buffer
	pprof.Lookup("goroutine").WriteTo(&b, 2)
	return b.String()
}

// browserGoroutines returns the stacks of live goroutines that run code of
// this module (excluding the test's own goroutine and the testing package).
func browserGoroutines() []string {
	var out []string
	for _, g := range strings.Split(goroutineDump(), "\n\n") {
		if !strings.Contains(g, "browser/") || strings.Contains(g, "browserGoroutines") ||
			strings.Contains(g, "testing.tRunner") && !strings.Contains(g, "created by browser/") {
			continue
		}
		out = append(out, g)
	}
	return out
}

// checkLeaks waits for goroutines started by browser code to exit.
func checkLeaks(t *testing.T, base int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	var gs []string
	for {
		gs = browserGoroutines()
		if len(gs) == 0 && runtime.NumGoroutine() <= base+8 {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	// group identical stacks (minus goroutine ids/args) for a short report
	count := map[string]int{}
	var order []string
	for _, g := range gs {
		lines := strings.Split(g, "\n")
		key := ""
		for _, l := range lines[1:] {
			if i := strings.Index(l, " +0x"); i >= 0 {
				l = l[:i]
			}
			if strings.HasPrefix(l, "\t") {
				key += l + "\n"
			}
		}
		if count[key] == 0 {
			order = append(order, key)
		}
		count[key]++
	}
	var b strings.Builder
	for _, k := range order {
		fmt.Fprintf(&b, "%d x\n%s\n", count[k], k)
	}
	t.Errorf("goroutine leak: %d goroutines total (baseline %d), %d running browser code after %v:\n%s",
		runtime.NumGoroutine(), base, len(gs), within, b.String())
}

// within runs fn and fails with a goroutine dump if it does not return in d.
func within(t *testing.T, what string, d time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		t.Errorf("DEADLOCK? %s did not return within %v; goroutines:\n%s", what, d, goroutineDump())
		return false
	}
}

// ---------------------------------------------------------------------------
// page chaos

type chaos struct {
	t    *testing.T
	s    *stressServer
	rng  *rand.Rand
	page *engine.Page
}

func (c *chaos) url(path string) string { return c.s.URL + path }

func (c *chaos) randomURL() string {
	switch c.rng.Intn(10) {
	case 0:
		return c.url("/hang")
	case 1:
		return c.url("/big")
	case 2:
		return c.url("/redirect")
	case 3:
		return "about:blank"
	case 4:
		return "data:text/html,<script>setInterval(function(){},1);fetch('" + c.url("/hang") + "').catch(function(){})</script>"
	case 5:
		return c.url("/page?id=" + strconv.Itoa(c.rng.Intn(1000)) + "#frag")
	default:
		return c.url("/page?id=" + strconv.Itoa(c.rng.Intn(1000)))
	}
}

func (c *chaos) randomEvent() platform.Event {
	x, y := c.rng.Intn(800), c.rng.Intn(600)
	switch c.rng.Intn(9) {
	case 0:
		return platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove}
	case 1:
		return platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1}
	case 2:
		return platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft}
	case 3:
		return platform.WheelEvent{X: x, Y: y, DY: float64(c.rng.Intn(400) - 200)}
	case 4:
		return platform.KeyEvent{Key: "a", Text: "a", Down: true}
	case 5:
		return platform.KeyEvent{Key: "Tab", Down: true}
	case 6:
		return platform.ResizeEvent{W: 200 + c.rng.Intn(900), H: 150 + c.rng.Intn(700)}
	case 7:
		return platform.FocusEvent{Focused: c.rng.Intn(2) == 0}
	default:
		return platform.KeyEvent{Key: "End", Down: true}
	}
}

// step performs one random public-API action on the page.
func (c *chaos) step() {
	p := c.page
	switch c.rng.Intn(16) {
	case 0, 1, 2:
		p.Navigate(c.randomURL())
	case 3:
		p.Stop()
	case 4:
		p.Back()
	case 5:
		p.Forward()
	case 6:
		p.Reload()
	case 7:
		p.SetZoom(0.5 + c.rng.Float64()*2)
	case 8:
		p.SetVisible(c.rng.Intn(2) == 0)
	case 9:
		p.SetForcedDark(c.rng.Intn(2) == 0)
	case 10:
		p.Eval(`setTimeout(function(){ location.href = '/page?id=js' + Math.random() }, 3); fetch('/slow?ms=20').catch(function(){})`)
	case 11:
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.rng.Intn(30))*time.Millisecond)
		p.Do(ctx, func(d *engine.Doc) {
			if d.Document() != nil {
				d.Layout()
				d.Scroll()
				d.HistoryLen()
			}
		})
		cancel()
	case 12:
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.rng.Intn(50))*time.Millisecond)
		p.Screenshot(ctx)
		cancel()
	case 13:
		p.Snapshot(c.rng.Intn(2) == 0)
	default:
		for i := 0; i < 5; i++ {
			p.SendInput(c.randomEvent())
		}
	}
	time.Sleep(time.Duration(c.rng.Intn(25)) * time.Millisecond)
}

func stressConfig() engine.Config {
	return engine.Config{
		Width: 800, Height: 600, ScriptingEnabled: true,
		ScriptTimeLimit: 2 * time.Second,
		OnFrame:         func(*image.RGBA, image.Rectangle) {},
		OnConsole:       func(string, string) {},
		OnTitle:         func(string) {},
		OnURL:           func(string) {},
		OnLoading:       func(bool) {},
		OnOpenTab:       func(string) {},
		OnDialog:        func(kind, msg, def string) (string, bool) { return def, true },
	}
}

// TestStressPagesConcurrent opens many pages on one shared Loader, drives
// them with random API calls from several goroutines, and closes them at
// random points, concurrently with further calls.
func TestStressPagesConcurrent(t *testing.T) {
	lvl := stressLevel(t)
	s := newStressServer(t)
	base := runtime.NumGoroutine()
	workers, iters := 16*lvl, 4*lvl
	var wg sync.WaitGroup
	var closes atomic.Int64
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(w) * 7919))
			for it := 0; it < iters; it++ {
				cfg := stressConfig()
				cfg.DPR = []float64{1, 1.5, 2}[rng.Intn(3)]
				page := engine.NewPage(cfg)
				c := &chaos{t: t, s: s, rng: rng, page: page}
				page.Navigate(c.randomURL())
				// a second goroutine hammers the page while this one also
				// drives it; both keep going across Close
				stop := make(chan struct{})
				var hw sync.WaitGroup
				hw.Add(1)
				seed := rng.Int63() // rng belongs to this goroutine
				go func() {
					defer hw.Done()
					c2 := &chaos{t: t, s: s, rng: rand.New(rand.NewSource(seed)), page: page}
					for {
						select {
						case <-stop:
							// calls after Close must be harmless no-ops
							for i := 0; i < 20; i++ {
								c2.step()
							}
							return
						default:
							c2.step()
						}
					}
				}()
				for n := rng.Intn(25); n > 0; n-- {
					c.step()
				}
				// close at a random moment of a fresh load
				page.Navigate(c.randomURL())
				time.Sleep(time.Duration(rng.Intn(40)) * time.Millisecond)
				var cw sync.WaitGroup
				for k := 0; k < 1+rng.Intn(3); k++ { // concurrent Close calls
					cw.Add(1)
					go func() {
						defer cw.Done()
						within(t, "Page.Close", 20*time.Second, page.Close)
					}()
				}
				cw.Wait()
				closes.Add(1)
				close(stop)
				within(t, "post-Close API calls", 20*time.Second, hw.Wait)
				if t.Failed() {
					return
				}
			}
		}(w)
	}
	within(t, "workers", 10*time.Minute, wg.Wait)
	t.Logf("%d pages closed, %d requests served", closes.Load(), s.hits.Load())
	s.CloseClientConnections()
	checkLeaks(t, base, 15*time.Second)
}

// TestStressCloseDuringLoad closes pages at controlled delays after a
// navigation starts, so Close lands in every phase of a load: fetching the
// document, parsing (multi-chunk), blocking scripts, image decodes, frame
// loads, timers and network callbacks of a loaded page.
func TestStressCloseDuringLoad(t *testing.T) {
	lvl := stressLevel(t)
	s := newStressServer(t)
	base := runtime.NumGoroutine()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 24)
	paths := []string{"/page?id=c", "/big", "/hang", "/redirect", "/frame"}
	for round := 0; round < 6*lvl; round++ {
		for _, path := range paths {
			for delay := 0; delay <= 120; delay += 8 {
				wg.Add(1)
				sem <- struct{}{}
				go func(path string, delay int) {
					defer func() { <-sem; wg.Done() }()
					p := engine.NewPage(stressConfig())
					p.Navigate(s.URL + path)
					time.Sleep(time.Duration(delay) * time.Millisecond)
					if delay%3 == 0 {
						p.Navigate(s.URL + "/page?id=second") // interrupt the first load
						time.Sleep(time.Duration(delay/4) * time.Millisecond)
					}
					if delay%5 == 0 {
						p.Stop()
					}
					within(t, "Page.Close("+path+")", 20*time.Second, p.Close)
				}(path, delay)
			}
		}
		if t.Failed() {
			break
		}
	}
	within(t, "close-during-load workers", 10*time.Minute, wg.Wait)
	s.CloseClientConnections()
	checkLeaks(t, base, 15*time.Second)
	if n := s.wsConns.Load(); n != 0 {
		t.Errorf("%d WebSocket connections still open after every page closed", n)
	}
}

// TestStressSlowScriptClose closes pages whose script is in a long-running
// loop (Close must interrupt JS) or blocked on a parser-blocking script.
func TestStressSlowScriptClose(t *testing.T) {
	lvl := stressLevel(t)
	s := newStressServer(t)
	base := runtime.NumGoroutine()
	srcs := []string{
		"data:text/html,<script>for(;;){}</script>",
		"data:text/html,<script>var a=[];for(;;){a.push({x:a.length})}</script>",
		"data:text/html,<script>function f(){Promise.resolve().then(f)}f()</script>",
		"data:text/html,<script>(function r(){requestAnimationFrame(r);for(var i=0;i<1e6;i++);})()</script>",
		"data:text/html,<script src='" + s.URL + "/js?ms=5000'></script>",
		"data:text/html,<script>setInterval(function(){for(var i=0;i<1e7;i++);},0)</script>",
	}
	var wg sync.WaitGroup
	var maxMu sync.Mutex
	var maxClose time.Duration
	var maxSrc string
	for i := 0; i < 8*lvl; i++ {
		for _, src := range srcs {
			wg.Add(1)
			go func(src string, i int) {
				defer wg.Done()
				p := engine.NewPage(stressConfig())
				p.Navigate(src)
				time.Sleep(time.Duration(i*13%90) * time.Millisecond)
				st := time.Now()
				within(t, "Page.Close (busy script)", 20*time.Second, p.Close)
				d := time.Since(st)
				maxMu.Lock()
				if d > maxClose {
					maxClose, maxSrc = d, src
				}
				maxMu.Unlock()
			}(src, i)
		}
	}
	within(t, "busy-script workers", 5*time.Minute, wg.Wait)
	t.Logf("slowest Close: %v (%s)", maxClose, maxSrc)
	s.CloseClientConnections()
	checkLeaks(t, base, 15*time.Second)
}

// TestStressUIHeadless drives the GUI through the headless platform window
// with random tab/navigation/zoom/resize/mouse/keyboard input, then quits
// it, and checks that Run returns and no page goroutine outlives it.
func TestStressUIHeadless(t *testing.T) {
	lvl := stressLevel(t)
	s := newStressServer(t)
	base := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for inst := 0; inst < 4*lvl; inst++ {
		wg.Add(1)
		go func(inst int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(inst) + 99))
			win := headless.New(900, 700)
			done := make(chan error, 1)
			go func() {
				done <- ui.Run(ui.Config{Window: win, Home: s.URL + "/page?id=home", Width: 900, Height: 630, Scripting: true, Quiet: true})
			}()
			key := func(k, text string, m platform.Mods) {
				win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
				win.Inject(platform.KeyEvent{Key: k, Mods: m})
			}
			typeURL := func(u string) {
				key("l", "l", platform.ModCtrl)
				for _, r := range u {
					key(string(r), string(r), 0)
				}
				key("Enter", "", 0)
			}
			urls := []string{"/page?id=a", "/big", "/hang", "/redirect", "/frame", "/page?id=b#x"}
			for n := 0; n < 150*lvl; n++ {
				switch rng.Intn(14) {
				case 0:
					key("t", "t", platform.ModCtrl)
				case 1:
					if rng.Intn(3) == 0 { // keep at least one tab most of the time
						key("w", "w", platform.ModCtrl)
					}
				case 2:
					key("Tab", "", platform.ModCtrl)
				case 3:
					typeURL(s.URL + urls[rng.Intn(len(urls))])
				case 4:
					key("ArrowLeft", "", platform.ModAlt)
				case 5:
					key("ArrowRight", "", platform.ModAlt)
				case 6:
					key("F5", "", 0)
				case 7:
					key("Escape", "", 0)
				case 8:
					key("+", "+", platform.ModCtrl)
				case 9:
					key("-", "-", platform.ModCtrl)
				case 10:
					win.Resize(300+rng.Intn(900), 200+rng.Intn(700))
				case 11:
					key("D", "", platform.ModCtrl|platform.ModShift)
				case 12:
					x, y := rng.Intn(900), rng.Intn(700)
					win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
					win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
					win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
				default:
					win.Inject(platform.WheelEvent{X: rng.Intn(900), Y: 100 + rng.Intn(600), DY: float64(rng.Intn(600) - 300)})
				}
				time.Sleep(time.Duration(rng.Intn(15)) * time.Millisecond)
				win.Image()
				win.Title()
			}
			// quit: Ctrl+Q, or the window being closed under the UI
			if inst%2 == 0 {
				key("q", "q", platform.ModCtrl)
			} else {
				win.Close()
			}
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				t.Errorf("DEADLOCK? ui.Run did not return after quit; goroutines:\n%s", goroutineDump())
			}
		}(inst)
	}
	within(t, "ui instances", 10*time.Minute, wg.Wait)
	s.CloseClientConnections()
	checkLeaks(t, base, 15*time.Second)
}

// TestStressTimerStarvation: timers must keep firing while a script keeps
// the task queue non-empty (a postMessage ping-pong, as message-channel
// schedulers do). The event loop only runs timers when the queue is empty
// (Page.iterate), so a self-reposting task source starves setTimeout.
func TestStressTimerStarvation(t *testing.T) {
	stressLevel(t)
	var mu sync.Mutex
	var logs []string
	cfg := stressConfig()
	cfg.OnConsole = func(level, msg string) { mu.Lock(); logs = append(logs, msg); mu.Unlock() }
	p := engine.NewPage(cfg)
	defer p.Close()
	p.Navigate(`data:text/html,<script>
var n = 0;
window.onmessage = function(){ n++; if (n < 200000) postMessage('x', '*') };
postMessage('x', '*');
setTimeout(function(){ console.log('timer after ' + n + ' messages') }, 10);
</script>`)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := append([]string(nil), logs...)
		mu.Unlock()
		for _, l := range got {
			if strings.HasPrefix(l, "timer after ") {
				n, _ := strconv.Atoi(strings.Fields(l)[2])
				if n >= 199999 {
					t.Errorf("setTimeout(10ms) starved until the message loop ended (%s)", l)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("setTimeout(10ms) did not fire within 10s while a postMessage loop runs")
}
