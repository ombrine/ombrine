package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// workerServer serves fixed responses: path -> "content-type\nbody".
type workerServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string
}

func newWorkerServer(t *testing.T, files map[string]string) *workerServer {
	t.Helper()
	s := &workerServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r.URL.Path)
		s.mu.Unlock()
		if r.URL.Path == "/redirect-away" {
			http.Redirect(w, r, "http://other.invalid/w.js", http.StatusFound)
			return
		}
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct, body, _ := strings.Cut(f, "\n")
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

// workerEnv opens a window at the server's /page with workers enabled.
func workerEnv(t *testing.T, s *workerServer, opts ...webapi.Options) *webapitest.Env {
	t.Helper()
	o := webapitest.Options{URL: s.URL + "/page", Loader: netload.NewLoader()}
	if len(opts) > 0 {
		o.Window = opts[0]
	}
	e := webapitest.New(t, "<!doctype html><body></body>", o)
	t.Cleanup(e.W.Close)
	return e
}

// waitLog waits until log has n entries and returns them joined by ",".
func waitLog(t *testing.T, e *webapitest.Env, n int) string {
	t.Helper()
	cond := fmt.Sprintf("typeof log !== 'undefined' && log.length >= %d", n)
	if !e.WaitJS(5*time.Second, cond) {
		t.Fatalf("timeout: log=%s console=%s", e.String("typeof log === 'undefined' ? '' : log.join(',')"), e.ConsoleText())
	}
	return e.String("log.join(',')")
}

const js = "text/javascript"

func TestWorkerEchoAndGlobals(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `
onmessage = function(e) { postMessage("echo:" + e.data + ":" + (e.origin === "") + ":" + e.ports.length) };
postMessage([typeof self, self === globalThis, typeof document, typeof window, location.pathname, name,
  typeof TextEncoder, typeof URL, typeof setTimeout, typeof queueMicrotask, typeof structuredClone,
  typeof Blob, typeof fetch, typeof XMLHttpRequest, typeof crypto.getRandomValues, typeof performance.now,
  typeof atob, typeof importScripts, typeof MessageChannel, typeof BroadcastChannel, typeof Worker,
  typeof MouseEvent, typeof SharedWorker, String(self), origin === location.origin,
  self instanceof WorkerGlobalScope, self instanceof DedicatedWorkerGlobalScope, self instanceof EventTarget,
  typeof navigator.userAgent, typeof OffscreenCanvas, typeof ImageData, typeof requestIdleCallback,
  typeof localStorage].join(" "));
`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var w = new Worker("/w.js", {name: "nm"});
w.onmessage = function(e) { log.push(e.data); if (log.length === 1) w.postMessage("hi"); };`)
	got := waitLog(t, e, 2)
	want := "object true undefined undefined /w.js nm function function function function function function function function function function function function function function function undefined undefined [object DedicatedWorkerGlobalScope] true true true true string function function undefined undefined,echo:hi:true:0"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	e.Expect(`typeof SharedWorker`, "undefined")
	e.Expect(`typeof navigator.serviceWorker`, "undefined")
	e.Expect(`String(w)`, "[object Worker]")
}

func TestWorkerMessagesQueuedBeforeStart(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `var n = 0; onmessage = function(e) { n++; postMessage(e.data * 10); if (n === 3) close(); };`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var w = new Worker("/w.js");
w.postMessage(1); w.postMessage(2); w.postMessage(3); w.postMessage(4);
w.onmessage = function(e) { log.push(e.data) };`)
	if got := waitLog(t, e, 3); got != "10,20,30" {
		t.Errorf("got %s", got)
	}
	if !waitWorkers(e, 0, 2*time.Second) {
		t.Errorf("self-closed worker still alive: %d", e.W.LiveWorkers())
	}
	time.Sleep(50 * time.Millisecond)
	e.RunTasks()
	e.Expect(`log.join(",")`, "10,20,30")
}

func waitWorkers(e *webapitest.Env, n int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		e.RunTasks()
		if e.W.LiveWorkers() == n {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return false
}

func TestWorkerPortTransfer(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `
onmessage = function(e) {
  var port = e.ports[0];
  port.onmessage = function(ev) { port.postMessage("pong:" + ev.data); };
  port.postMessage("ready:" + (e.data.port === port) + ":" + e.ports.length);
};`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var w = new Worker("/w.js"); var mc = new MessageChannel();
mc.port1.onmessage = function(e) { log.push(e.data); if (log.length === 1) mc.port1.postMessage("ping"); };
w.postMessage({port: mc.port2}, [mc.port2]);
// the transferred port is detached here: posting on it does nothing
mc.port2.postMessage("lost");`)
	if got := waitLog(t, e, 2); got != "ready:true:1,pong:ping" {
		t.Errorf("got %s", got)
	}
}

func TestWorkerFetchXHRAndTimers(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/data.txt": "text/plain\nhello data",
		"/w.js": js + "\n" + `
fetch("data.txt").then(function(r) { return r.text() }).then(function(t) {
  var x = new XMLHttpRequest(); x.open("GET", "/data.txt", false); x.send();
  setTimeout(function() { postMessage(t + "|" + x.responseText + "|" + x.responseXML + "|" + typeof performance.now()); }, 5);
});`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; new Worker("/w.js").onmessage = function(e) { log.push(e.data) };`)
	// responseXML is [Exposed=Window]: not in workers
	if got := waitLog(t, e, 1); got != "hello data|hello data|undefined|number" {
		t.Errorf("got %s", got)
	}
}

func TestWorkerModuleImports(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/m.js":   js + "\n" + `import {v} from "./dep.js"; const d = await import("./dyn.js"); postMessage(v + d.default + typeof importScripts + (import.meta.url.endsWith("/m.js")));`,
		"/dep.js": js + "\n" + `export const v = "dep:";`,
		"/dyn.js": js + "\n" + `export default "dyn:";`,
		"/bad.js": "text/plain\npostMessage('should not run')",
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; new Worker("/m.js", {type: "module"}).onmessage = function(e) { log.push(e.data) };
var b = new Worker("/bad.js", {type: "module"}); b.onmessage = function(e) { log.push("bad ran") };
b.onerror = function(e) { log.push("bad:" + e.type + ":" + (e instanceof ErrorEvent)) };`)
	got := waitLog(t, e, 2)
	if !strings.Contains(got, "dep:dyn:functiontrue") || !strings.Contains(got, "bad:error:false") {
		t.Errorf("got %s", got)
	}
	// module workers have no importScripts
	if strings.Contains(got, "bad ran") {
		t.Errorf("non-JS module ran: %s", got)
	}
}

func TestWorkerImportScripts(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/a.js":    js + "\n" + `var A = "a";`,
		"/b.js":    "application/javascript\n" + `var B = A + "b";`,
		"/html.js": "text/html\nvar C = 1;",
		"/w.js": js + "\n" + `importScripts("a.js", "/b.js");
var r = B;
try { importScripts("html.js") } catch (e) { r += ":" + e.name }
try { importScripts("missing.js") } catch (e) { r += ":" + e.name }
try { importScripts("http://[") } catch (e) { r += ":" + e.name }
postMessage(r + ":" + typeof C);`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; new Worker("/w.js").onmessage = function(e) { log.push(e.data) };`)
	if got := waitLog(t, e, 1); got != "ab:NetworkError:NetworkError:SyntaxError:undefined" {
		t.Errorf("got %s", got)
	}
}

func TestWorkerErrorPropagation(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/throw.js": js + "\n" + `postMessage("before");
setTimeout(function() { throw new Error("boom") }, 0);`,
		"/handled.js": js + "\n" + `self.onerror = function(msg, file, line, col, err) { postMessage("self:" + msg + ":" + (err instanceof Error)); return true; };
setTimeout(function() { throw new TypeError("quiet") }, 0);`,
		"/syntax.js": js + "\n" + `postMessage(;`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = [];
var w = new Worker("/throw.js");
w.onmessage = function(e) { log.push("msg:" + e.data) };
w.onerror = function(e) { log.push("err:" + e.constructor.name + ":" + e.message + ":" + e.filename.replace(location.origin, "") + ":" + e.lineno + ":" + (e.error === null) + ":" + e.cancelable); e.preventDefault(); };
var h = new Worker("/handled.js");
h.onmessage = function(e) { log.push("h:" + e.data) };
h.onerror = function() { log.push("h:propagated") };
var sx = new Worker("/syntax.js");
sx.onerror = function(e) { log.push("syntax:" + e.constructor.name + ":" + /SyntaxError/.test(e.message)); e.preventDefault(); };`)
	got := waitLog(t, e, 4)
	time.Sleep(50 * time.Millisecond)
	e.RunTasks()
	got = e.String("log.slice().sort().join(',')")
	want := "err:ErrorEvent:Uncaught Error: boom:/throw.js:2:true:true,h:self:Uncaught TypeError: quiet:true,msg:before,syntax:ErrorEvent:true"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// the unhandled error is printed once (by the worker)
	if n := strings.Count(e.ConsoleText(), "boom"); n != 1 {
		t.Errorf("boom printed %d times: %s", n, e.ConsoleText())
	}
}

func TestWorkerLoadErrors(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/html.js": "text/html\npostMessage(1)",
	})
	e := workerEnv(t, s)
	e.Run(`var log = [];
function watch(w, n) { w.onerror = function(e) { log.push(n + ":" + e.constructor.name) }; w.onmessage = function() { log.push(n + ":ran") }; }
watch(new Worker("/missing.js"), "404");
watch(new Worker("/html.js"), "mime");
watch(new Worker("/redirect-away"), "redir");
try { new Worker("http://other.invalid/w.js") } catch (e) { log.push("xo:" + e.name) }
try { new Worker("/w.js", {type: "shared"}) } catch (e) { log.push("type:" + e.name) }
try { new Worker("http://[") } catch (e) { log.push("url:" + e.name) }`)
	waitLog(t, e, 6)
	got := e.String("log.slice().sort().join(',')")
	if got != "404:Event,mime:Event,redir:Event,type:TypeError,url:SyntaxError,xo:SecurityError" {
		t.Errorf("got %s", got)
	}
}

func TestWorkerDataAndBlobOrigins(t *testing.T) {
	s := newWorkerServer(t, map[string]string{})
	e := workerEnv(t, s)
	e.Run(`var log = [];
var d = new Worker("data:text/javascript,postMessage('data:' + self.origin + ':' + location.protocol)");
d.onmessage = function(e) { log.push(e.data) };
var u = URL.createObjectURL(new Blob(["postMessage('blob:' + (self.origin === " + JSON.stringify(location.origin) + "))"], {type: "text/javascript"}));
var b = new Worker(u); b.onmessage = function(e) { log.push(e.data) };`)
	waitLog(t, e, 2)
	if got := e.String("log.slice().sort().join(',')"); got != "blob:true,data:null:data:" {
		t.Errorf("got %s", got)
	}
}

// A worker created from a blob: URL in a secure context is a secure
// context too (the blob URL has its creator's origin): crypto.subtle
// exists (DataDome's device check digests in such a worker).
func TestWorkerBlobSecureContext(t *testing.T) {
	s := newWorkerServer(t, map[string]string{})
	e := workerEnv(t, s)
	e.Run(`var log = [typeof crypto.subtle + ':' + isSecureContext];
var u = URL.createObjectURL(new Blob(["postMessage(typeof crypto.subtle + ':' + isSecureContext + ':' + typeof crypto.randomUUID)"], {type: "text/javascript"}));
var b = new Worker(u); b.onmessage = function(e) { log.push(e.data) };`)
	if got := waitLog(t, e, 2); got != "object:true,object:true:function" {
		t.Errorf("got %s", got)
	}
}

func TestWorkerTerminateBusyLoop(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/busy.js": js + "\n" + `postMessage("spinning"); for (;;) {}`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var w = new Worker("/busy.js"); w.onmessage = function(e) { log.push(e.data) };`)
	waitLog(t, e, 1)
	time.Sleep(20 * time.Millisecond) // well inside the loop
	if e.W.LiveWorkers() != 1 {
		t.Fatalf("live workers %d", e.W.LiveWorkers())
	}
	start := time.Now()
	e.Run(`w.terminate(); w.postMessage("ignored")`)
	if !waitWorkers(e, 0, time.Second) {
		t.Fatalf("worker still running after terminate")
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("terminate took %v", d)
	}
	if strings.Contains(e.ConsoleText(), "terminated") {
		t.Errorf("terminate reported as an error: %s", e.ConsoleText())
	}
}

func TestWorkerLimitAndClose(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/idle.js": js + "\n" + `onmessage = function(e) { postMessage(e.data) };`,
		"/once.js": js + "\n" + `postMessage(location.search); close();`,
	})
	e := workerEnv(t, s, webapi.Options{MaxWorkers: 4})
	// over the limit, workers wait for a slot instead of failing
	e.Run(`var log = []; var ws = [];
for (var i = 0; i < 6; i++) { (function(i) { var w = new Worker("/idle.js"); ws.push(w);
  w.onerror = function(e) { log.push("err" + i) }; w.onmessage = function(e) { log.push("ok" + e.data) }; w.postMessage(i); })(i); }`)
	waitLog(t, e, 4)
	if got := e.String("log.slice().sort().join(',')"); got != "ok0,ok1,ok2,ok3" {
		t.Errorf("got %s", got)
	}
	if n := e.W.LiveWorkers(); n != 4 {
		t.Errorf("live %d", n)
	}
	// terminating one starts the first queued worker, which gets the
	// messages posted to it while it waited
	e.Run(`ws[0].terminate(); log = [];`)
	if got := waitLog(t, e, 1); got != "ok4" {
		t.Errorf("after terminate: %s", got)
	}
	e.Run(`ws[1].terminate(); log = [];`)
	if got := waitLog(t, e, 1); got != "ok5" {
		t.Errorf("after second terminate: %s", got)
	}
	// the queue is bounded too (MaxWorkers*16 waiting workers)
	e.Run(`log = []; var extra = [];
for (var i = 0; i < 66; i++) { (function(i) { var w = new Worker("/idle.js"); extra.push(w);
  w.onerror = function(e) { log.push("err" + i) }; })(i); }`)
	if got := waitLog(t, e, 2); got != "err64,err65" {
		t.Errorf("queue overflow: %s", got)
	}
	e.Run(`ws.concat(extra).forEach(function(w) { w.terminate() }); log = [];`)
	if !waitWorkers(e, 0, 2*time.Second) {
		t.Errorf("live %d after terminating all", e.W.LiveWorkers())
	}
	// workers that finish hand their slot to the queued ones: 26 workers
	// started at once all report (JetStream's bomb-workers)
	e.Run(`log = []; for (var i = 0; i < 26; i++) { var w = new Worker("/once.js?" + i); w.onmessage = function(e) { log.push(e.data) }; }`)
	waitLog(t, e, 26)
	if !waitWorkers(e, 0, 2*time.Second) {
		t.Errorf("live %d after the workers closed", e.W.LiveWorkers())
	}
	// closing the window terminates every worker
	e.Run(`var y = []; for (var i = 0; i < 6; i++) { y.push(new Worker("/idle.js")); }`)
	waitWorkers(e, 4, time.Second)
	e.W.Close()
	if !waitWorkers(e, 0, 2*time.Second) {
		t.Errorf("workers survive Window.Close: %d", e.W.LiveWorkers())
	}
}

func TestWorkerNested(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/outer.js": js + "\n" + `var inner = new Worker("inner.js"); inner.onmessage = function(e) { postMessage("outer got " + e.data) };
inner.onerror = function(e) { postMessage("inner error " + e.message); };`,
		"/inner.js": js + "\n" + `postMessage(location.pathname); setTimeout(function() { throw new Error("deep") }, 0);`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var o = new Worker("/outer.js"); o.onmessage = function(e) { log.push(e.data) };`)
	waitLog(t, e, 2)
	if got := e.String("log.join(',')"); got != "outer got /inner.js,inner error Uncaught Error: deep" {
		t.Errorf("got %s", got)
	}
	if n := e.W.LiveWorkers(); n != 2 {
		t.Errorf("live %d", n)
	}
	e.Run(`o.terminate()`)
	if !waitWorkers(e, 0, 2*time.Second) {
		t.Errorf("nested worker survives its parent: %d", e.W.LiveWorkers())
	}
}

func TestWorkerGoroutineLeak(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `var t = setInterval(function(){}, 1000); fetch("/w.js"); onmessage = function(e) { postMessage(e.data); if (e.data % 2) close(); };`,
	})
	before := browserGoroutines()
	for round := 0; round < 4; round++ {
		e := workerEnv(t, s)
		e.Run(`var log = []; var ws = [];
for (var i = 0; i < 12; i++) { var w = new Worker("/w.js"); ws.push(w); w.onmessage = function(e) { log.push(e.data) }; w.postMessage(i); }`)
		waitLog(t, e, 12)
		e.Run(`for (var i = 0; i < 12; i += 4) ws[i].terminate();`)
		e.W.Close()
		if !waitWorkers(e, 0, 3*time.Second) {
			t.Fatalf("round %d: %d workers alive", round, e.W.LiveWorkers())
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	var leaked []string
	for time.Now().Before(deadline) {
		leaked = browserGoroutines()
		if len(leaked) <= len(before) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("leaked goroutines: before %d, after %d:\n%s", len(before), len(leaked), strings.Join(leaked, "\n\n"))
}

// browserGoroutines returns the stacks of goroutines running code of the
// browser's packages (HTTP keep-alive connections of the test server and
// the loaders are not counted), other than the calling test.
func browserGoroutines() []string {
	buf := make([]byte, 4<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "browser/") && !strings.Contains(g, "testing.tRunner") && !strings.Contains(g, "browserGoroutines") {
			out = append(out, g)
		}
	}
	return out
}

func TestWorkerErrorReachesWindow(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/throw.js": js + "\n" + `throw new RangeError("up")`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = [];
window.onerror = function(msg, file, line, col, err) { log.push("win:" + msg + ":" + file.replace(location.origin, "") + ":" + line + ":" + err); return true; };
var w = new Worker("/throw.js"); w.addEventListener("error", function(e) { log.push("worker:" + e.message) });`)
	if got := waitLog(t, e, 2); got != "worker:Uncaught RangeError: up,win:Uncaught RangeError: up:/throw.js:1:null" {
		t.Errorf("got %s", got)
	}
	if n := strings.Count(e.ConsoleText(), "RangeError: up"); n != 1 {
		t.Errorf("printed %d times: %s", n, e.ConsoleText())
	}
}

// Window-only setup that workers need too: WebIDL @@iterator on item()+length
// interfaces (an "idb" upgrade handler iterating db.objectStoreNames threw),
// geometry interfaces (no DOMMatrix strings, no DOMRectList), no
// SharedArrayBuffer without cross-origin isolation.
func TestWorkerIndexedIteratorsAndGeometry(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `
var out = [typeof DOMStringList.prototype[Symbol.iterator], DOMStringList.prototype[Symbol.iterator] === Array.prototype.values,
  typeof DOMRect, new DOMRect(1, 2, 3, 4).right, new DOMMatrix([1, 0, 0, 1, 5, 6]).f, typeof DOMRectList,
  typeof SharedArrayBuffer];
try { new DOMMatrix("scale(2)"); out.push("no-throw") } catch (e) { out.push(e.name) }
var rq = indexedDB.open("dsl", 1);
rq.onupgradeneeded = function() {
  var db = rq.result; db.createObjectStore("a"); db.createObjectStore("b");
  try { var n = []; for (var s of db.objectStoreNames) n.push(s); out.push(n.join("|")) } catch (e) { out.push("EXC " + e.name) }
};
rq.onsuccess = function() { postMessage(out.join(" ")) };
rq.onerror = function() { postMessage("error " + rq.error) };
`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var w = new Worker("/w.js"); w.onmessage = function(e) { log.push(e.data) };`)
	got := waitLog(t, e, 1)
	want := "function true function 4 6 undefined undefined TypeError a|b"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
