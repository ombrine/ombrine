package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/internal/coi"
	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// waitWasm is a module importing a shared memory e.m (1 page, max 1) and
// exporting w(addr, expected) = memory.atomic.wait32 with no timeout.
const waitWasm = `new Uint8Array([0,97,115,109,1,0,0,0, 1,7,1,96,2,127,127,1,127, 2,9,1,1,101,1,109,2,3,1,1,
 3,2,1,0, 7,5,1,1,119,0,0, 10,14,1,12,0,32,0,32,1,66,127,254,1,2,0,11])`

// sabWorkerJS runs the worker side of the shared memory tests.
const sabWorkerJS = `
onmessage = function(e) {
  var d = e.data;
  if (d.op == "wait") {
    var a = new Int32Array(d.sab);
    postMessage("waiting");
    postMessage("wait " + Atomics.wait(a, d.i, 0) + " " + typeof SharedArrayBuffer + " " + crossOriginIsolated);
  } else if (d.op == "waitForever") {
    postMessage("blocking");
    Atomics.wait(new Int32Array(d.sab), 0, 0);
    postMessage("woke");
  } else if (d.op == "notify") {
    var a = new Int32Array(d.sab);
    Atomics.store(a, d.i, 7);
    postMessage("notified " + Atomics.notify(a, d.i));
  } else if (d.op == "wasmwait") {
    var inst = new WebAssembly.Instance(d.mod, {e: {m: d.mem}});
    postMessage("waiting");
    postMessage("wasm " + inst.exports.w(0, 0));
  } else if (d.op == "grow") {
    var u = new Uint8Array(d.mem.buffer);
    u[5] = 99;
    d.mem.grow(1);
    postMessage("grown " + d.mem.buffer.byteLength + " " + (d.mem.buffer instanceof SharedArrayBuffer));
  }
};`

func sabServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(sabWorkerJS))
			return
		}
		w.Write([]byte("<body>"))
	}))
	t.Cleanup(s.Close)
	return s
}

func sabEnv(t *testing.T, s *httptest.Server, iso bool) *webapitest.Env {
	t.Helper()
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	o := webapi.Options{MaxWorkers: 4}
	if iso {
		o.CrossOriginIsolated, o.EmbedderPolicy = true, coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}
	}
	e := webapitest.New(t, "<body>", webapitest.Options{URL: s.URL + "/page", Loader: ld, Window: o})
	e.Run(`var log = []; function L(x) { log.push(String(x)) }`)
	return e
}

func sabLog(t *testing.T, e *webapitest.Env, cond string) string {
	t.Helper()
	// the page's timers (the setTimeout retries of poke) run on the
	// virtual clock: move it on while waiting, or a retry never comes
	deadline := time.Now().Add(30 * time.Second)
	for !e.WaitJS(10*time.Millisecond, cond) {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s: log=%s\nconsole=%s", cond, e.String("log.join('|')"), e.ConsoleText())
		}
		e.Advance(time.Millisecond)
	}
	return e.String("log.join('|')")
}

// Without isolation: no SharedArrayBuffer constructor, Atomics present,
// shared Wasm memories can be created (as in Chromium) but neither they
// nor their buffers can be serialized.
func TestSABNotIsolated(t *testing.T) {
	s := sabServer(t)
	e := sabEnv(t, s, false)
	e.Expect(`typeof SharedArrayBuffer + " " + typeof Atomics + " " + crossOriginIsolated`, "undefined object false")
	e.Run(`var mem = new WebAssembly.Memory({initial: 1, maximum: 2, shared: true})`)
	e.Expect(`Object.prototype.toString.call(mem.buffer) + " " + Object.isFrozen(mem.buffer) + " " + mem.buffer.growable`, "[object SharedArrayBuffer] true false")
	e.Expect(`try { structuredClone(mem.buffer); "cloned" } catch (x) { x.name + ": " + x.message }`,
		"DataCloneError: Failed to execute 'structuredClone' on 'Window': SharedArrayBuffer transfer requires self.crossOriginIsolated.")
	e.Expect(`try { structuredClone(mem); "cloned" } catch (x) { x.name }`, "DataCloneError")
	e.Expect(`try { new Worker("/w.js").postMessage(mem.buffer); "posted" } catch (x) { x.name }`, "DataCloneError")
	// Atomics on the shared buffer of a Wasm memory work everywhere
	e.Expect(`var a = new Int32Array(mem.buffer); Atomics.add(a, 1, 5); Atomics.load(a, 1)`, "5")
	e.Expect(`try { Atomics.wait(a, 0, 0, 0) } catch (x) { x.name + ": " + x.message }`, "TypeError: Atomics.wait cannot be called in this context")
}

// An isolated window gets SharedArrayBuffer; structuredClone shares the
// block; the main thread cannot block, in JS or in Wasm.
func TestSABIsolatedWindow(t *testing.T) {
	s := sabServer(t)
	e := sabEnv(t, s, true)
	e.Expect(`typeof SharedArrayBuffer + " " + crossOriginIsolated`, "function true")
	e.Run(`var sab = new SharedArrayBuffer(16); var c = structuredClone(sab); new Int32Array(c)[2] = 9`)
	e.Expect(`c !== sab && new Int32Array(sab)[2]`, "9")
	e.Expect(`try { Atomics.wait(new Int32Array(sab), 0, 0) } catch (x) { x.name }`, "TypeError")
	e.Expect(`var mem = new WebAssembly.Memory({initial: 1, maximum: 1, shared: true});
var inst = new WebAssembly.Instance(new WebAssembly.Module(`+waitWasm+`), {e: {m: mem}});
try { inst.exports.w(0, 0) } catch (x) { x.constructor.name + ": " + x.message }`, "RuntimeError: Atomics.wait cannot be called in this context")
	e.Expect(`try { history.replaceState(sab, ""); "stored" } catch (x) { x.name }`, "DataCloneError")
	e.Expect(`var g = new SharedArrayBuffer(4, {maxByteLength: 64}); var g2 = structuredClone(g); g2.grow(32); g.byteLength + " " + g.growable`, "32 true")
}

// A worker of an isolated page receives the SharedArrayBuffer (same
// block), blocks in Atomics.wait and is woken by the window's notify.
func TestSABWorkerWaitNotify(t *testing.T) {
	s := sabServer(t)
	e := sabEnv(t, s, true)
	e.Run(`var sab = new SharedArrayBuffer(16), a = new Int32Array(sab);
var w = new Worker("/w.js"); w.onerror = function(ev) { L("error " + ev.message) };
function poke() { if (Atomics.notify(a, 1, 1) == 0) setTimeout(poke, 2) }
w.onmessage = function(ev) { L(ev.data); if (ev.data == "waiting") poke() };
w.postMessage({op: "wait", sab: sab, i: 1})`)
	if got := sabLog(t, e, "log.length >= 2"); got != "waiting|wait ok function true" {
		t.Fatalf("log %q", got)
	}
	// the worker notifies a waitAsync of the window
	e.Run(`log = []; var r = Atomics.waitAsync(a, 2, 0); L(r.async); r.value.then(function(v) { L("async " + v + " " + a[2]) });
w.postMessage({op: "notify", sab: sab, i: 2})`)
	got := sabLog(t, e, "log.length >= 3")
	if !strings.Contains(got, "notified 1") || !strings.Contains(got, "async ok 7") {
		t.Fatalf("waitAsync: %q", got)
	}
}

// memory.atomic.wait32 in a worker is woken by Atomics.notify on the
// memory's buffer in the window; growth by the worker is seen by the
// window.
func TestSharedWasmMemoryWorker(t *testing.T) {
	s := sabServer(t)
	e := sabEnv(t, s, true)
	e.Run(`var mem = new WebAssembly.Memory({initial: 1, maximum: 1, shared: true}), a = new Int32Array(mem.buffer);
var mod = new WebAssembly.Module(` + waitWasm + `);
var w = new Worker("/w.js"); w.onerror = function(ev) { L("error " + ev.message) };
function poke() { if (Atomics.notify(a, 0, 1) == 0) setTimeout(poke, 2) }
w.onmessage = function(ev) { L(ev.data); if (ev.data == "waiting") poke() };
w.postMessage({op: "wasmwait", mod: mod, mem: mem})`)
	if got := sabLog(t, e, "log.length >= 2"); got != "waiting|wasm 0" {
		t.Fatalf("wasm wait: %q", got)
	}
	e.Run(`log = []; var gm = new WebAssembly.Memory({initial: 1, maximum: 3, shared: true}); var b0 = gm.buffer;
w.postMessage({op: "grow", mem: gm})`)
	if got := sabLog(t, e, "log.length >= 1"); got != "grown 131072 true" {
		t.Fatalf("grow: %q", got)
	}
	e.Expect(`b0.byteLength + " " + gm.buffer.byteLength + " " + (gm.buffer !== b0) + " " + new Uint8Array(gm.buffer)[5]`, "65536 131072 true 99")
}

// terminate() wakes a worker blocked in Atomics.wait without a timeout:
// its goroutine exits.
func TestSABWorkerTerminateDuringWait(t *testing.T) {
	s := sabServer(t)
	e := sabEnv(t, s, true)
	e.Run(`var sab = new SharedArrayBuffer(8);
var w = new Worker("/w.js"); w.onmessage = function(ev) { L(ev.data) };
w.postMessage({op: "waitForever", sab: sab})`)
	sabLog(t, e, "log.length >= 1")
	time.Sleep(20 * time.Millisecond) // let it block
	if n := e.W.LiveWorkers(); n != 1 {
		t.Fatalf("live workers before terminate: %d", n)
	}
	e.Run(`w.terminate()`)
	deadline := time.Now().Add(5 * time.Second)
	for e.W.LiveWorkers() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("worker blocked in Atomics.wait did not exit after terminate()")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := e.String("log.join('|')"); got != "blocking" {
		t.Errorf("log %q", got)
	}
}

// toResizableBuffer on a shared memory: a growable SharedArrayBuffer whose
// grow() grows the memory by whole pages; switching modes makes new
// objects and never detaches.
func TestSharedMemoryResizableBuffer(t *testing.T) {
	s := sabServer(t)
	e := sabEnv(t, s, true)
	e.Run(`var m = new WebAssembly.Memory({initial: 0, maximum: 4, shared: true}); var f = m.buffer, r = m.toResizableBuffer()`)
	e.Expect(`[f.growable, r.growable, r === m.buffer, r === m.toResizableBuffer(), r.maxByteLength, r instanceof SharedArrayBuffer].join()`, "false,true,true,true,262144,true")
	e.Expect(`r.grow(2 * 65536); [r.byteLength, m.grow(0), f.byteLength].join()`, "131072,2,0")
	e.Expect(`try { r.grow(3 * 65536 - 1); "no throw" } catch (x) { x.name }`, "RangeError")
	e.Expect(`var f2 = m.toFixedLengthBuffer(); [f2 !== r, f2.growable, f2.byteLength, r.byteLength, Object.isFrozen(f2)].join()`, "true,false,131072,131072,true")
	e.Expect(`m.grow(1); [r.byteLength, f2.byteLength, m.buffer.byteLength, m.buffer !== f2].join()`, "196608,131072,196608,true")
}
