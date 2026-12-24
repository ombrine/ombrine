package webapi_test

// Network resource limits (docs/security-status.md top 2, 5, 10): request
// scheduling, buffered-body budget, WebSocket caps and backpressure,
// timer pass limits, WebSocket Mixed Content / HSTS.

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// netGoroutineFrames identify goroutines of the network bindings.
var netGoroutineFrames = []string{
	"browser/webapi.(*netBudget)", "browser/webapi.(*Window).fetchScheduled",
	"browser/webapi.(*Window).timedFetch", "browser/webapi.(*Window).ws",
	"browser/webapi.doFetch",
}

// webapiGoroutines returns the stacks of live goroutines running network
// binding code (other tests' windows may keep unrelated goroutines).
func webapiGoroutines() []string {
	buf := make([]byte, 8<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "testing.tRunner") {
			continue
		}
		for _, f := range netGoroutineFrames {
			if strings.Contains(g, f) {
				out = append(out, g)
				break
			}
		}
	}
	return out
}

// settleWebapiGoroutines waits until no goroutine runs webapi code and
// returns the stacks left after d.
func settleWebapiGoroutines(d time.Duration) []string {
	deadline := time.Now().Add(d)
	g := webapiGoroutines()
	for len(g) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		g = webapiGoroutines()
	}
	return g
}

// A page firing thousands of fetches at one host gets at most
// NetMaxPerHost connections; the rest wait without goroutines, beyond the
// queue limit they fail, and everything is released on close.
func TestNetConnectionFlood(t *testing.T) {
	var active, maxActive, total atomic.Int64
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		total.Add(1)
		for {
			m := maxActive.Load()
			if n <= m || maxActive.CompareAndSwap(m, n) {
				break
			}
		}
		defer active.Add(-1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	base := runtime.NumGoroutine()
	e := netEnv(t, srv.URL+"/", "")
	e.Run(`var ok = 0, err = 0;
	  for (let i = 0; i < 5000; i++) fetch("/h?" + i).then(r => r.text()).then(() => ok++, () => err++);
	  for (let i = 0; i < 50; i++) { const x = new XMLHttpRequest(); x.open("GET", "/x?" + i); x.onload = () => ok++; x.onerror = () => err++; x.send(); }`)
	time.Sleep(300 * time.Millisecond)
	e.RunTasks()
	_, _, inflight, queued, _ := e.W.NetBudgetUsageForTest()
	g := runtime.NumGoroutine()
	t.Logf("in flight %d, queued %d, server max %d, goroutines %d (base %d)", inflight, queued, maxActive.Load(), g, base)
	if m := maxActive.Load(); m > webapi.NetMaxPerHostForTest {
		t.Errorf("server saw %d concurrent requests, want <= %d", m, webapi.NetMaxPerHostForTest)
	}
	if inflight > webapi.NetMaxPerHostForTest {
		t.Errorf("%d requests in flight", inflight)
	}
	if g > base+200 {
		t.Errorf("%d goroutines for 5050 pending requests (base %d)", g, base)
	}
	if got := e.String(`String(err)`); got == "0" {
		t.Errorf("no request failed beyond the queue limit")
	}
	close(release)
	want := 5050 - int(e.Eval(`err`).Export().(float64))
	if !e.Wait(60*time.Second, func() bool { return int(e.Eval(`ok`).Export().(float64)) >= want }) {
		t.Fatalf("only %v of %d requests completed", e.Eval(`ok`).Export(), want)
	}
	if m := maxActive.Load(); m > webapi.NetMaxPerHostForTest {
		t.Errorf("server saw %d concurrent requests", m)
	}
	// close with requests in flight and queued: nothing leaks
	release2 := make(chan struct{})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release2:
		case <-r.Context().Done():
		}
	}))
	defer srv2.Close()
	defer close(release2)
	e.Run(fmt.Sprintf(`for (let i = 0; i < 500; i++) fetch(%q + "/h?" + i).catch(() => {});`, srv2.URL))
	time.Sleep(100 * time.Millisecond)
	e.W.Close()
	if g := settleWebapiGoroutines(5 * time.Second); len(g) > 0 {
		t.Errorf("%d webapi goroutines after close:\n%s", len(g), strings.Join(g, "\n\n"))
	}
	if _, _, inflight, queued, _ := e.W.NetBudgetUsageForTest(); inflight != 0 || queued != 0 {
		t.Errorf("after close: %d in flight, %d queued", inflight, queued)
	}
}

// Unread response bodies cannot grow memory: fetch() bodies stream
// (fetch_live.go), so an unread body holds at most its read-ahead
// (charged to the page's budget) and its connection, and later requests
// to the host wait for a connection, as in Chromium over HTTP/1.1. When
// the responses become garbage their bodies are closed and the waiting
// requests proceed.
func TestNetUnreadBodyFlood(t *testing.T) {
	// small by default; BROWSERGO_FLOOD=1 (lab machines only) runs the real
	// 512 MiB budget against 200 x 8 MiB responses
	limit, size, n := int64(16<<20), 1<<20, 100
	full := os.Getenv("BROWSERGO_FLOOD") == "1"
	if full {
		limit, size, n = webapi.NetBudgetBytesForTest, 8<<20, 200
	}
	body := strings.Repeat("x", size)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, body)
	}))
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	if !full {
		e.W.SetNetBudgetLimitForTest(limit)
	}
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	e.Run(fmt.Sprintf(`var keep = [], keepOn = true, ok = 0, err = 0;
	  for (let i = 0; i < %d; i++) fetch("/b?" + i).then(r => { if (keepOn) keep.push(r); ok++ }, () => err++);`, n))
	if !e.Wait(10*time.Second, func() bool { return e.Eval(`ok`).Export().(float64) >= 4 }) {
		t.Fatalf("fetches did not start: %s", e.String(`ok + "/" + err`))
	}
	time.Sleep(500 * time.Millisecond)
	e.RunTasks()
	held, reserved, inflight, queued, _ := e.W.NetBudgetUsageForTest()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	t.Logf("ok %s err %s, held %d KiB, reserved %d, in flight %d, queued %d, heap +%d MiB (peak sys %d MiB)", e.String(`String(ok)`), e.String(`String(err)`),
		held>>10, reserved, inflight, queued, (int64(after.HeapInuse)-int64(before.HeapInuse))>>20, after.Sys>>20)
	if held > limit {
		t.Errorf("held %d > limit %d", held, limit)
	}
	if ok := int64(e.Eval(`ok`).Export().(float64)); held > ok*(1<<20) {
		t.Errorf("%d bytes held for %d unread bodies", held, ok)
	}
	if d := int64(after.HeapInuse) - int64(before.HeapInuse); d > 3*limit {
		t.Errorf("heap grew by %d MiB", d>>20)
	}
	// drop them: once collected, their bodies close and the waiting
	// requests run (and are dropped too)
	e.Run(`keep = []; keepOn = false;`)
	if !e.Wait(60*time.Second, func() bool {
		runtime.GC()
		return e.String(`String(ok + err)`) == fmt.Sprint(n)
	}) {
		t.Fatalf("fetches did not settle after the responses were dropped: %s", e.String(`ok + "/" + err`))
	}
	e.Run(fmt.Sprintf(`var ok2 = 0, err2 = 0; for (let i = 0; i < 8; i++) fetch("/c?" + i).then(r => r.text()).then(t => ok2 += t.length === %d, () => err2++);`, size))
	if !e.Wait(60*time.Second, func() bool {
		runtime.GC()
		return e.String(`String(ok2 + err2)`) == "8"
	}) {
		t.Fatalf("fetches after release did not settle")
	}
	if got := e.String(`ok2 + "/" + err2`); got != "8/0" {
		t.Errorf("after dropping the responses: %s (ok/err), want 8/0", got)
	}
}

// Under concurrency later requests get smaller reservations; a GET whose
// body outgrows its reservation is retried with a full one, so a burst
// of read-and-dropped bodies all succeed.
func TestNetReservationRetry(t *testing.T) {
	body := strings.Repeat("y", 4<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, body)
	}))
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	e.W.SetNetBudgetLimitForTest(96 << 20)
	e.Run(`var ok = 0, err = 0;
	  for (let i = 0; i < 30; i++) fetch("/r?" + i).then(r => r.arrayBuffer()).then(b => { ok += b.byteLength === 4194304 }, () => err++);`)
	if !e.Wait(60*time.Second, func() bool { return e.String(`String(ok + err)`) == "30" }) {
		held, reserved, inflight, queued, _ := e.W.NetBudgetUsageForTest()
		t.Fatalf("fetches did not settle: %s (ok/err); held %d KiB, reserved %d KiB, in flight %d, queued %d",
			e.String(`ok + "/" + err`), held>>10, reserved>>10, inflight, queued)
	}
	if got := e.String(`ok + "/" + err`); got != "30/0" {
		t.Errorf("got %s (ok/err), want 30/0", got)
	}
}

// wsSink accepts WebSockets and holds them open until the client goes.
func wsSink(t *testing.T, count *atomic.Int64) *httptest.Server {
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		count.Add(1)
		defer count.Add(-1)
		io.Copy(io.Discard, c)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A WebSocket flood is capped per host (and per page); the rest fail with
// error + close events. Closing releases the slots.
func TestNetWebSocketFlood(t *testing.T) {
	var open atomic.Int64
	srv := wsSink(t, &open)
	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	e.Run(fmt.Sprintf(`var socks = [], opened = 0, failed = 0, closed = 0;
	  for (let i = 0; i < 100; i++) { const s = new WebSocket(%q); s.onopen = () => opened++; s.onerror = () => failed++; s.onclose = () => closed++; socks.push(s); }`, wsURL))
	if !e.Wait(10*time.Second, func() bool { return e.String(`String(opened + failed)`) == "100" }) {
		t.Fatalf("sockets did not settle: %s", e.String(`opened + "/" + failed`))
	}
	if got := e.String(`opened + "/" + failed`); got != fmt.Sprintf("%d/%d", webapi.WSMaxPerHostForTest, 100-webapi.WSMaxPerHostForTest) {
		t.Errorf("opened/failed = %s, want %d/%d", got, webapi.WSMaxPerHostForTest, 100-webapi.WSMaxPerHostForTest)
	}
	if n := open.Load(); n > int64(webapi.WSMaxPerHostForTest) {
		t.Errorf("server holds %d sockets", n)
	}
	e.Run(`socks.forEach(s => s.close()); socks = [];`)
	if !e.Wait(10*time.Second, func() bool {
		_, _, _, _, ws := e.W.NetBudgetUsageForTest()
		return ws == 0
	}) {
		_, _, _, _, ws := e.W.NetBudgetUsageForTest()
		t.Fatalf("%d WebSockets still counted after close", ws)
	}
	// the slots are free again
	e.Run(fmt.Sprintf(`var again = 0; for (let i = 0; i < 5; i++) { const s = new WebSocket(%q); s.onopen = () => { again++; s.close() } }`, wsURL))
	if !e.WaitJS(10*time.Second, "again === 5") {
		t.Errorf("reopen after close: %s", e.String(`String(again)`))
	}
}

// Incoming WebSocket data is not read while script has not consumed what
// was received (backpressure through TCP), and all of it arrives once
// script runs.
func TestNetWebSocketBackpressure(t *testing.T) {
	const msgs, size = 200, 1 << 20
	var sent atomic.Int64
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		buf := make([]byte, size)
		for i := 0; i < msgs; i++ {
			if err := websocket.Message.Send(c, buf); err != nil {
				return
			}
			sent.Add(1)
		}
		io.Copy(io.Discard, c)
	}))
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	e.Run(fmt.Sprintf(`var got = 0, bytes = 0; var s = new WebSocket(%q); s.binaryType = "arraybuffer";
	  s.onmessage = ev => { got++; bytes += ev.data.byteLength };`, wsURL))
	if !e.WaitJS(5*time.Second, "s.readyState === 1") {
		t.Fatal("no open")
	}
	// script does not run (no tasks): the reader must stall
	time.Sleep(time.Second)
	held, _, _, _, _ := e.W.NetBudgetUsageForTest()
	n := sent.Load()
	t.Logf("server sent %d MiB while the page took nothing; %d MiB charged", n, held>>20)
	// 16 MiB undelivered + kernel socket buffers (a few MiB on loopback)
	if n > 64 {
		t.Errorf("server sent %d x 1 MiB without the page reading (no backpressure)", n)
	}
	if held > webapi.WSMaxPendingForTest+(4<<20) {
		t.Errorf("%d bytes charged for undelivered messages", held)
	}
	if !e.WaitJS(30*time.Second, fmt.Sprintf("got === %d", msgs)) {
		t.Fatalf("only %s messages delivered", e.String(`String(got)`))
	}
	e.Expect(`String(bytes)`, fmt.Sprint(msgs*size))
}

// rawWSServer completes a WebSocket handshake by hand and then runs fn
// on the raw connection (malformed or hostile peers).
func rawWSServer(t *testing.T, fn func(c io.ReadWriter, key string)) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		c, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		fn(struct {
			io.Reader
			io.Writer
		}{brw, c}, r.Header.Get("Sec-WebSocket-Key"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wsAccept(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

// Hostile peers: a frame announcing a huge length fails the connection
// without allocating it; endless handshake headers fail quickly.
func TestNetWebSocketHostilePeer(t *testing.T) {
	big := rawWSServer(t, func(c io.ReadWriter, key string) {
		fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", wsAccept(key))
		c.Write([]byte{0x82, 127, 0, 0, 1, 0, 0, 0, 0, 0}) // 2^40 bytes
		io.Copy(io.Discard, c)
	})
	announce := rawWSServer(t, func(c io.ReadWriter, key string) {
		fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", wsAccept(key))
		c.Write([]byte{0x82, 127, 0, 0, 0, 0, 0x03, 0xff, 0xff, 0xff}) // 64 MiB - 1, never sent
		io.Copy(io.Discard, c)
	})
	headers := rawWSServer(t, func(c io.ReadWriter, key string) {
		bw := bufio.NewWriter(c)
		fmt.Fprintf(bw, "HTTP/1.1 101 Switching Protocols\r\n")
		line := "X-Pad: " + strings.Repeat("a", 1000) + "\r\n"
		for i := 0; i < 100000; i++ {
			if _, err := bw.WriteString(line); err != nil {
				return
			}
		}
		bw.Flush()
	})
	e := netEnv(t, big.URL+"/", "")
	defer e.W.Close()
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	e.Run(fmt.Sprintf(`var res = {};
	  function watch(name, u) { const s = new WebSocket(u); s.onerror = () => res[name + "e"] = 1; s.onclose = ev => res[name] = ev.code; }
	  watch("big", %q); watch("announce", %q); watch("headers", %q);`,
		"ws"+strings.TrimPrefix(big.URL, "http"), "ws"+strings.TrimPrefix(announce.URL, "http"), "ws"+strings.TrimPrefix(headers.URL, "http")))
	start := time.Now()
	if !e.WaitJS(10*time.Second, "res.big && res.headers") {
		t.Fatalf("no close: %s", e.String(`JSON.stringify(res)`))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("hostile handshake took %v to fail", d)
	}
	e.Expect(`res.big + ":" + res.bige + ":" + res.headers`, "1006:1:1006")
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if d := int64(after.HeapInuse) - int64(before.HeapInuse); d > 32<<20 {
		t.Errorf("heap grew by %d MiB for announced-but-unsent frames", d>>20)
	}
	e.Expect(`String(res.announce)`, "undefined") // still waiting for the data
}

// bufferedAmount past the send limit fails the connection.
func TestNetWebSocketSendLimit(t *testing.T) {
	defer webapi.SetWSSendLimitForTest(1 << 20)()
	stall := make(chan struct{})
	defer close(stall)
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) { <-stall }))
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	e.Run(fmt.Sprintf(`var res = ""; var s = new WebSocket(%q);
	  s.onopen = () => { const chunk = new Uint8Array(65536); for (let i = 0; i < 400 && s.readyState === 1; i++) s.send(chunk); };
	  s.onclose = ev => res = "close:" + ev.code;`, "ws"+strings.TrimPrefix(srv.URL, "http")))
	if !e.WaitJS(10*time.Second, `res !== ""`) {
		t.Fatalf("socket not failed; bufferedAmount=%s", e.String(`String(s.bufferedAmount)`))
	}
	e.Expect(`res`, "close:1006")
	if !strings.Contains(e.ConsoleText(), "send queue overflow") {
		t.Errorf("console: %s", e.ConsoleText())
	}
}

// ws: from an https context throws SecurityError (loopback excepted);
// HSTS hosts are upgraded to wss:; workers apply the same policy.
func TestNetWebSocketMixedContent(t *testing.T) {
	ld := netload.NewLoader()
	ld.HSTS.Import([]netload.HSTSEntry{{Host: "hsts.example", Expires: time.Now().Add(time.Hour)}})
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://secure.example/", Loader: netload.NewLoader()})
	defer e.W.Close()
	e.Expect(`(function(){try{new WebSocket("ws://plain.example/x");return "no"}catch(e){return e.name}})()`, "SecurityError")
	e.Expect(`(function(){try{new WebSocket("http://plain.example/x");return "no"}catch(e){return e.name}})()`, "SecurityError")
	e.Expect(`(function(){try{new WebSocket("ws://127.0.0.1:9/").close();return "ok"}catch(e){return e.name}})()`, "ok")
	e.Expect(`(function(){try{new WebSocket("wss://127.0.0.1:9/").close();return "ok"}catch(e){return e.name}})()`, "ok")
	if !strings.Contains(e.ConsoleText(), "Mixed Content") {
		t.Errorf("no console warning: %s", e.ConsoleText())
	}
	// worker from the https page
	e.Run(`var wres = ""; var wk = new Worker(URL.createObjectURL(new Blob([
	  'postMessage((function(){try{new WebSocket("ws://plain.example/");return "no"}catch(e){return e.name}})())'])));
	  wk.onmessage = ev => wres = ev.data;`)
	if !e.WaitJS(10*time.Second, `wres !== ""`) {
		t.Fatalf("no worker answer: %s", e.ConsoleText())
	}
	e.Expect(`wres`, "SecurityError")
	// an http page may use ws:; HSTS hosts are upgraded (Mixed Content is
	// checked first, as Chrome's renderer does before the network stack)
	e2 := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "http://plain.example/", Loader: ld})
	defer e2.W.Close()
	if got, err := e2.W.WSTargetForTest("ws://plain.example/"); err != nil || got != "ws://plain.example/" {
		t.Errorf("http page: %q, %v", got, err)
	}
	if got, err := e2.W.WSTargetForTest("ws://hsts.example/chat?x=1"); err != nil || got != "wss://hsts.example/chat?x=1" {
		t.Errorf("HSTS upgrade: %q, %v", got, err)
	}
}

// A timer storm is run in bounded passes; missed interval ticks are
// dropped; Interrupt ends the pass after the interrupted callback.
func TestTimerStormBoundedPasses(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>")
	defer e.W.Close()
	e.Run(`var n = 0; for (let i = 0; i < 1000; i++) setTimeout(() => { n++; for (let k = 0; k < 20000; k++) {} }, 0);`)
	start := time.Now()
	e.W.RunDueTimers(e.Clock)
	d := time.Since(start)
	n := int(e.Eval(`n`).Export().(float64))
	t.Logf("one pass: %d callbacks in %v", n, d)
	if n < 1 || n > webapi.TimerPassMaxForTest {
		t.Errorf("one pass ran %d callbacks", n)
	}
	if d > 100*time.Millisecond {
		t.Errorf("one pass took %v", d)
	}
	for i := 0; i < 1000 && e.String(`String(n)`) != "1000"; i++ {
		e.W.RunDueTimers(e.Clock)
	}
	e.Expect(`String(n)`, "1000")

	// missed ticks: a 10 ms interval 10 s late runs once or twice, not 1000 times
	e.Run(`var m = 0; var iv = setInterval(() => m++, 10);`)
	e.Clock = e.Clock.Add(10 * time.Second)
	for i := 0; i < 100; i++ {
		next, ok := e.W.NextTimerDeadline()
		if !ok || next.After(e.Clock) {
			break
		}
		e.W.RunDueTimers(e.Clock)
	}
	if m := e.Eval(`m`).Export().(float64); m < 1 || m > 2 {
		t.Errorf("late interval ran %v times", m)
	}
	e.Run(`clearInterval(iv)`)

	// Interrupt: a runaway callback is terminated and the pass ends; the
	// timers behind it wait for the next pass
	e.Run(`var after = 0; setTimeout(() => { for (;;) {} }, 0); for (let i = 0; i < 10; i++) setTimeout(() => after++, 0);`)
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.W.Interrupt("stopped by test")
	}()
	start = time.Now()
	e.W.RunDueTimers(e.Clock)
	if d := time.Since(start); d > 50*time.Millisecond+100*time.Millisecond {
		t.Errorf("interrupted pass returned after %v", d)
	}
	e.Expect(`String(after)`, "0")
	e.W.RunDueTimers(e.Clock)
	e.Expect(`String(after)`, "10")
}
