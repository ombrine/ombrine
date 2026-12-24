package engine

// Availability limits seen from a real page (docs/security-status.md top 2, 5,
// 10): a timer storm does not wedge the event loop (Stop and Close take
// effect at once), closing a page leaves no network or timer goroutine
// behind, and ws: from an https page is blocked.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/netload"
)

// TestTimerStormStopClose: 200 zero-delay intervals whose callbacks each
// burn 20 ms. The page stays responsive (tasks interleave with the timer
// passes), Stop returns control at once, and Close returns within 100 ms.
func TestTimerStormStopClose(t *testing.T) {
	s := newServer(t, map[string]string{
		"/storm": `<!DOCTYPE html><script>
window.ticks = 0;
for (let i = 0; i < 200; i++) setInterval(function () {
  if (++window.ticks % 5 === 0) console.log("ticks:" + window.ticks);
  var end = performance.now() + 20; while (performance.now() < end) {}
}, 0);
</script>`,
	})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/storm")
	tp.waitFor("storm", func(d *Doc) bool {
		return d.ds != nil && d.ds.url.Path == "/storm" && d.ds.parseDone
	})
	time.Sleep(500 * time.Millisecond) // let the backlog build
	limit := 100 * time.Millisecond * raceSlowdown
	if len(tp.logs.get("log ticks:")) == 0 {
		t.Fatalf("the timer storm is not running; logs: %v", tp.logs.get(""))
	}

	// a task posted during the storm runs promptly
	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second*raceSlowdown)
		start := time.Now()
		ok := tp.Do(ctx, func(*Doc) {})
		cancel()
		t.Logf("task %d during the storm ran after %v", i, time.Since(start))
		if d := time.Since(start); !ok || d > limit {
			t.Errorf("task during timer storm: ok=%v after %v (limit %v)", ok, d, limit)
		}
	}
	t.Logf("tick logs so far: %d", len(tp.logs.get("log ticks:")))
	// Stop, then a task
	start := time.Now()
	tp.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*raceSlowdown)
	ok := tp.Do(ctx, func(*Doc) {})
	cancel()
	if d := time.Since(start); !ok || d > limit {
		t.Errorf("Stop during timer storm: ok=%v after %v", ok, d)
	}
	// Close
	start = time.Now()
	done := make(chan struct{})
	go func() { tp.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return within 10 s")
	}
	if d := time.Since(start); d > limit {
		t.Errorf("Close during timer storm took %v (limit %v)", d, limit)
	}
}

// liveGoroutines returns the stacks of goroutines running webapi or page
// code (not test code).
func liveGoroutines() []string {
	buf := make([]byte, 8<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "testing.tRunner") {
			continue
		}
		if strings.Contains(g, "browser/webapi.") || strings.Contains(g, "browser/engine.(*Page)") {
			out = append(out, g)
		}
	}
	return out
}

// TestWebGoroutineLeakAfterClose: a page with pending fetches and XHRs
// (some still queued), open WebSockets, a worker with its own timer and
// fetch, and running intervals; after Close no goroutine of the page is
// left.
func TestWebGoroutineLeakAfterClose(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	mux := http.NewServeMux()
	mux.HandleFunc("/hang", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	})
	var hangBase string // set before the page loads
	mux.Handle("/ws", websocket.Handler(func(c *websocket.Conn) { io.Copy(io.Discard, c) }))
	mux.HandleFunc("/w.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		io.WriteString(w, `setInterval(function(){}, 1); fetch("/hang?w").catch(function(){}); postMessage("up");`)
	})
	mux.HandleFunc("/p", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!DOCTYPE html><script>
var hang = "`+hangBase+`/hang?";
for (var i = 0; i < 300; i++) fetch(hang + i).catch(function(){});
for (var i = 0; i < 20; i++) { var x = new XMLHttpRequest(); x.open("GET", hang + "x" + i); x.send(); }
var opened = 0;
for (var i = 0; i < 5; i++) { var s = new WebSocket("ws://" + location.host + "/ws"); s.onopen = function(){ if (++opened === 5) console.log("ws:open") }; }
var wk = new Worker("/w.js"); wk.onmessage = function(e){ console.log("worker:" + e.data) };
setInterval(function(){}, 0);
</script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	// the hanging requests go to another server: they hold every
	// connection netload allows per host and pool (6, as Chromium), so on
	// the page's own server they would stall the worker script's fetch
	hangSrv := httptest.NewServer(mux)
	defer hangSrv.Close()
	hangBase = hangSrv.URL
	tp := newWebPage(t)
	tp.Navigate(srv.URL + "/p")
	tp.waitFor("sockets and worker", func(d *Doc) bool { return tp.logs.has("log ws:open") && tp.logs.has("log worker:up") })
	if n := len(liveGoroutines()); n < 10 {
		t.Logf("only %d page goroutines before close", n)
	}
	start := time.Now()
	tp.Close()
	if d := time.Since(start); d > time.Second*raceSlowdown {
		t.Errorf("Close took %v", d)
	}
	deadline := time.Now().Add(5 * time.Second * raceSlowdown)
	g := liveGoroutines()
	for len(g) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		g = liveGoroutines()
	}
	if len(g) > 0 {
		t.Errorf("%d goroutines left after Close:\n%s", len(g), strings.Join(g, "\n\n"))
	}
}

// TestWebSocketMixedContentBlocked: on an https page, `new WebSocket("ws:")`
// throws SecurityError (main document and srcdoc frame) and logs a Mixed
// Content warning; wss: is allowed.
func TestWebSocketMixedContentBlocked(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!DOCTYPE html><script>
function probe(tag, u) { try { var s = new WebSocket(u); s.close(); console.log(tag + ":allowed") } catch (e) { console.log(tag + ":" + e.name) } }
probe("ws", "ws://example.invalid/x");
probe("wss", "wss://example.invalid/x");
</script><iframe srcdoc="<script>try { new WebSocket('ws://example.invalid/'); console.log('frame:allowed') } catch (e) { console.log('frame:' + e.name) }</script>"></iframe>`)
	}))
	defer ts.Close()
	tp := newWebPage(t, func(c *Config) { c.Loader = &netload.Loader{Client: ts.Client()} })
	tp.Navigate(ts.URL + "/")
	tp.waitFor("probes", func(d *Doc) bool {
		return len(tp.logs.get("log ws:")) > 0 && len(tp.logs.get("log wss:")) > 0 && len(tp.logs.get("log frame:")) > 0
	})
	for _, want := range []string{"log ws:SecurityError", "log wss:allowed", "log frame:SecurityError"} {
		if !tp.logs.has(want) {
			t.Errorf("missing %q; logs: %v", want, tp.logs.get(""))
		}
	}
	found := false
	for _, l := range tp.logs.get("warn ") {
		if strings.Contains(l, "Mixed Content") && strings.Contains(l, "ws://example.invalid") {
			found = true
		}
	}
	if !found {
		t.Errorf("no Mixed Content warning; logs: %v", tp.logs.get(""))
	}
}
