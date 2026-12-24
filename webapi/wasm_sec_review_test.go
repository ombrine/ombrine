package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/coi"
	"browser/internal/csp"
	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// WASM-10: AudioWorkletGlobalScope must inherit CSP (blocking Wasm compile without
// 'wasm-unsafe-eval'), hide SharedArrayBuffer when not cross-origin isolated, and
// set [[CanBlock]] = false so memory.atomic.wait traps instead of deadlocking.
func TestSecWasmAudioWorkletCSPSABAndCanBlock(t *testing.T) {
	self := csp.SelfOf(&url.URL{Scheme: "https", Host: "example.test"})
	l := csp.NewList(csp.ParseHeader("script-src 'self' blob:", csp.Enforce, self)...)
	e := webapitest.New(t, "<!doctype html><html><body></body></html>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			return &cspListHost{Host: h, l: l}
		},
	})
	e.Run(waModule)
	e.Run(`var ctx = new OfflineAudioContext(1, 512, 12800);`)

	// Minimal valid Wasm module (magic + version) and a wait32 Wasm module.
	src := `
		const emptyWasm = new Uint8Array([0, 97, 115, 109, 1, 0, 0, 0]);
		const waitWasm = new Uint8Array([0,97,115,109,1,0,0,0, 1,7,1,96,2,127,127,1,127, 2,9,1,1,101,1,109,2,3,1,1,
			3,2,1,0, 7,5,1,1,119,0,0, 10,14,1,12,0,32,0,32,1,66,127,254,1,2,0,11]);
		let compileRes = "ok";
		try {
			new WebAssembly.Module(emptyWasm);
		} catch (err) {
			compileRes = err.name;
		}
		const sabType = typeof SharedArrayBuffer;
		let waitRes = "blocked";
		try {
			const mem = new WebAssembly.Memory({initial: 1, maximum: 1, shared: true});
			const res = Atomics.wait(new Int32Array(mem.buffer), 0, 0, 1);
			waitRes = "returned:" + res;
		} catch (err) {
			waitRes = err.name;
		}
		port.onmessage = () => port.postMessage({compileRes, sabType, waitRes});
	`
	e.Run(`window.src = ` + jsQuote(src))
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	got := waitAsync(t, e, `new Promise(r => { ctx.audioWorklet.port.onmessage = e => r(JSON.stringify(e.data)); ctx.audioWorklet.port.postMessage('go'); })`)
	if !strings.Contains(got, `"compileRes":"CompileError"`) {
		t.Errorf("WASM-10 confirmed (CSP bypass in AudioWorklet): got %s, want compileRes=CompileError", got)
	}
	if !strings.Contains(got, `"sabType":"undefined"`) {
		t.Errorf("WASM-10 confirmed (SAB exposed in non-COI AudioWorklet): got %s, want sabType=undefined", got)
	}
	if !strings.Contains(got, `"waitRes":"TypeError"`) {
		t.Errorf("WASM-10 confirmed ([[CanBlock]]=true in AudioWorklet): got %s, want waitRes=TypeError", got)
	}
}

// WASM-11: Deserializing a shared WebAssembly.Memory into a non-COI realm must fail
// (messageerror) even when both realms share the same site/origin.
func TestSecWasmSharedMemoryDeserializeCOIGate(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<body>"))
	}))
	defer s.Close()
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true

	// Sender: COI = true
	e1 := webapitest.New(t, "<body>", webapitest.Options{
		URL:    s.URL + "/a",
		Loader: ld,
		Window: webapi.Options{
			StorageNamespace:    "ns-coi-test",
			CrossOriginIsolated: true,
			EmbedderPolicy:      coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP},
		},
	})
	// Receiver: same site & namespace, but COI = false (e.g., iframe without cross-origin-isolated permission or another tab)
	e2 := webapitest.New(t, "<body>", webapitest.Options{
		URL:    s.URL + "/b",
		Loader: ld,
		Window: webapi.Options{
			StorageNamespace:    "ns-coi-test",
			CrossOriginIsolated: false,
		},
	})
	e2.Run(`
		window.__got = "";
		var bc2 = new BroadcastChannel("wasm-coi-leak");
		bc2.onmessage = function(ev) { window.__got = "msg:" + (ev.data instanceof WebAssembly.Memory); };
		bc2.onmessageerror = function() { window.__got = "messageerror"; };
	`)
	e1.Run(`
		var bc1 = new BroadcastChannel("wasm-coi-leak");
		var mem = new WebAssembly.Memory({initial: 1, maximum: 2, shared: true});
		bc1.postMessage(mem);
	`)
	if !e2.WaitJS(2*time.Second, `window.__got !== ""`) {
		t.Fatalf("receiver did not get message or messageerror")
	}
	if got := e2.String(`window.__got`); got != "messageerror" {
		t.Fatalf("WASM-11 confirmed: non-COI receiver deserialized shared WebAssembly.Memory via BroadcastChannel: got %q, want messageerror", got)
	}
}

// WASM-12: WebAssembly.compile(empty) in a tight loop must not spawn unbounded goroutines.
func TestSecWasmCompileLaterGoroutineBound(t *testing.T) {
	e := wasmEnv(t)
	runtime.GC()
	before := runtime.NumGoroutine()
	e.Run(`
		var rejected = 0;
		var empty = new Uint8Array(0);
		for (var i = 0; i < 500; i++) {
			WebAssembly.compile(empty).catch(function(err) {
				if (err instanceof RangeError) rejected++;
			});
		}
	`)
	peak := runtime.NumGoroutine()
	if !e.WaitJS(5*time.Second, `rejected > 0`) {
		t.Errorf("WASM-12 confirmed: 500 concurrent empty WebAssembly.compile() calls spawned without cap (goroutines before=%d peak=%d, rejected=0)", before, peak)
	}
}

// WASM-13: Per-realm MemoryLimit must cap wasm.Store, MemoryUsageEstimate must include
// Wasm memory, and Window.Close() must release the Store.
func TestSecWasmStoreMemoryLimitAndAccounting(t *testing.T) {
	e := webapitest.New(t, "<body>", webapitest.Options{
		Window: webapi.Options{MemoryLimit: 16 << 20}, // 16 MiB
	})
	// 512 pages = 32 MiB > 16 MiB MemoryLimit -> must throw RangeError
	e.Expect(`try { new WebAssembly.Memory({initial: 512}); "ok" } catch (e) { e.name }`, "RangeError")

	// Allocate 4 MiB (64 pages) and check Window.MemoryUsageEstimate() reflects it.
	base := e.W.MemoryUsageEstimate()
	e.Run(`window.__m = new WebAssembly.Memory({initial: 64});`)
	after := e.W.MemoryUsageEstimate()
	if after-base < 3<<20 {
		t.Errorf("WASM-13 confirmed: MemoryUsageEstimate did not account 4 MiB Wasm memory (before=%d after=%d delta=%d)", base, after, after-base)
	}
}

// WASM-16: SharedArrayBuffer-backed TypedArrays/DataViews must be rejected as BufferSource
// by WebAssembly.validate/Module/compile/instantiate.
func TestSecWasmRejectsSharedBufferSource(t *testing.T) {
	e := wasmEnv(t)
	e.Run(`
		var sm = new WebAssembly.Memory({initial: 1, maximum: 1, shared: true});
		var view = new Uint8Array(sm.buffer, 0, 8);
		view.set([0, 97, 115, 109, 1, 0, 0, 0]);
	`)
	check(t, e,
		`try { WebAssembly.validate(view); "ok" } catch (err) { err.name }`, "TypeError",
		`try { new WebAssembly.Module(view); "ok" } catch (err) { err.name }`, "TypeError",
	)
	if got := waitAsync(t, e, `WebAssembly.compile(view).then(() => "ok")`); !strings.HasPrefix(got, "throw TypeError") {
		t.Errorf("WASM-16 confirmed: WebAssembly.compile accepted SharedArrayBuffer view: %s", got)
	}
	if got := waitAsync(t, e, `WebAssembly.instantiate(view).then(() => "ok")`); !strings.HasPrefix(got, "throw TypeError") {
		t.Errorf("WASM-16 confirmed: WebAssembly.instantiate accepted SharedArrayBuffer view: %s", got)
	}
}

// WASM-22: Concurrent SharedArrayBuffer.grow(target) on a shared resizable WebAssembly.Memory
// must be atomic (GrowTo), not overshoot via read-modify-write Grow(target - cur).
func TestSecWasmSharedMemoryResizeAtomic(t *testing.T) {
	workerJS := `
		onmessage = function(e) {
			var sab = e.data.mem.toResizableBuffer();
			var ctrl = new Int32Array(e.data.ctrl);
			Atomics.store(ctrl, 0, 1);
			// Spin until main signals start
			while (Atomics.load(ctrl, 1) === 0) {}
			try {
				sab.grow(e.data.target);
				postMessage("ok:" + sab.byteLength);
			} catch (err) {
				postMessage("err:" + err.name);
			}
		};
	`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(workerJS))
			return
		}
		w.Write([]byte("<body>"))
	}))
	defer s.Close()

	e := sabEnv(t, s, true)
	// Run 20 rounds of concurrent sab.grow(2*65536) from initial=1, max=4
	e.Run(`
		var overshoots = 0;
		var doneRounds = 0;
		var w = new Worker("` + s.URL + `/w.js");
		function runRound(n) {
			if (n >= 20) { doneRounds = n; w.terminate(); return; }
			var mem = new WebAssembly.Memory({initial: 1, maximum: 4, shared: true});
			var sab = mem.toResizableBuffer();
			var ctrl = new SharedArrayBuffer(16);
			var ci = new Int32Array(ctrl);
			w.onmessage = function() {
				if (mem.buffer.byteLength > 2 * 65536) overshoots++;
				runRound(n + 1);
			};
			w.postMessage({mem: mem, ctrl: ctrl, target: 2 * 65536});
			while (Atomics.load(ci, 0) === 0) {}
			Atomics.store(ci, 1, 1);
			sab.grow(2 * 65536);
		}
		runRound(0);
	`)
	if !e.WaitJS(10*time.Second, `doneRounds === 20`) {
		t.Fatalf("timeout waiting for concurrent grow rounds")
	}
	if got := e.String(`overshoots`); got != "0" {
		t.Fatalf("WASM-22 confirmed: concurrent shared Memory.toResizableBuffer().grow(2 pages) overshot to >2 pages in %s/20 rounds", got)
	}
}
