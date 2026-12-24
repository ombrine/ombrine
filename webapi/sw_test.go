package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// swSite is a test origin with a service worker script.
type swSite struct {
	srv    *httptest.Server
	ld     *netload.Loader
	reg    *webapi.SWRegistry
	key    webapi.SWKey
	script atomic.Value // string: /sw.js body
	hits   atomic.Int64 // network requests for /data
}

func newSWSite(t *testing.T, script string) *swSite {
	t.Helper()
	s := &swSite{}
	s.script.Store(script)
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sw.js", "/sub/sw.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Cache-Control", "no-store")
			w.Write([]byte(s.script.Load().(string)))
		case "/imported.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`self.imported = "yes";`))
		case "/data":
			s.hits.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("network data"))
		case "/notjs":
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(`1`))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<!doctype html><title>page</title>"))
		}
	}))
	t.Cleanup(s.srv.Close)
	s.ld = netload.NewLoader()
	var logs atomic.Value
	logs.Store("")
	s.reg = webapi.NewSWRegistry(webapi.SWConfig{Loader: s.ld, Fonts: webapitest.Fonts(),
		Console: func(_ webapi.SWKey, level, msg string) { t.Logf("sw console %s: %s", level, msg) }})
	t.Cleanup(s.reg.Close)
	u, _ := url.Parse(s.srv.URL)
	s.key = webapi.SWKey{TopSite: "http://127.0.0.1", Origin: "http://" + u.Host}
	return s
}

// page opens a controlled-capable window at path.
func (s *swSite) page(t *testing.T, path string) *webapitest.Env {
	t.Helper()
	u, _ := url.Parse(s.srv.URL + path)
	cli := s.reg.NewClient(webapi.SWClientInit{Key: s.key, URL: u, Secure: true, Controller: s.reg.MatchNavigation(s.key, u)})
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: u.String(), Loader: s.ld,
		Window: webapi.Options{ServiceWorkers: s.reg, ServiceWorkerClient: cli}})
	t.Cleanup(e.W.Close)
	return e
}

// swRun runs async JS and checks the log (10 s budget: worker start).
func swRun(t *testing.T, e *webapitest.Env, src, want string) {
	t.Helper()
	e.Run(`var log = [], done = false;
	  (async () => {` + src + `})().catch(e => log.push("ERR " + e)).finally(() => { done = true; });`)
	if !e.WaitJS(10*time.Second, "typeof done !== 'undefined' && done") {
		v, _ := e.W.Eval("JSON.stringify(log)")
		t.Fatalf("timeout; log=%v console=%s", v.Export(), e.ConsoleText())
	}
	v, _ := e.W.Eval(`log.join("|")`)
	if got := v.Export(); got != want {
		t.Fatalf("got  %v\nwant %s\nconsole: %s", got, want, e.ConsoleText())
	}
}

const swActivate = `
	  const waitActive = (w) => new Promise(res => {
	    if (w.state === "activated") return res();
	    w.addEventListener("statechange", () => { if (w.state === "activated") res(); });
	  });`

const swBasicScript = `
self.addEventListener("install", e => { self.installed = true; });
self.addEventListener("activate", e => e.waitUntil(clients.claim()));
self.addEventListener("fetch", e => {
  const p = new URL(e.request.url).pathname;
  if (p === "/hello") e.respondWith(new Response("from sw " + e.request.mode + " " + (e.clientId.length > 0)));
  if (p === "/reject") e.respondWith(Promise.reject(new Error("no")));
  if (p === "/cancel") e.preventDefault();
  if (p === "/opaque") e.respondWith(fetch("https://127.0.0.1:1/x", {mode: "no-cors"}).catch(() => Response.error()));
});
self.addEventListener("message", e => e.source.postMessage("echo " + e.data + " " + (e.source instanceof WindowClient)));
`

func TestSWRegisterActivateFetch(t *testing.T) {
	s := newSWSite(t, swBasicScript)
	e := s.page(t, "/page.html")
	swRun(t, e, swActivate+`
	  log.push(typeof ServiceWorkerContainer, navigator.serviceWorker.controller);
	  const changed = new Promise(res => navigator.serviceWorker.oncontrollerchange = () => res("changed"));
	  const r = await navigator.serviceWorker.register("/sw.js");
	  log.push(new URL(r.scope).pathname, r.updateViaCache);
	  const w = r.installing;
	  log.push(w.state);
	  await waitActive(w);
	  log.push(w.state, await changed, navigator.serviceWorker.controller === w);
	  log.push((await navigator.serviceWorker.ready) === r);
	  log.push(await (await fetch("/hello")).text());
	  log.push(await (await fetch("/data")).text());
	  log.push(await fetch("/reject").then(() => "ok", e => e.name));
	  log.push(await fetch("/cancel").then(() => "ok", e => e.name));
	  const msg = new Promise(res => navigator.serviceWorker.onmessage = e => res(e.data + " " + (e.source === w)));
	  w.postMessage("hi");
	  log.push(await msg);
	  log.push((await navigator.serviceWorker.getRegistrations()).length, (await navigator.serviceWorker.getRegistration()) === r);
	`, "function||/|imports|installing|activated|changed|true|true|from sw cors true|network data|TypeError|TypeError|echo hi true true|1|true")
	if s.hits.Load() != 1 {
		t.Errorf("network hits for /data = %d, want 1", s.hits.Load())
	}
	// a new page in scope is controlled from the start
	e2 := s.page(t, "/other.html")
	swRun(t, e2, `
	  log.push(!!navigator.serviceWorker.controller, navigator.serviceWorker.controller.state);
	  log.push(await (await fetch("/hello")).text());
	`, "true|activated|from sw cors true")
}

func TestSWRegisterErrors(t *testing.T) {
	s := newSWSite(t, `throw new Error("boom")`)
	e := s.page(t, "/page.html")
	swRun(t, e, `
	  const name = async (p) => { try { await p; return "ok" } catch (e) { return e.name } };
	  log.push(await name(navigator.serviceWorker.register("/sw.js")));
	  log.push(await name(navigator.serviceWorker.register("/notjs")));
	  log.push(await name(navigator.serviceWorker.register("/sw.js", {scope: "/sub/"})));
	  log.push(await name(navigator.serviceWorker.register("https://other.test/sw.js")));
	  log.push(await name(navigator.serviceWorker.register("/sub/sw.js", {scope: "/"})));
	  log.push(await name(navigator.serviceWorker.register("data:text/javascript,1")));
	  log.push(await name(navigator.serviceWorker.register("/sw.js", {type: "bogus"})));
	  log.push(await name(navigator.serviceWorker.register("/a%2fb.js")));
	  log.push((await navigator.serviceWorker.getRegistrations()).length);
	`, "TypeError|SecurityError|TypeError|SecurityError|SecurityError|TypeError|TypeError|TypeError|0")
}

func TestSWUpdateAndSkipWaiting(t *testing.T) {
	s := newSWSite(t, `self.v = 1; addEventListener("message", e => e.source.postMessage("v1"));`)
	e := s.page(t, "/page.html")
	swRun(t, e, swActivate+`
	  const r = await navigator.serviceWorker.register("/sw.js");
	  await waitActive(r.installing);
	  const same = await r.update();
	  log.push(same === r, r.installing, r.waiting);
	`, "true||")
	s.script.Store(`self.v = 2; addEventListener("install", () => skipWaiting()); addEventListener("message", e => e.source.postMessage("v2"));`)
	swRun(t, e, swActivate+`
	  const r = await navigator.serviceWorker.getRegistration();
	  const found = new Promise(res => r.onupdatefound = () => res("found"));
	  await r.update();
	  log.push(await found);
	  const w = r.installing || r.waiting || r.active;
	  await waitActive(w);
	  log.push(r.active === w, r.waiting);
	  const msg = new Promise(res => navigator.serviceWorker.onmessage = e => res(e.data));
	  r.active.postMessage("x");
	  log.push(await msg);
	  log.push(await r.unregister(), await r.unregister());
	`, "found|true||v2|true|false")
}

func TestSWImportScriptsAndPush(t *testing.T) {
	s := newSWSite(t, `importScripts("/imported.js");
addEventListener("message", e => {
  let late = "ok";
  try { importScripts("/data"); } catch (err) { late = err.name; }
  e.source.postMessage(self.imported + " " + late + " " + typeof self.registration.pushManager.subscribe);
});`)
	e := s.page(t, "/page.html")
	swRun(t, e, swActivate+`
	  const r = await navigator.serviceWorker.register("/sw.js");
	  await waitActive(r.installing);
	  const msg = new Promise(res => navigator.serviceWorker.onmessage = e => res(e.data));
	  r.active.postMessage("x");
	  log.push(await msg);
	  log.push(await r.pushManager.subscribe().then(() => "ok", e => e.name));
	  log.push(await r.navigationPreload.getState().then(s => s.enabled + " " + s.headerValue));
	  await r.navigationPreload.enable();
	  await r.navigationPreload.setHeaderValue("abc");
	  log.push(await r.navigationPreload.getState().then(s => s.enabled + " " + s.headerValue));
	`, "yes NetworkError function|NotSupportedError|false true|true abc")
}

// TestSWHungFetchNavigationFallback: a worker that never answers a
// navigation does not hang it: the network answers after swNavTimeout
// (shortened via the request context here).
func TestSWHungFetchFallback(t *testing.T) {
	s := newSWSite(t, `addEventListener("activate", e => e.waitUntil(clients.claim()));
addEventListener("fetch", e => { if (e.request.mode === "navigate") e.respondWith(new Promise(() => {})); else for (;;) {} });`)
	e := s.page(t, "/page.html")
	swRun(t, e, swActivate+`
	  const r = await navigator.serviceWorker.register("/sw.js");
	  await waitActive(r.installing);
	  log.push("ok");
	`, "ok")
	u, _ := url.Parse(s.srv.URL + "/data")
	v := s.reg.MatchNavigation(s.key, u)
	if v == nil {
		t.Fatal("no worker matches the navigation")
	}
	start := time.Now()
	resp, err := s.reg.HandleFetch(t.Context(), v, &webapi.SWFetchRequest{URL: u, Method: "GET", Mode: "navigate",
		Redirect: "manual", Destination: "document", Credentials: "include"})
	if err != nil || resp != nil {
		t.Fatalf("HandleFetch = %v, %v; want the network fallback", resp, err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("fallback took %v", d)
	}
	if !strings.Contains(e.ConsoleText(), "") {
		t.Log(e.ConsoleText())
	}
}
