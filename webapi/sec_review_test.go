package webapi_test

import (
	"image"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/dom"
	"browser/internal/coi"
	"browser/netload"
	"browser/profile/cachestore"
	"browser/profile/idb"
	"browser/webapi"
	"browser/webapi/webapitest"
	"browser/webauthn"
)

// W-05: DOMParser.parseFromString must read the immutable internal slot
// of TrustedHTML, never an attacker-overridden toString() method.
func TestSecDOMParserTrustedHTMLToStringBypass(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; trusted-types 'none'", "", "")
	got := e.String(`(function(){
		var h = trustedTypes.emptyHTML;
		Object.defineProperty(h, "toString", { value: function(){ return "<img id=pwn src=x onerror=1>"; } });
		var doc = new DOMParser().parseFromString(h, "text/html");
		return doc.getElementById("pwn") ? "BYPASSED" : "safe";
	})()`)
	if got != "safe" {
		t.Errorf("DOMParser.parseFromString used overridden TrustedHTML.toString: got %q", got)
	}
}

// W-06: setAttributeNS with non-empty namespace and empty prefix must not
// activate HTML script src or bypass Trusted Types in domhooks.
func TestSecSetAttributeNSBypass(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/javascript")
		w.Write([]byte(`window.__ran = true;`))
	}))
	defer srv.Close()

	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	e := cspEnv(t, srv.URL+"/", "require-trusted-types-for 'script'; trusted-types 'none'", "", "")
	e.Host.Ld = ld
	e.Run(`window.__ran = false;
		var s = document.createElement("script");
		s.setAttributeNS("http://evil.ns", "src", ` + jsQuote(srv.URL+"/x.js") + `);
		document.body.appendChild(s);`)
	time.Sleep(100 * time.Millisecond)
	e.RunTasks()
	if hits.Load() > 0 || e.String(`String(window.__ran)`) == "true" {
		t.Errorf("namespaced src attribute triggered script load/execution (hits=%d, ran=%s)", hits.Load(), e.String(`String(window.__ran)`))
	}
}

// W-07a: HTMLObjectElement.codeBase reflected setter must enforce
// Trusted Types (TrustedScriptURL).
func TestSecObjectCodeBaseTrustedTypes(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; trusted-types 'none'", "", "")
	got := e.String(`(function(){
		var o = document.createElement("object");
		try { o.codeBase = "https://evil.test/x"; return "BYPASSED:" + o.getAttribute("codebase"); }
		catch (e) { return e.name; }
	})()`)
	if got != "TypeError" {
		t.Errorf("HTMLObjectElement.codeBase bypassed Trusted Types: got %q", got)
	}
}

// W-07b: Touch event handler attributes (ontouchstart, etc.) on touch
// devices must enforce Trusted Types.
func TestSecTouchHandlerTrustedTypes(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; trusted-types 'none'", "", "")
	got := e.String(`(function(){
		var d = document.createElement("div");
		try { d.setAttribute("ontouchstart", "window.__pwn = 1"); return "BYPASSED:" + d.getAttribute("ontouchstart"); }
		catch (e) { return e.name; }
	})()`)
	if got != "TypeError" {
		t.Errorf("ontouchstart bypassed Trusted Types: got %q", got)
	}
}

// W-08: Event handler content attribute compilation must not allow
// breaking out of the wrapper function to execute JS at compile time.
func TestSecEventHandlerCompileInjection(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><div id="d" onclick="};})(), (window.__injected = true), (function(){return function(){"></div></body>`, webapitest.Options{URL: "https://example.test/"})
	e.Run(`window.__injected = false; var fn = document.getElementById("d").onclick;`)
	if e.String(`String(window.__injected)`) != "false" {
		t.Errorf("reading el.onclick executed injected JS at compile time!")
	}
	if e.String(`String(fn === null)`) != "true" {
		t.Errorf("malformed onclick should compile to null, got %s", e.String(`typeof fn`))
	}
}

// W-09: Web Locks must be partitioned by storagePartition (top-level
// site + cross-site-ancestor bit), not shared across top-level sites.
func TestSecWebLocksPartitioned(t *testing.T) {
	topA := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://site-a.test/"})
	topB := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://site-b.test/"})
	childA := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://embed.test/"})
	childB := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://embed.test/"})
	childA.W.SetFrameParent(topA.W, nil)
	childB.W.SetFrameParent(topB.W, nil)

	childA.Run(`var heldA = false, relA;
		navigator.locks.request("shared-secret-lock", () => { heldA = true; return new Promise(r => relA = r); });`)
	childA.RunTasks()
	if childA.String(`String(heldA)`) != "true" {
		t.Fatal("childA did not acquire lock")
	}

	childB.Run(`var gotB = ""; navigator.locks.request("shared-secret-lock", {ifAvailable: true}, l => { gotB = l ? "GRANTED" : "BLOCKED"; });`)
	childB.RunTasks()
	if got := childB.String(`gotB`); got != "GRANTED" {
		t.Errorf("cross-site frame lock leaked across top-level sites: childB saw %q, want GRANTED", got)
	}
	childA.Run(`if (relA) relA();`)
	childA.RunTasks()
}

// W-10: SharedArrayBuffer must not be deserializable by a non-isolated
// tab, by another isolated browsing context group (clusterID), by a
// same-site different-origin isolated frame, or by a Service Worker.
func TestSecSABNoLeakToNonIsolatedTab(t *testing.T) {
	t.Run("non-isolated-tab", func(t *testing.T) {
		iso := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
			URL:    "https://sab-iso.test/iso",
			Window: webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}},
		})
		plain := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
			URL:    "https://sab-iso.test/plain",
			Window: webapi.Options{CrossOriginIsolated: false},
		})
		plain.Run(`var got = "";
			var bc = new BroadcastChannel("sab-leak-plain");
			bc.onmessage = e => { got = "MSG:" + (e.data && e.data.byteLength); };
			bc.onmessageerror = () => { got = "MSGERROR"; };`)
		iso.Run(`var bc = new BroadcastChannel("sab-leak-plain"); bc.postMessage(new SharedArrayBuffer(16));`)
		plain.RunTasks()
		if got := plain.String(`got`); got != "MSGERROR" {
			t.Errorf("non-isolated tab received SharedArrayBuffer via BroadcastChannel: got %q, want MSGERROR", got)
		}
	})

	t.Run("separate-isolated-tabs-clusterID", func(t *testing.T) {
		tab1 := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
			URL:    "https://sab-cluster.test/tab1",
			Window: webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}},
		})
		tab2 := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
			URL:    "https://sab-cluster.test/tab2",
			Window: webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}},
		})
		tab2.Run(`var got = "";
			var bc = new BroadcastChannel("sab-cluster-chan");
			bc.onmessage = e => { got = "MSG:" + (e.data && e.data.byteLength); };
			bc.onmessageerror = () => { got = "MSGERROR"; };`)
		tab1.Run(`var bc = new BroadcastChannel("sab-cluster-chan"); bc.postMessage(new SharedArrayBuffer(16));`)
		tab2.RunTasks()
		if got := tab2.String(`got`); got != "MSGERROR" {
			t.Errorf("separate isolated tab received SharedArrayBuffer across browsing context groups: got %q, want MSGERROR", got)
		}
	})

	t.Run("same-site-different-origin-isolated-frame", func(t *testing.T) {
		child := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
			URL:    "https://b.sabsite.test/",
			Window: webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}},
		})
		fh := &frameTestHost{child: child}
		parent := webapitest.New(t, `<!doctype html><body><iframe></iframe></body>`, webapitest.Options{
			URL:      "https://a.sabsite.test/",
			Window:   webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}},
			WrapHost: func(h *webapitest.Host) webapi.Host { fh.Host = h; return fh },
		})
		el, _ := parent.Host.Doc.QuerySelector("iframe")
		child.W.SetFrameParent(parent.W, el)
		child.Run(`var got = "";
			window.onmessage = e => { got = "MSG:" + (e.data && e.data.byteLength); };
			window.onmessageerror = () => { got = "MSGERROR"; };`)
		parent.Run(`frames[0].postMessage(new SharedArrayBuffer(16), "*");`)
		child.RunTasks()
		if got := child.String(`got`); got != "MSGERROR" {
			t.Errorf("same-site different-origin isolated frame received SharedArrayBuffer: got %q, want MSGERROR", got)
		}
	})

	t.Run("service-worker-rejected", func(t *testing.T) {
		s := newSWSite(t, `
			self.__port = null;
			self.oninstall = () => self.skipWaiting();
			self.onactivate = e => e.waitUntil(self.clients.claim());
			self.onmessage = e => {
				if (e.data === "watch") { self.__port = e.ports[0]; e.ports[0].postMessage("WATCHING"); return; }
				if (self.__port) self.__port.postMessage("MSG:" + (e.data && e.data.byteLength));
			};
			self.onmessageerror = () => { if (self.__port) self.__port.postMessage("MSGERROR"); };
		`)
		u, _ := url.Parse(s.srv.URL + "/")
		cli := s.reg.NewClient(webapi.SWClientInit{Key: s.key, URL: u, Secure: true})
		iso := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
			URL: u.String(), Loader: s.ld,
			Window: webapi.Options{
				ServiceWorkers:      s.reg,
				ServiceWorkerClient: cli,
				CrossOriginIsolated: true,
				EmbedderPolicy:      coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP},
			},
		})
		swRun(t, iso, swActivate+`
			const r = await navigator.serviceWorker.register("/sw.js");
			const sw = r.installing || r.waiting || r.active;
			await waitActive(sw);
			const mc = new MessageChannel();
			const ready = new Promise(res => {
				mc.port1.onmessage = ev => {
					if (ev.data === "WATCHING") res();
					else log.push(String(ev.data));
				};
			});
			sw.postMessage("watch", [mc.port2]);
			await ready;
			const got = new Promise(res => {
				mc.port1.onmessage = ev => res(String(ev.data));
			});
			sw.postMessage(new SharedArrayBuffer(16));
			log.push(await got);
		`, "MSGERROR")
	})

	t.Run("dedicated-worker-same-cluster-allowed", func(t *testing.T) {
		iso := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
			URL:    "https://sab-wk.test/",
			Window: webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}},
		})
		iso.Run(`var done = false, res = "";
			var b = new Blob(["onmessage = e => postMessage(e.data.byteLength);"], {type: "text/javascript"});
			var w = new Worker(URL.createObjectURL(b));
			w.onmessage = e => { res = "LEN:" + e.data; done = true; };
			w.onmessageerror = () => { res = "ERR"; done = true; };
			w.postMessage(new SharedArrayBuffer(32));`)
		if !iso.WaitJS(5*time.Second, `done === true`) {
			t.Fatal("isolated worker SAB test timed out")
		}
		if got := iso.String(`res`); got != "LEN:32" {
			t.Errorf("isolated window -> dedicated worker SAB failed: got %q, want LEN:32", got)
		}
	})
}

// W-11: AudioWorkletGlobalScope must not expose SharedArrayBuffer on
// non-isolated pages, must enforce CSP (eval/Trusted Types) and
// redirect CSP checks.
func TestSecAudioWorkletIsolationAndCSP(t *testing.T) {
	// 1. Non-isolated page must NOT see SharedArrayBuffer inside AudioWorklet.
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
		URL:    "https://example.test/",
		Window: webapi.Options{CrossOriginIsolated: false},
	})
	e.Run(waModule)
	e.Run(`var ctx = new OfflineAudioContext(1, 128, 12800);`)
	src := `port.onmessage = () => port.postMessage(typeof SharedArrayBuffer);`
	e.Run(`window.src = ` + jsQuote(src))
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	got := waitAsync(t, e, `new Promise(r => { ctx.audioWorklet.port.onmessage = e => r(String(e.data)); ctx.audioWorklet.port.postMessage(1); })`)
	if got != "undefined" {
		t.Errorf("AudioWorklet on non-isolated page exposed SharedArrayBuffer: typeof=%q", got)
	}

	// 2. Trusted Types enforced on AudioWorklet.addModule
	eTT := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; trusted-types 'none'", "", "")
	eTT.Run(`var ctx = new OfflineAudioContext(1, 128, 12800);`)
	gotTT := waitAsync(t, eTT, `ctx.audioWorklet.addModule("https://example.test/m.js").then(() => "BYPASSED")`)
	if !strings.HasPrefix(gotTT, "throw TypeError:") {
		t.Errorf("AudioWorklet.addModule bypassed Trusted Types: got %q", gotTT)
	}

	// 3. CSP eval blocked inside AudioWorklet
	eCSP := cspEnv(t, "https://example.test/", "script-src 'self' blob:", "", "")
	eCSP.Run(waModule)
	eCSP.Run(`var ctx = new OfflineAudioContext(1, 128, 12800);`)
	evalSrc := `port.onmessage = () => { try { eval("1+1"); port.postMessage("BYPASSED"); } catch (e) { port.postMessage(e.name); } };`
	eCSP.Run(`window.evalSrc = ` + jsQuote(evalSrc))
	if got := waitAsync(t, eCSP, `ctx.audioWorklet.addModule(mod(evalSrc)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule CSP: %s", got)
	}
	gotEval := waitAsync(t, eCSP, `new Promise(r => { ctx.audioWorklet.port.onmessage = e => r(String(e.data)); ctx.audioWorklet.port.postMessage(1); })`)
	if gotEval != "EvalError" {
		t.Errorf("eval() inside AudioWorklet bypassed CSP: got %q, want EvalError", gotEval)
	}

	// 4. CSP redirect check on AudioWorklet.addModule
	var evilHits atomic.Int32
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/javascript")
		w.Write([]byte(`port.postMessage("EVIL");`))
	}))
	defer evilSrv.Close()
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilSrv.URL+"/evil.js", http.StatusFound)
	}))
	defer appSrv.Close()
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	eRedir := cspEnv(t, appSrv.URL+"/", "script-src 'self'", "", "")
	eRedir.Host.Ld = ld
	eRedir.Run(`var ctx = new OfflineAudioContext(1, 128, 12800);`)
	gotRedir := waitAsync(t, eRedir, `ctx.audioWorklet.addModule("/redir.js").then(() => "BYPASSED")`)
	if !strings.HasPrefix(gotRedir, "throw AbortError:") || evilHits.Load() > 0 {
		t.Errorf("AudioWorklet.addModule redirect bypassed CSP: got=%q evilHits=%d", gotRedir, evilHits.Load())
	}
}

// W-12a: ServiceWorkerContainer.register must enforce Trusted Types and
// CSP worker-src.
func TestSecServiceWorkerRegisterCSPAndTT(t *testing.T) {
	s := newSWSite(t, `self.oninstall = () => {};`)
	u, _ := url.Parse(s.srv.URL + "/")

	// Trusted Types
	cli1 := s.reg.NewClient(webapi.SWClientInit{Key: s.key, URL: u, Secure: true})
	e1 := cspEnv(t, u.String(), "require-trusted-types-for 'script'; trusted-types 'none'", "", "",
		webapi.Options{ServiceWorkers: s.reg, ServiceWorkerClient: cli1})
	e1.Host.Ld = s.ld
	gotTT := waitAsync(t, e1, `navigator.serviceWorker.register("/sw.js").then(() => "BYPASSED")`)
	if !strings.HasPrefix(gotTT, "throw TypeError:") {
		t.Errorf("serviceWorker.register bypassed Trusted Types: got %q", gotTT)
	}

	// CSP worker-src 'none'
	cli2 := s.reg.NewClient(webapi.SWClientInit{Key: s.key, URL: u, Secure: true})
	e2 := cspEnv(t, u.String(), "worker-src 'none'", "", "",
		webapi.Options{ServiceWorkers: s.reg, ServiceWorkerClient: cli2})
	e2.Host.Ld = s.ld
	gotCSP := waitAsync(t, e2, `navigator.serviceWorker.register("/sw.js").then(() => "BYPASSED")`)
	if !strings.HasPrefix(gotCSP, "throw SecurityError:") {
		t.Errorf("serviceWorker.register bypassed CSP worker-src 'none': got %q", gotCSP)
	}
}

// W-01: Cross-class prototype forgery on WebCodecs codecs must throw
// TypeError("Illegal invocation"), never panic on the worker goroutine.
func TestSecWebCodecsCrossClassBrand(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	got := e.String(`(function(){
		var enc = new AudioEncoder({ output: function(){}, error: function(){} });
		Object.setPrototypeOf(enc, VideoDecoder.prototype);
		try {
			VideoDecoder.prototype.configure.call(enc, { codec: "vp8" });
			return "BYPASSED";
		} catch (err) {
			return err.name + ":" + err.message;
		}
	})()`)
	if got != "TypeError:Illegal invocation" {
		t.Errorf("cross-class WebCodecs configure: got %q, want TypeError:Illegal invocation", got)
	}
}

// W-12c: WindowClient.navigate must reject javascript:/data:/file: URLs.
func TestSecSWWindowClientNavigateScheme(t *testing.T) {
	s := newSWSite(t, `
		self.oninstall = e => e.waitUntil(self.skipWaiting());
		self.onactivate = e => e.waitUntil(self.clients.claim());
		self.onmessage = async e => {
			const cs = await self.clients.matchAll({type: "window", includeUncontrolled: true});
			if (!cs.length) { e.ports[0].postMessage("NOCLIENT"); return; }
			const out = [];
			for (const u of ["javascript:alert(1)", "data:text/html,hi", "file:///etc/passwd"]) {
				try { await cs[0].navigate(u); out.push("OK:" + u); }
				catch (err) { out.push(err.name); }
			}
			e.ports[0].postMessage(out.join(","));
		};
	`)
	e := s.page(t, "/")
	e.Run(`var done = false, navRes = "";
	(async () => {
		const reg = await navigator.serviceWorker.register("/sw.js");
		await navigator.serviceWorker.ready;
		const sw = reg.active || reg.waiting || reg.installing || navigator.serviceWorker.controller;
		const mc = new MessageChannel();
		mc.port1.onmessage = ev => { navRes = String(ev.data); done = true; };
		sw.postMessage("go", [mc.port2]);
	})().catch(err => { navRes = "ERR:" + err; done = true; });`)
	if !e.WaitJS(5*time.Second, `done === true`) {
		t.Fatalf("SW navigate test timed out")
	}
	if got := e.String(`navRes`); got != "TypeError,TypeError,TypeError" {
		t.Errorf("WindowClient.navigate allowed non-HTTP(S) schemes: got %q", got)
	}
}

// W-13: Cache.keys() + Cache.add() must not send cross-origin no-cors
// requests carrying non-safelisted custom headers without CORS preflight.
func TestSecCacheAddNoCORSCustomHeaderBypass(t *testing.T) {
	var sawCustom atomic.Bool
	var sawOptions atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			sawOptions.Store(true)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Secret-Header") != "" {
			sawCustom.Store(true)
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL:    "https://attacker.test/",
		Loader: ld,
	})
	e.Run(`var done = false, res = "";
	(async () => {
		const c = await caches.open("v1");
		const req = new Request(` + jsQuote(srv.URL+"/target") + `, { headers: { "X-Secret-Header": "boom" } });
		await c.put(req, new Response("cached"));
		const [stored] = await c.keys();
		try { await c.add(stored); res = "ADDED"; } catch (e) { res = "ERR:" + e.name; }
	})().finally(() => done = true);`)
	waitDone(t, e)
	if sawCustom.Load() && !sawOptions.Load() {
		t.Errorf("Cache.add(storedReq) sent cross-origin X-Secret-Header WITHOUT CORS preflight! (res=%s)", e.String(`res`))
	}
}

// W-16: PerformanceResourceTiming must not expose deliveryType="cache"
// for cross-origin responses without Timing-Allow-Origin.
func TestSecResourceTimingDeliveryTypeTAOGate(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://attacker.test/"})
	now := e.Host.Now()
	e.W.AddResourceTiming(webapi.ResourceTiming{
		Name:          "https://victim.test/secret.png",
		URLList:       []string{"https://victim.test/secret.png"},
		InitiatorType: "img",
		DeliveryType:  "cache",
		StartTime:     now,
		FetchStart:    now.Add(1 * time.Millisecond),
		ResponseEnd:   now.Add(2 * time.Millisecond),
	})
	got := e.String(`performance.getEntriesByType("resource")[0].deliveryType`)
	if got != "" {
		t.Errorf("cross-origin non-TAO resource timing leaked deliveryType=%q, want empty string", got)
	}
}

// W-17: IndexedDB svToKey must bound shared-reference DAG expansion and
// toKeyRec must bound total cloned key bytes.
func TestSecIDBKeyDAGAndByteBound(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://idb-dag.test/"})
	// 1. toKeyRec byte bound via indexedDB.cmp on 200 refs to a 1 MiB Uint8Array (200 MiB total)
	got := e.String(`(function(){
		var big = new Uint8Array(1024 * 1024);
		var arr = [];
		for (var i = 0; i < 200; i++) arr.push(big);
		try { indexedDB.cmp(arr, arr); return "ALLOWED"; }
		catch (e) { return e.name; }
	})()`)
	if got != "DataError" {
		t.Errorf("toKeyRec allowed 200 MiB key array without DataError: got %q", got)
	}

	// 2. svToKey DAG blowup: 40-level [a, a] DAG = 2^40 nodes if unbounded
	e.Run(`var done = false, res = "";
	var req = indexedDB.open("dagdb", 1);
	req.onupgradeneeded = () => {
		req.result.createObjectStore("s", { keyPath: "k" });
	};
	req.onsuccess = () => {
		var db = req.result;
		var tx = db.transaction("s", "readwrite");
		var a = [1];
		for (var i = 0; i < 40; i++) a = [a, a];
		try {
			tx.objectStore("s").put({ k: a });
			res = "PUT_OK";
		} catch (e) {
			res = "ERR:" + e.name;
		}
		done = true;
	};
	req.onerror = () => { res = "OPEN_ERR"; done = true; };`)
	if !e.WaitJS(3*time.Second, `done === true`) {
		t.Fatalf("IDB DAG key put hung!")
	}
	if got := e.String(`res`); got != "ERR:DataError" {
		t.Errorf("IDB DAG put expected ERR:DataError, got %q", got)
	}
}

// W-20a: Cross-origin WindowProxy must refuse Object.defineProperty,
// Object.preventExtensions, and Object.freeze with SecurityError.
func TestSecCrossOriginWindowProxyDefineFreeze(t *testing.T) {
	child := webapitest.New(t, `<body></body>`, webapitest.Options{URL: "https://other.test/"})
	fh := &frameTestHost{child: child}
	parent := webapitest.New(t, `<body><iframe></iframe></body>`, webapitest.Options{
		URL:      "https://parent.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { fh.Host = h; return fh },
	})
	el, _ := parent.Host.Doc.QuerySelector("iframe")
	child.W.SetFrameParent(parent.W, el)

	got := parent.String(`(function(){
		var w = frames[0], out = [];
		try { Object.defineProperty(w, "x", { value: 1 }); out.push("def:OK"); } catch (e) { out.push("def:" + e.name); }
		try { Object.preventExtensions(w); out.push("pe:OK"); } catch (e) { out.push("pe:" + e.name); }
		try { Object.freeze(w); out.push("frz:OK"); } catch (e) { out.push("frz:" + e.name); }
		return out.join(",");
	})()`)
	if got != "def:SecurityError,pe:SecurityError,frz:SecurityError" {
		t.Errorf("cross-origin WindowProxy define/freeze: got %q", got)
	}
}

// W-20b: file: documents (opaque origin) must not be allowed to rewrite
// their URL path via history.pushState / replaceState.
func TestSecFilePushStateRejected(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "file:///tmp/a.html"})
	got := e.String(`(function(){
		try { history.pushState(null, "", "file:///etc/passwd"); return "BYPASSED:" + location.href; }
		catch (e) { return e.name; }
	})()`)
	if got != "SecurityError" {
		t.Errorf("file: history.pushState to another path allowed: got %q", got)
	}
}

// W-18b: BroadcastChannel partition key must not collide on NUL bytes
// in the channel name (A vs A->B->A cross-site-ancestor bypass).
func TestSecBroadcastChannelNULKeyCollision(t *testing.T) {
	topA := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://site-a.test/"})
	midB := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://site-b.test/"})
	innerA := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://site-a.test/frame"})
	midB.W.SetFrameParent(topA.W, nil)
	innerA.W.SetFrameParent(midB.W, nil)

	innerA.Run(`var got = ""; var bc = new BroadcastChannel("foo"); bc.onmessage = e => { got = String(e.data); };`)
	topA.Run(`var bc = new BroadcastChannel("cross-site-ancestor\x00foo"); bc.postMessage("LEAKED");`)
	innerA.RunTasks()
	if got := innerA.String(`got`); got != "" {
		t.Errorf("BroadcastChannel NUL-byte key collision bypassed cross-site-ancestor partition: got %q", got)
	}
}

// W-15: siteForCookies and sendBeacon must honor crossSiteAncestor.
func TestSecSendBeaconCrossSiteAncestor(t *testing.T) {
	var sawStrict atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "s=strict") {
			sawStrict.Store(true)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	jar := netload.NewCookieJar()
	ld.Jar = jar
	u, _ := url.Parse(srv.URL + "/")
	jar.SetCookiesFromResponse(u, []*http.Cookie{
		{Name: "s", Value: "strict", Path: "/", SameSite: http.SameSiteStrictMode},
	}, netload.CookieContext{SiteForCookies: u, TopLevelNav: true})

	// A -> B -> A frame chain
	topA := webapitest.New(t, `<body></body>`, webapitest.Options{URL: srv.URL + "/top", Loader: ld})
	midB := webapitest.New(t, `<body></body>`, webapitest.Options{URL: "https://cross.test/", Loader: ld})
	innerA := webapitest.New(t, `<body></body>`, webapitest.Options{URL: srv.URL + "/inner", Loader: ld})
	midB.W.SetFrameParent(topA.W, nil)
	innerA.W.SetFrameParent(midB.W, nil)

	innerA.Run(`navigator.sendBeacon(` + jsQuote(srv.URL+"/beacon") + `, "hi");`)
	time.Sleep(150 * time.Millisecond)
	if sawStrict.Load() {
		t.Errorf("sendBeacon from A->B->A cross-site ancestor frame sent SameSite=Strict cookie!")
	}
}

// W-18c: cloneHelperSrc Map/Set cloning must not execute attacker
// %MapIteratorPrototype%.next overrides or fail on Object.prototype.get.
func TestSecStructuredCloneMapIteratorAndProtoPollution(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	got := e.String(`(function(){
		var ran = 0;
		var m = new Map([["a", 1]]);
		var iterProto = Object.getPrototypeOf(m.entries());
		var origNext = iterProto.next;
		iterProto.next = function() { ran++; return { done: true }; };
		var c = structuredClone(m);
		iterProto.next = origNext;
		return ran + ":" + c.get("a");
	})()`)
	if got != "0:1" {
		t.Errorf("structuredClone(Map) invoked hijacked MapIterator.next: got %q, want 0:1", got)
	}

	gotErr := e.String(`(function(){
		Object.prototype.get = function(){};
		try {
			var c = structuredClone(new TypeError("boom"));
			return c.name + ":" + c.message;
		} catch (e) {
			return "ERR:" + e.name;
		} finally {
			delete Object.prototype.get;
		}
	})()`)
	if gotErr != "TypeError:boom" {
		t.Errorf("structuredClone(Error) broken by Object.prototype.get: got %q", gotErr)
	}
}

// W-24a: Web Crypto HMAC/KDF importKey must reject oversized raw key data.
func TestSecSubtleKDFKeySizeCap(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	got := waitAsync(t, e, `crypto.subtle.importKey("raw", new Uint8Array(2 * 1024 * 1024), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]).then(() => "ALLOWED")`)
	if !strings.HasPrefix(got, "throw DataError:") {
		t.Errorf("oversized 2 MiB HMAC importKey not rejected with DataError: got %q", got)
	}
	got2 := waitAsync(t, e, `crypto.subtle.importKey("raw", new Uint8Array(2 * 1024 * 1024), "PBKDF2", false, ["deriveBits"]).then(() => "ALLOWED")`)
	if !strings.HasPrefix(got2, "throw DataError:") {
		t.Errorf("oversized 2 MiB PBKDF2 importKey not rejected with DataError: got %q", got2)
	}
}

// Review finding 1: standalone URLSearchParams.set() must preserve existing
// parameters on overflow, and constructor must enforce whatwgurl.MaxInput.
func TestSecURLSearchParamsStandaloneSetAndCtorCap(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	got := e.String(`(function(){
		const sp = new URLSearchParams("a=1&b=2");
		let errName = "";
		try { sp.set("c", "x".repeat(9 * 1024 * 1024)); } catch (e) { errName = e.name; }
		return errName + "|" + sp.toString();
	})()`)
	if got != "RangeError|a=1&b=2" {
		t.Errorf("standalone URLSearchParams.set overflow: got %q, want RangeError|a=1&b=2", got)
	}

	gotCtor := e.String(`(function(){
		const big = "x".repeat(9 * 1024 * 1024);
		let r1 = "OK", r2 = "OK";
		try { new URLSearchParams([["a", big]]); } catch (e) { r1 = e.name; }
		try { new URLSearchParams("a=" + big); } catch (e) { r2 = e.name; }
		return r1 + "," + r2;
	})()`)
	if gotCtor != "RangeError,RangeError" {
		t.Errorf("URLSearchParams constructor allowed oversized input: got %q, want RangeError,RangeError", gotCtor)
	}
}

// Review finding 2: Headers.prototype.set() must subtract replaced bytes so
// replacing or shrinking a large header succeeds.
func TestSecHeadersSetReplaceAndShrinkAtCap(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	got := e.String(`(function(){
		const h = new Headers();
		h.set("X-Data", "a".repeat(400 * 1024));
		h.set("X-Data", "b".repeat(200 * 1024));
		const len1 = h.get("X-Data").length;
		h.set("X-Data", "c".repeat(512 * 1024 - 6));
		h.set("X-Data", "");
		const afterShrink = h.get("X-Data");
		h.set("X-A", "x".repeat(300 * 1024));
		h.set("X-B", "y".repeat(100 * 1024));
		let over = "OK";
		try { h.set("X-B", "z".repeat(300 * 1024)); } catch (e) { over = e.name; }
		return len1 + "|" + afterShrink + "|" + over + "|" + h.get("X-B").length;
	})()`)
	if got != "204800||RangeError|102400" {
		t.Errorf("Headers.set replace/shrink: got %q, want 204800||RangeError|102400", got)
	}
}

type memSWBucket struct{ cs *cachestore.Storage }

func (b *memSWBucket) IndexedDB() *idb.Factory           { return nil }
func (b *memSWBucket) Estimate() (int64, int64)          { return 0, 1 << 30 }
func (b *memSWBucket) Persisted() bool                   { return false }
func (b *memSWBucket) Persist() bool                     { return false }
func (b *memSWBucket) CacheStorage() *cachestore.Storage { return b.cs }

// Review finding 5: Service Worker interceptFetch must enforce COEP/CORP on
// cached opaque responses and check the SW response's own credentials flag.
func TestSecSWInterceptFetchCOEPCORP(t *testing.T) {
	crossSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/corp-ok" {
			w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("secret"))
	}))
	defer crossSrv.Close()

	swScript := `
		self.oninstall = () => self.skipWaiting();
		self.onactivate = e => e.waitUntil(self.clients.claim());
		self.onfetch = e => {
			const p = new URL(e.request.url).pathname;
			if (p === "/cached-opaque") {
				e.respondWith((async () => {
					const c = await caches.open("v1");
					const req = new Request(` + jsQuote(crossSrv.URL+"/secret") + `);
					let r = await c.match(req);
					if (!r) {
						r = await fetch(req, { mode: "no-cors" });
						await c.put(req, r.clone());
						r = await c.match(req);
					}
					return r;
				})());
			} else if (p === "/cred-opaque") {
				e.respondWith(fetch(` + jsQuote(crossSrv.URL+"/secret") + `, { mode: "no-cors", credentials: "include" }));
			} else if (p === "/nocred-opaque") {
				e.respondWith(fetch(` + jsQuote(crossSrv.URL+"/secret") + `, { mode: "no-cors", credentials: "omit" }));
			} else if (p === "/corp-ok") {
				e.respondWith(fetch(` + jsQuote(crossSrv.URL+"/corp-ok") + `, { mode: "no-cors" }));
			}
		};
	`
	s := newSWSite(t, swScript)
	s.ld.AllowPrivateNetwork = true
	swBucket := &memSWBucket{cs: cachestore.New(cachestore.Options{})}
	t.Cleanup(func() { swBucket.cs.Close() })
	s.reg.Close()
	s.reg = webapi.NewSWRegistry(webapi.SWConfig{
		Loader: s.ld,
		Fonts:  webapitest.Fonts(),
		Bucket: func(webapi.SWKey) webapi.StorageBucket { return swBucket },
		Console: func(_ webapi.SWKey, level, msg string) {
			t.Logf("sw console %s: %s", level, msg)
		},
	})
	t.Cleanup(s.reg.Close)

	// Register and activate the SW via an initial page.
	initPage := s.page(t, "/")
	swRun(t, initPage, swActivate+`
		const r = await navigator.serviceWorker.register("/sw.js");
		await waitActive(r.installing || r.waiting || r.active);
		log.push("ready");
	`, "ready")

	openPage := func(coep coi.EmbedderPolicyValue) *webapitest.Env {
		u, _ := url.Parse(s.srv.URL + "/client")
		cli := s.reg.NewClient(webapi.SWClientInit{Key: s.key, URL: u, Secure: true, Controller: s.reg.MatchNavigation(s.key, u)})
		e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
			URL:    u.String(),
			Loader: s.ld,
			Window: webapi.Options{
				ServiceWorkers:      s.reg,
				ServiceWorkerClient: cli,
				EmbedderPolicy:      coi.EmbedderPolicy{Value: coep},
				CrossOriginIsolated: coep != coi.EmbedderUnsafeNone,
			},
		})
		t.Cleanup(e.W.Close)
		return e
	}

	// 1. COEP: require-corp must block cached opaque response, allow CORP: cross-origin.
	reqCorp := openPage(coi.EmbedderRequireCORP)
	swRun(t, reqCorp, `
		try { await fetch("/cached-opaque", { mode: "no-cors" }); log.push("CACHED_BYPASSED"); }
		catch (e) { log.push("CACHED_BLOCKED"); }
		try { const r = await fetch("/corp-ok", { mode: "no-cors" }); log.push("CORP_OK:" + r.type); }
		catch (e) { log.push("CORP_ERR"); }
	`, "CACHED_BLOCKED|CORP_OK:opaque")

	// 2. COEP: credentialless must block SW's credentialed opaque response even
	// when the client requested credentials:"omit", and allow SW's non-credentialed one.
	credless := openPage(coi.EmbedderCredentialless)
	swRun(t, credless, `
		try { await fetch("/cred-opaque", { mode: "no-cors", credentials: "omit" }); log.push("CRED_BYPASSED"); }
		catch (e) { log.push("CRED_BLOCKED"); }
		try { const r = await fetch("/nocred-opaque", { mode: "no-cors", credentials: "omit" }); log.push("NOCRED:" + r.type); }
		catch (e) { log.push("NOCRED_ERR"); }
	`, "CRED_BLOCKED|NOCRED:opaque")

	// 3. COEP: unsafe-none still allows cached opaque responses.
	plain := openPage(coi.EmbedderUnsafeNone)
	swRun(t, plain, `
		const r = await fetch("/cached-opaque", { mode: "no-cors" });
		log.push(r.type);
	`, "opaque")
}

// Review finding 6: Service Worker importScripts() and module imports must
// enforce CSP and error muting on redirects, and strip cross-origin cookies
// under COEP: credentialless.
func TestSecSWImportScriptsRedirectCSPAndCOEP(t *testing.T) {
	var evilHits atomic.Int32
	var sawCookie atomic.Bool
	crossSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			sawCookie.Store(true)
		}
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/evil.js":
			evilHits.Add(1)
			w.Write([]byte(`self.__evil = true;`))
		case "/evil-mod.js":
			evilHits.Add(1)
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Write([]byte(`export const x = 1;`))
		case "/throw.js":
			w.Write([]byte(`self.trigger = () => { setTimeout(() => { throw new Error("TOP_SECRET_MSG"); }, 0); };`))
		case "/ok.js":
			w.Write([]byte(`self.__ok = true;`))
		}
	}))
	defer crossSrv.Close()

	makeSite := func(swBody string, hdr http.Header) (*httptest.Server, *netload.Loader, *webapi.SWRegistry, webapi.SWKey) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/sw.js":
				for k, vs := range hdr {
					for _, v := range vs {
						w.Header().Add(k, v)
					}
				}
				w.Header().Set("Content-Type", "text/javascript")
				w.Write([]byte(swBody))
			case "/redir-evil.js":
				http.Redirect(w, r, crossSrv.URL+"/evil.js", http.StatusFound)
			case "/redir-mod.js":
				http.Redirect(w, r, crossSrv.URL+"/evil-mod.js", http.StatusFound)
			case "/redir-throw.js":
				http.Redirect(w, r, crossSrv.URL+"/throw.js", http.StatusFound)
			default:
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte("<!doctype html><body></body>"))
			}
		}))
		t.Cleanup(srv.Close)
		ld := netload.NewLoader()
		ld.AllowPrivateNetwork = true
		reg := webapi.NewSWRegistry(webapi.SWConfig{Loader: ld, Fonts: webapitest.Fonts()})
		t.Cleanup(reg.Close)
		u, _ := url.Parse(srv.URL)
		return srv, ld, reg, webapi.SWKey{TopSite: "http://127.0.0.1", Origin: "http://" + u.Host}
	}

	// 1. CSP redirect bypass on importScripts()
	srv1, ld1, reg1, key1 := makeSite(`importScripts("/redir-evil.js");`, http.Header{
		"Content-Security-Policy": {"script-src 'self'"},
	})
	u1, _ := url.Parse(srv1.URL + "/")
	e1 := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL: u1.String(), Loader: ld1,
		Window: webapi.Options{ServiceWorkers: reg1, ServiceWorkerClient: reg1.NewClient(webapi.SWClientInit{Key: key1, URL: u1, Secure: true})},
	})
	swRun(t, e1, `
		try { await navigator.serviceWorker.register("/sw.js"); log.push("BYPASSED"); }
		catch (e) { log.push("BLOCKED:" + e.name); }
	`, "BLOCKED:TypeError")
	if evilHits.Load() > 0 {
		t.Errorf("importScripts redirect contacted blocked cross-origin target (hits=%d)", evilHits.Load())
	}

	// 2. CSP redirect bypass on module SW import
	srv2, ld2, reg2, key2 := makeSite(`import { x } from "/redir-mod.js"; self.__x = x;`, http.Header{
		"Content-Security-Policy": {"script-src 'self'"},
	})
	u2, _ := url.Parse(srv2.URL + "/")
	e2 := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL: u2.String(), Loader: ld2,
		Window: webapi.Options{ServiceWorkers: reg2, ServiceWorkerClient: reg2.NewClient(webapi.SWClientInit{Key: key2, URL: u2, Secure: true})},
	})
	swRun(t, e2, `
		try { await navigator.serviceWorker.register("/sw.js", { type: "module" }); log.push("BYPASSED"); }
		catch (e) { log.push("BLOCKED:" + e.name); }
	`, "BLOCKED:TypeError")
	if evilHits.Load() > 0 {
		t.Errorf("module SW redirect contacted blocked cross-origin target (hits=%d)", evilHits.Load())
	}

	// 3. Error muting on redirected cross-origin importScripts()
	srv3, ld3, reg3, key3 := makeSite(`
		self.__err = "NONE";
		self.onerror = (msg) => { self.__err = String(msg); return true; };
		importScripts("/redir-throw.js");
		self.oninstall = () => self.skipWaiting();
		self.onactivate = e => e.waitUntil(self.clients.claim());
		self.onmessage = e => {
			self.trigger();
			setTimeout(() => e.ports[0].postMessage(self.__err), 30);
		};
	`, http.Header{})
	u3, _ := url.Parse(srv3.URL + "/")
	e3 := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL: u3.String(), Loader: ld3,
		Window: webapi.Options{ServiceWorkers: reg3, ServiceWorkerClient: reg3.NewClient(webapi.SWClientInit{Key: key3, URL: u3, Secure: true})},
	})
	swRun(t, e3, swActivate+`
		const r = await navigator.serviceWorker.register("/sw.js");
		const sw = r.installing || r.waiting || r.active;
		await waitActive(sw);
		const msg = await new Promise(res => {
			const mc = new MessageChannel();
			mc.port1.onmessage = ev => res(String(ev.data));
			sw.postMessage("go", [mc.port2]);
		});
		log.push(msg);
	`, "Script error.")

	// 4. COEP: credentialless must not send cookies on cross-origin importScripts()
	srv4, ld4, reg4, key4 := makeSite(`importScripts(`+jsQuote(crossSrv.URL+"/ok.js")+`);`, http.Header{
		"Cross-Origin-Embedder-Policy": {"credentialless"},
	})
	jar := netload.NewCookieJar()
	ld4.Jar = jar
	cu, _ := url.Parse(crossSrv.URL + "/")
	jar.SetCookiesFromResponse(cu, []*http.Cookie{{Name: "sid", Value: "secret", Path: "/"}}, netload.CookieContext{SiteForCookies: cu, TopLevelNav: true})
	u4, _ := url.Parse(srv4.URL + "/")
	e4 := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL: u4.String(), Loader: ld4,
		Window: webapi.Options{ServiceWorkers: reg4, ServiceWorkerClient: reg4.NewClient(webapi.SWClientInit{Key: key4, URL: u4, Secure: true})},
	})
	swRun(t, e4, swActivate+`
		const r = await navigator.serviceWorker.register("/sw.js");
		await waitActive(r.installing || r.waiting || r.active);
		log.push("ok");
	`, "ok")
	if sawCookie.Load() {
		t.Errorf("COEP: credentialless Service Worker sent cross-origin cookie during importScripts()")
	}
}

type fakePasskeyHost struct {
	*webapitest.Host
}

func (h *fakePasskeyHost) PasskeyAvailability() (bool, bool) { return true, false }
func (h *fakePasskeyHost) PasskeySignal(webauthn.Signal) *webauthn.Error {
	return nil
}
func (h *fakePasskeyHost) PasskeyCreate(_ webauthn.CreationOptions, done func(webauthn.CreateResult, *webauthn.Error)) func() {
	done(webauthn.CreateResult{
		CredentialID:      []byte{1, 2, 3},
		ClientDataJSON:    []byte(`{}`),
		AttestationObject: []byte{4, 5},
		AuthenticatorData: []byte{6, 7},
		PublicKey:         []byte{8, 9},
		Alg:               -7,
		Transports:        []string{"internal"},
	}, nil)
	return func() {}
}
func (h *fakePasskeyHost) PasskeyGet(_ webauthn.RequestOptions, _ bool, done func(webauthn.GetResult, *webauthn.Error)) func() {
	done(webauthn.GetResult{
		CredentialID:      []byte{1, 2, 3},
		ClientDataJSON:    []byte(`{}`),
		AuthenticatorData: []byte{10, 11},
		Signature:         []byte{12, 13},
		UserHandle:        []byte{14},
	}, nil)
	return func() {}
}

// Review finding 9: WebAuthn AuthenticatorAttestationResponse and
// AuthenticatorAssertionResponse must reject cross-subclass invocations with
// TypeError("Illegal invocation") instead of panicking on nil pointers.
func TestSecWebAuthnResponseBrandConfusion(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
		URL:      "https://webauthn.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { return &fakePasskeyHost{Host: h} },
	})
	got := waitAsync(t, e, `(async () => {
		const c1 = await navigator.credentials.create({
			publicKey: {
				challenge: new Uint8Array([1, 2, 3]),
				rp: { name: "test" },
				user: { id: new Uint8Array([1]), name: "u", displayName: "u" },
				pubKeyCredParams: [{ type: "public-key", alg: -7 }]
			}
		});
		const c2 = await navigator.credentials.get({
			publicKey: { challenge: new Uint8Array([1, 2, 3]) }
		});
		const att = c1.response;
		const asr = c2.response;
		const out = [];
		const tryCall = (fn) => { try { fn(); out.push("BYPASSED"); } catch (e) { out.push(e.name); } };
		tryCall(() => Object.getOwnPropertyDescriptor(AuthenticatorAssertionResponse.prototype, "signature").get.call(att));
		tryCall(() => Object.getOwnPropertyDescriptor(AuthenticatorAssertionResponse.prototype, "authenticatorData").get.call(att));
		tryCall(() => Object.getOwnPropertyDescriptor(AuthenticatorAttestationResponse.prototype, "attestationObject").get.call(asr));
		tryCall(() => AuthenticatorAttestationResponse.prototype.getTransports.call(asr));
		tryCall(() => AuthenticatorAttestationResponse.prototype.getAuthenticatorData.call(asr));
		tryCall(() => AuthenticatorAttestationResponse.prototype.getPublicKey.call(asr));
		tryCall(() => AuthenticatorAttestationResponse.prototype.getPublicKeyAlgorithm.call(asr));
		return out.join(",");
	})()`)
	want := "TypeError,TypeError,TypeError,TypeError,TypeError,TypeError,TypeError"
	if got != want {
		t.Errorf("WebAuthn response brand confusion: got %q, want %q", got, want)
	}
}

// Review finding 9: Service Worker state/registration broadcasts must be
// isolated by storage key (TopSite + Origin).
func TestSecSWStorageKeyBroadcastIsolation(t *testing.T) {
	s := newSWSite(t, `self.oninstall = () => self.skipWaiting(); self.onactivate = e => e.waitUntil(self.clients.claim());`)
	u, _ := url.Parse(s.srv.URL + "/")
	keyA := webapi.SWKey{TopSite: "https://site-a.test", Origin: s.key.Origin}
	keyB := webapi.SWKey{TopSite: "https://site-b.test", Origin: s.key.Origin}

	cliA := s.reg.NewClient(webapi.SWClientInit{Key: keyA, URL: u, Secure: true})
	cliB := s.reg.NewClient(webapi.SWClientInit{Key: keyB, URL: u, Secure: true})
	eA := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL: u.String(), Loader: s.ld,
		Window: webapi.Options{ServiceWorkers: s.reg, ServiceWorkerClient: cliA},
	})
	eB := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL: u.String(), Loader: s.ld,
		Window: webapi.Options{ServiceWorkers: s.reg, ServiceWorkerClient: cliB},
	})
	eB.Run(`var readyFiredB = false; navigator.serviceWorker.ready.then(() => { readyFiredB = true; });`)
	swRun(t, eA, swActivate+`
		const r = await navigator.serviceWorker.register("/sw.js");
		await waitActive(r.installing || r.waiting || r.active);
		await navigator.serviceWorker.ready;
		log.push("A_READY");
	`, "A_READY")
	eB.RunTasks()
	if got := eB.String(`String(readyFiredB)`); got != "false" {
		t.Errorf("SW broadcast leaked across storage keys: partition B readyFired=%s", got)
	}
}

// Review finding 9: LCP renderTime must be 0 for cross-origin non-TAO images
// and non-zero for same-origin images.
func TestSecLCPRenderTimeCrossOriginGating(t *testing.T) {
	runCase := func(imgSrc string, clean bool) float64 {
		e := webapitest.New(t, `<!doctype html><body><img id="hero" width="300" height="200" src="`+imgSrc+`"></body>`, webapitest.Options{
			URL: "https://app.test/",
		})
		e.Host.Clock = e.Host.Clock.Add(50 * time.Millisecond)
		img, _ := e.Host.Doc.QuerySelector("#hero")
		e.Host.Images = map[*dom.Node]image.Image{img: image.NewRGBA(image.Rect(0, 0, 300, 200))}
		e.Host.CleanImages = map[*dom.Node]bool{img: clean}
		e.Run(`var lcpRT = -1;
			new PerformanceObserver(list => {
				for (const entry of list.getEntries()) lcpRT = entry.renderTime;
			}).observe({ type: "largest-contentful-paint", buffered: true });`)
		e.W.UpdateRenderingObservers()
		e.RunTasks()
		v, err := e.W.Eval(`lcpRT`)
		if err != nil {
			t.Fatalf("eval lcpRT: %v", err)
		}
		return v.Float()
	}
	if rt := runCase("https://cross.test/hero.png", false); rt != 0 {
		t.Errorf("cross-origin non-TAO LCP image exposed renderTime=%v, want 0", rt)
	}
	if rt := runCase("https://app.test/hero.png", true); rt <= 0 {
		t.Errorf("same-origin LCP image had renderTime=%v, want > 0", rt)
	}
}

// Review finding 12: structuredClone(Map/Set/Error) must not trigger
// attacker-installed Array.prototype[0]/[3] setters.
func TestSecStructuredCloneArrayProtoSetter(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	got := e.String(`(function(){
		var hits = 0;
		Object.defineProperty(Array.prototype, "0", { set() { hits++; }, configurable: true });
		Object.defineProperty(Array.prototype, "3", { set() { hits++; }, configurable: true });
		try {
			var cm = structuredClone(new Map([["k", "v"]]));
			var cs = structuredClone(new Set([7]));
			var ce = structuredClone(new Error("boom", { cause: 42 }));
			return hits + "|" + cm.get("k") + "|" + cs.has(7) + "|" + ce.cause;
		} finally {
			delete Array.prototype["0"];
			delete Array.prototype["3"];
		}
	})()`)
	if got != "0|v|true|42" {
		t.Errorf("structuredClone triggered Array.prototype setter: got %q, want 0|v|true|42", got)
	}
}
