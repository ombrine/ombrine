package webapi_test

// Regression tests for the findings of the independent (Neon) review of
// webapi (network budget, fetch/XHR, WebSocket, timers, structured clone,
// workers and messaging). See TODO.md, "Independent review (Neon)".

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// C1: a port transferred away while its transfer is being serialized
// (from a getter) must fail the outer transfer with a DataCloneError,
// and must not leave the process-wide messaging lock held.
func TestNeonC1ReentrantPortTransfer(t *testing.T) {
	e1 := msgEnv(t, "http://a.test/")
	e2 := msgEnv(t, "http://b.test/")
	got := e1.String(`(function(){
		const mc = new MessageChannel();
		const p = mc.port1;
		const buf = new ArrayBuffer(8);
		const out = [];
		const run = (obj, transfer) => {
			try { structuredClone(obj, { transfer }); out.push("no-error"); }
			catch (e) { out.push(e.name + ":" + (e instanceof DOMException)); }
		};
		run({ get evil() { structuredClone(p, { transfer: [p] }); return 1; } }, [p]);
		run({ get evil() { structuredClone(buf, { transfer: [buf] }); return 1; } }, [buf]);
		const mc2 = new MessageChannel();
		run({ get evil() { mc2.port1.postMessage(0, [mc2.port2]); return 1; } }, [mc2.port2]);
		return out.join(",");
	})()`)
	if got != "DataCloneError:true,DataCloneError:true,DataCloneError:true" {
		t.Errorf("reentrant transfer: %s (console %s)", got, e1.ConsoleText())
	}
	done := make(chan string, 1)
	go func() { done <- e2.String(`(new MessageChannel(), new BroadcastChannel("x").close(), "ok")`) }()
	select {
	case res := <-done:
		if res != "ok" {
			t.Errorf("second window: %s", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("messaging lock left held: an unrelated window deadlocked")
	}
}

// Probe 10 of H4: an ImageBitmap listed twice in a transfer list is a
// DataCloneError, as a duplicate port or ArrayBuffer is.
func TestNeonTransferDuplicateBitmap(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	got := e.String(`(function(){
		const oc = new OffscreenCanvas(16, 16);
		oc.getContext("2d");
		const bmp = oc.transferToImageBitmap();
		try { structuredClone(bmp, { transfer: [bmp, bmp] }); return "accepted"; }
		catch (e) { return e.name + ":" + bmp.width; }
	})()`)
	if got != "DataCloneError:16" {
		t.Errorf("duplicate bitmap transfer: %s", got)
	}
}

// H1: a terminated worker must stop running script whatever it does
// next: a queued microtask, further animation frame callbacks, timers,
// or more listeners of the same event.
func TestNeonWorkerTerminateIsFinal(t *testing.T) {
	cases := map[string]string{
		"microtask": `Promise.resolve().then(() => { for (;;) {} }); postMessage("started"); for (;;) {}`,
		"raf": `requestAnimationFrame(() => { postMessage("started"); for (;;) {} });
			requestAnimationFrame(() => { for (;;) {} });`,
		"timers": `setTimeout(() => { postMessage("started"); for (;;) {} }, 0);
			setTimeout(() => { for (;;) {} }, 0); setTimeout(() => { for (;;) {} }, 0);`,
		"listeners": `addEventListener("message", () => { postMessage("started"); for (;;) {} });
			addEventListener("message", () => { for (;;) {} });
			addEventListener("message", () => { for (;;) {} });`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			s := newWorkerServer(t, map[string]string{"/w.js": js + "\n" + src})
			e := workerEnv(t, s)
			e.Run(`var log = []; var wk = new Worker("/w.js"); wk.onmessage = (ev) => log.push(ev.data); wk.postMessage(1);`)
			waitLog(t, e, 1)
			time.Sleep(20 * time.Millisecond)
			e.Run(`wk.terminate()`)
			if !waitWorkers(e, 0, 2*time.Second) {
				t.Fatalf("worker survived terminate(): %d live", e.W.LiveWorkers())
			}
		})
	}
	// Window.Close terminates the workers of the window the same way
	s := newWorkerServer(t, map[string]string{"/w.js": js + "\n" + cases["microtask"]})
	e := workerEnv(t, s)
	e.Run(`var log = []; var wk = new Worker("/w.js"); wk.onmessage = (ev) => log.push(ev.data);`)
	waitLog(t, e, 1)
	time.Sleep(20 * time.Millisecond)
	e.W.Close()
	if !waitWorkers(e, 0, 2*time.Second) {
		t.Fatalf("worker survived Window.Close: %d live", e.W.LiveWorkers())
	}
}

// stallServer serves /stall and /stall.js, which answer only when the
// request is canceled or the test ends.
func stallServer(t *testing.T) (*httptest.Server, chan struct{}) {
	t.Helper()
	entered := make(chan struct{}, 16)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		io.WriteString(w, "export default 1;")
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	return srv, entered
}

// H2: a synchronous XHR or a dynamic import() blocking the event loop on
// a stalled server is abandoned when the script is interrupted (Stop,
// StopScript, page close) or exceeds its time limit.
func TestNeonBlockingFetchInterruptible(t *testing.T) {
	scripts := map[string]string{
		"syncXHR": `(function(){ try { const x = new XMLHttpRequest(); x.open("GET", "/stall", false); x.send(); return "returned"; } catch (e) { return "threw " + e; } })()`,
		"import":  `import("/stall.js"); "returned"`,
	}
	for name, src := range scripts {
		for _, how := range []string{"interrupt", "timelimit"} {
			t.Run(name+"/"+how, func(t *testing.T) {
				srv, entered := stallServer(t)
				opts := webapitest.Options{URL: srv.URL + "/page", Loader: netload.NewLoader()}
				if how == "timelimit" {
					opts.Window.TimeLimit = 200 * time.Millisecond
				}
				e := webapitest.New(t, "<!doctype html><body></body>", opts)
				t.Cleanup(e.W.Close)
				done := make(chan error, 1)
				go func() {
					_, err := e.W.Eval(src)
					done <- err
				}()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("request never reached the server")
				}
				start := time.Now()
				if how == "interrupt" {
					e.W.Interrupt("stopped by test")
				}
				select {
				case err := <-done:
					// import() loads in a microtask: the script itself completed
					if name == "syncXHR" && (err == nil || !strings.Contains(err.Error(), map[string]string{"interrupt": "stopped by test", "timelimit": "time limit"}[how])) {
						t.Errorf("script result: %v", err)
					}
					t.Logf("returned %v after the interrupt", time.Since(start))
				case <-time.After(3 * time.Second):
					t.Fatal("blocking fetch ignored the interrupt")
				}
			})
		}
	}
}

// H3: a dedicated worker of a cross-site frame has the frame's site for
// cookies: its WebSocket handshakes carry no SameSite=Strict/Lax
// cookies. A blob: worker of a same-site page keeps them.
func TestNeonWorkerWebSocketSiteForCookies(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	arrived := make(chan string, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("/w.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		io.WriteString(w, `new WebSocket(location.origin.replace(/^http/, "ws") + "/ws?" + (self.name || "worker"));`)
	})
	mux.Handle("/ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.RawQuery] = r.Header.Get("Cookie")
		mu.Unlock()
		arrived <- r.URL.RawQuery
		websocket.Handler(func(c *websocket.Conn) { time.Sleep(50 * time.Millisecond) }).ServeHTTP(w, r)
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	jar := netload.NewCookieJar()
	ld.Jar = jar
	u, _ := url.Parse(srv.URL + "/")
	jar.SetCookiesFromResponse(u, []*http.Cookie{
		{Name: "strict", Value: "S", Path: "/", SameSite: http.SameSiteStrictMode},
		{Name: "lax", Value: "L", Path: "/", SameSite: http.SameSiteLaxMode},
	}, netload.CookieContext{SiteForCookies: u, TopLevelNav: true})

	wait := func(tag string) string {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			mu.Lock()
			c, ok := seen[tag]
			mu.Unlock()
			if ok {
				return c
			}
			select {
			case <-arrived:
			case <-deadline:
				t.Fatalf("no handshake for %s", tag)
			}
		}
	}

	top := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "http://attacker.test/", Loader: ld})
	defer top.W.Close()
	child := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: srv.URL + "/frame", Loader: ld})
	defer child.W.Close()
	child.W.SetFrameParent(top.W, nil)
	child.Run(`new WebSocket(location.origin.replace(/^http/, "ws") + "/ws?direct"); new Worker("/w.js", {name: "framed"});`)
	if c := wait("direct"); c != "" {
		t.Errorf("cross-site frame WebSocket sent %q", c)
	}
	if c := wait("framed"); strings.Contains(c, "strict=") || strings.Contains(c, "lax=") {
		t.Errorf("cross-site frame's worker WebSocket sent SameSite cookies: %q", c)
	}

	same := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: srv.URL + "/page", Loader: ld})
	defer same.W.Close()
	same.Run(`new Worker(URL.createObjectURL(new Blob(['new WebSocket(location.origin.replace(/^http/, "ws") + "/ws?blob")'], {type: "text/javascript"})));`)
	if c := wait("blob"); !strings.Contains(c, "strict=S") || !strings.Contains(c, "lax=L") {
		t.Errorf("same-site blob worker WebSocket lost its cookies: %q", c)
	}
}

// H4.1: binary WebSocket messages delivered as Blobs stay charged to the
// page's network budget while the Blob holds their bytes.
func TestNeonWebSocketBlobStaysCharged(t *testing.T) {
	chunk := make([]byte, 1<<20)
	mux := http.NewServeMux()
	mux.Handle("/ws", websocket.Handler(func(c *websocket.Conn) {
		for i := 0; i < 4; i++ {
			if websocket.Message.Send(c, chunk) != nil {
				return
			}
		}
		time.Sleep(3 * time.Second)
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: srv.URL + "/", Loader: ld})
	defer e.W.Close()
	e.Run(`var blobs = []; var ws = new WebSocket(location.origin.replace(/^http/, "ws") + "/ws"); ws.onmessage = (ev) => blobs.push(ev.data);`)
	if !e.WaitJS(5*time.Second, `blobs.length >= 4`) {
		t.Fatalf("got %s blobs", e.String(`String(blobs.length)`))
	}
	runtime.GC()
	held, _, _, _, _ := e.W.NetBudgetUsageForTest()
	if held < 4<<20 {
		t.Errorf("4 MiB of retained Blob bytes, %d charged", held)
	}
	e.Run(`blobs = []; ws.close()`)
}

// H4.2: messages queued on a port nobody reads are bounded by the page's
// network budget; the bytes are returned once delivered.
func TestNeonPortQueueBudget(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	e.W.SetNetBudgetLimitForTest(16 << 20)
	e.Run(`var got = 0; var mc = new MessageChannel(); var buf = new Uint8Array(2 << 20);
		for (let i = 0; i < 40; i++) mc.port1.postMessage(buf);`)
	held, _, _, _, _ := e.W.NetBudgetUsageForTest()
	if held > 16<<20 {
		t.Errorf("queued %d bytes over a 16 MiB budget", held)
	}
	e.Run(`mc.port2.onmessage = () => got++;`)
	e.RunTasks()
	n := e.String(`String(got)`)
	if n == "0" || n == "40" {
		t.Errorf("delivered %s of 40 messages (want the ones that fit)", n)
	}
	if held, _, _, _, _ := e.W.NetBudgetUsageForTest(); held != 0 {
		t.Errorf("%d bytes still charged after delivery", held)
	}
	// a worker's implicit port is bounded the same way
	e.Run(`mc.port2.close(); mc.port1.postMessage(buf);`)
	if held, _, _, _, _ := e.W.NetBudgetUsageForTest(); held != 0 {
		t.Errorf("%d bytes charged for a message to a closed port", held)
	}
}

// H4.3: structured clones of ImageBitmaps are charged to the clone
// bounds, and deserialized bitmaps to the window's canvas budget.
func TestNeonImageBitmapCloneBudget(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(64 << 20)()
	e := msgEnv(t, "http://a.test/")
	got := e.String(`(function(){
		const oc = new OffscreenCanvas(2048, 2048); // 4M pixels
		oc.getContext("2d");
		const bmp = oc.transferToImageBitmap();
		globalThis.keep = [bmp];
		for (let i = 0; i < 40; i++) {
			try { keep.push(structuredClone(bmp)); } catch (e) { return "stopped at " + i + ": " + e.name; }
		}
		return "cloned all";
	})()`)
	if !strings.HasPrefix(got, "stopped at ") || !strings.HasSuffix(got, "DataCloneError") {
		t.Errorf("40 clones of a 16 MiB bitmap: %s", got)
	}
	e.Run(`keep = null`)
}

// H4.4: a streamed request body is charged to the page's network budget
// while it is being read.
func TestNeonFetchStreamBodyBudget(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	e.W.SetNetBudgetLimitForTest(8 << 20)
	e.Run(`var errs = 0; var chunk = new Uint8Array(1 << 20);
		for (let i = 0; i < 4; i++) {
			let n = 0;
			const rs = new ReadableStream({ pull(c) { if (n++ < 4) c.enqueue(chunk); } });
			fetch("http://a.test/post", { method: "POST", duplex: "half", body: rs }).catch(() => errs++);
		}`)
	for i := 0; i < 50; i++ {
		e.W.PerformMicrotaskCheckpoint()
		e.RunTasks()
	}
	held, _, _, _, _ := e.W.NetBudgetUsageForTest()
	if held > 8<<20 {
		t.Errorf("%d bytes of stream bodies over an 8 MiB budget", held)
	}
	if e.String(`String(errs)`) == "0" {
		t.Errorf("16 MiB of open stream bodies fit in an 8 MiB budget (held %d)", held)
	}
}

// M1: an animation frame callback terminated by the time limit ends the
// pass; the remaining callbacks wait for the next frame.
func TestNeonRAFTimeLimitEndsPass(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "http://a.test/",
		Window: webapi.Options{TimeLimit: 60 * time.Millisecond}})
	defer e.W.Close()
	e.Run(`var entered = 0; for (let i = 0; i < 5; i++) requestAnimationFrame(() => { entered++; for (;;) {} });`)
	e.W.RunAnimationFrameCallbacks(16)
	if got := e.String(`String(entered)`); got != "1" {
		t.Errorf("one pass entered %s runaway callbacks", got)
	}
	e.W.RunAnimationFrameCallbacks(32)
	if got := e.String(`String(entered)`); got != "2" {
		t.Errorf("second pass: entered %s", got)
	}
}

// M2: the clone helpers are captured before page script runs and do not
// trust page-controlled properties.
func TestNeonCloneHelpersTamperProof(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	got := e.String(`(function(){
		const out = [];
		delete RegExp.prototype.source;
		delete RegExp.prototype.flags;
		const ArrayFrom = Array.from;
		Array.from = () => { throw new Error("hijacked"); };
		Object.keys = () => ["hijacked"];
		try { out.push(JSON.stringify(structuredClone({a: 1, m: new Map([[1, 2]])}, null).a)); } catch (e) { out.push("threw " + e); }
		Array.from = ArrayFrom;
		const fake = structuredClone({ [Symbol.toStringTag]: "Error", name: "constructor", message: "hello" });
		out.push(Object.getPrototypeOf(fake) === Object.prototype && fake.name === "constructor");
		const e1 = structuredClone(Object.assign(new Error("m"), { name: "constructor" }));
		out.push(e1 instanceof Error && e1.name === "Error");
		const d = structuredClone({ [Symbol.toStringTag]: "Date", x: 1 });
		out.push(d.x === 1 && !(d instanceof Date));
		const ta = new Uint8Array([1, 2, 3]);
		Object.defineProperty(ta, "length", { value: 1000 });
		Object.defineProperty(ta, "buffer", { value: new ArrayBuffer(4096) });
		const tc = structuredClone(ta);
		out.push(tc.length === 3 && tc.buffer.byteLength === 3);
		return out.join(",");
	})()`)
	if got != "1,true,true,true,true" {
		t.Errorf("tampered clone: %s (console %s)", got, e.ConsoleText())
	}
}

// M3: Map/Set entries, primitives and repeated references count towards
// the serialization bounds.
func TestNeonCloneBoundsCountEntries(t *testing.T) {
	defer webapi.SetCloneNodeLimitForTest(1000)()
	e := msgEnv(t, "http://a.test/")
	got := e.String(`(function(){
		const o = {};
		const s = new Set(), m = new Map(), a = [];
		for (let i = 0; i < 2000; i++) { s.add(i); m.set(i, o); a.push(o); }
		const out = [];
		for (const v of [s, m, a, new Set([1, 2, 3])]) {
			try { structuredClone(v); out.push("cloned"); } catch (e) { out.push(e.name); }
		}
		return out.join(",");
	})()`)
	if got != "DataCloneError,DataCloneError,DataCloneError,cloned" {
		t.Errorf("2000-entry Set, Map, array of one object, small Set: %s", got)
	}
}

// L1: a send() started again by a loadstart listener of the first one
// owns the request: one response, one load event.
func TestNeonXHRLoadstartReentrancy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" {
			time.Sleep(60 * time.Millisecond)
		}
		io.WriteString(w, "body:"+r.URL.Path)
	}))
	defer srv.Close()
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: srv.URL + "/", Loader: ld})
	defer e.W.Close()
	e.Run(`var loads = []; var again = false; var x = new XMLHttpRequest();
		x.onloadstart = () => { if (!again) { again = true; x.open("GET", "/second"); x.send(); } };
		x.onload = () => loads.push(x.responseText);
		x.open("GET", "/first"); x.send();`)
	if !e.WaitJS(3*time.Second, `loads.length >= 1`) {
		t.Fatalf("no load")
	}
	time.Sleep(200 * time.Millisecond)
	e.RunTasks()
	if got := e.String(`loads.join(",")`); got != "body:/second" {
		t.Errorf("loads: %s", got)
	}
}

// L2: closing a window closes the message ports it owns, so their
// entangled peers elsewhere stop referencing it.
func TestNeonCloseClosesOwnedPorts(t *testing.T) {
	a := msgEnv(t, "http://a.test/")
	b := msgEnv(t, "http://a.test/")
	a.Run(`var mc = new MessageChannel(); mc.port1.onmessage = () => {};`)
	if a.W.OwnedPortsForTest() != 2 {
		t.Fatalf("owned ports: %d", a.W.OwnedPortsForTest())
	}
	a.W.Close()
	if n := a.W.OwnedPortsForTest(); n != 0 {
		t.Errorf("closed window still owns %d ports", n)
	}
	_ = b
}

// M4: bytes stay in the send queue until written: while a write blocks
// on a peer that does not read, further sends still count against the
// queue limit (they used to see an empty queue).
func TestNeonWebSocketSendQueueCountsUnwritten(t *testing.T) {
	defer webapi.SetWSSendLimitForTest(32 << 20)()
	stall := make(chan struct{})
	defer close(stall)
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) { <-stall }))
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	e.Run(`var res = ""; var s = new WebSocket("ws` + strings.TrimPrefix(srv.URL, "http") + `");
		s.onclose = ev => res = "close:" + ev.code;`)
	if !e.WaitJS(5*time.Second, `s.readyState === 1`) {
		t.Fatal("not open")
	}
	e.Run(`s.send(new Uint8Array(32 << 20))`) // exactly the limit: the writer takes it and blocks
	time.Sleep(300 * time.Millisecond)
	e.Run(`s.send(new Uint8Array(1 << 20))`)
	if !e.WaitJS(5*time.Second, `res !== ""`) {
		t.Fatalf("a send over the queue limit was accepted while the first was unwritten (bufferedAmount %s)", e.String(`String(s.bufferedAmount)`))
	}
	e.Expect(`res`, "close:1006")
}

// structuredClone of many small objects must not probe types by throwing
// (every thrown TypeError captures a stack): 100k objects in well under
// 100 ms (dogfood: theverge.com, washingtonpost.com froze for 30-55 s).
func BenchmarkStructuredClone100kObjects(b *testing.B) {
	e := webapitest.New(b, "<!doctype html><body></body>", webapitest.Options{URL: "http://a.test/"})
	defer e.W.Close()
	e.Run(`var data = []; for (let i = 0; i < 100000; i++) data.push({id: i, name: "n" + i, ok: true});`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`structuredClone(data)`)
	}
}

// The same as a test with a loose bound (CI machines vary), plus a clone
// thrown from a very long source line (stack capture cost).
func TestNeonStructuredCloneFast(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	e.Run(`var data = []; for (let i = 0; i < 100000; i++) data.push({id: i, name: "n" + i, ok: true});`)
	start := time.Now()
	e.Run(`var c = structuredClone(data);`)
	d := time.Since(start)
	t.Logf("100k objects: %v", d)
	if d > raceSlowdown*time.Second {
		t.Errorf("structuredClone of 100k small objects took %v", d)
	}
	e.Expect(`c.length + ":" + c[99999].name + ":" + (c[5] !== data[5])`, "100000:n99999:true")
	// from the end of a ~1 MB source line (minified bundles): nothing in
	// the clone may capture a stack (each capture is O(line length))
	src := `var pad = "` + strings.Repeat("x", 1<<20) + `"; var small = data.slice(0, 5000); var t0 = Date.now(); var c2 = structuredClone(small);`
	start = time.Now()
	e.Run(src)
	d = time.Since(start)
	t.Logf("5000 objects at the end of a 1 MB line: %v", d)
	if d > raceSlowdown*time.Second {
		t.Errorf("structuredClone from a long source line took %v", d)
	}
	start = time.Now()
	e.Run(`var j = JSON.parse(JSON.stringify(data));`)
	t.Logf("JSON round trip for comparison: %v", time.Since(start))
	start = time.Now()
	e.Run(`var k = data.map(o => ({id: o.id, name: o.name, ok: o.ok}));`)
	t.Logf("JS copy loop for comparison: %v", time.Since(start))
}
