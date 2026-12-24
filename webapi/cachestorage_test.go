package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"browser/internal/origin"
	"browser/webapi/webapitest"
)

func cacheEnv(t *testing.T, url string) *webapitest.Env {
	t.Helper()
	return webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: url})
}

// cacheRun runs async JS (the body of an async function with a log
// array) and checks the log.
func cacheRun(t *testing.T, e *webapitest.Env, src, want string) {
	t.Helper()
	e.Run(`var log = [], done = false;
	  (async () => {` + src + `})().catch(e => log.push("ERR " + e)).finally(() => { done = true; });`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, want)
	noErrors(t, e)
}

func TestCacheStorageExposure(t *testing.T) {
	e := cacheEnv(t, "https://cache.test/")
	check(t, e,
		`typeof caches`, "object",
		`caches instanceof CacheStorage`, "true",
		`Object.prototype.toString.call(caches)`, "[object CacheStorage]",
		`caches === caches`, "true",
		`typeof Cache`, "function",
	)
	e.Expect(`try { new CacheStorage(); "no" } catch (e) { e.name }`, "TypeError")
	e.Expect(`try { new Cache(); "no" } catch (e) { e.name }`, "TypeError")
	insecure := cacheEnv(t, "http://cache.test/")
	check(t, insecure,
		`"caches" in self`, "false",
		`typeof CacheStorage + typeof Cache`, "undefinedundefined",
	)
}

func TestCacheStorageBasics(t *testing.T) {
	e := cacheEnv(t, "https://cache.test/dir/page.html")
	cacheRun(t, e, `
	  log.push(String(await caches.has("v1")));
	  const c = await caches.open("v1");
	  log.push(Object.prototype.toString.call(c), String(await caches.has("v1")));
	  const res = new Response("hello", {status: 201, statusText: "Made", headers: {"X-A": "1", "Content-Type": "text/x"}});
	  await c.put("item?q=1#frag", res);
	  log.push("used " + res.bodyUsed);
	  const m1 = await c.match("item?q=1"), m2 = await c.match(new Request("https://cache.test/dir/item?q=1#other"));
	  log.push(m1 !== m2, m1.status, m1.statusText, m1.type, m1.url === "", await m1.text(), await m2.text());
	  log.push(m1.headers.get("x-a"), m1.headers.get("content-type"));
	  try { m1.headers.set("x-b", "2"); log.push("mutable") } catch (e) { log.push("headers " + e.name) }
	  log.push(String(await c.match("item")), String(await c.match("item", {ignoreSearch: true}) !== undefined));
	  const ks = await c.keys();
	  log.push(ks.length, ks[0] instanceof Request, ks[0].url, ks[0].method);
	  log.push((await caches.match("item?q=1")).status, String(await caches.match("item?q=1", {cacheName: "nope"})));
	  await caches.open("v0");
	  log.push((await caches.keys()).join());
	  log.push(String(await c.delete("item?q=1")), String(await c.delete("item?q=1")), (await c.keys()).length);
	  await c.put("kept", new Response("kept"));
	  log.push(String(await caches.delete("v1")), String(await caches.delete("v1")), (await caches.keys()).join());
	  // the Cache object still works after its cache was deleted (Chromium)
	  log.push(await (await c.match("kept")).text(), String(await caches.match("kept")));
	`, "false|[object Cache]|true|used true|true|201|Made|default|true|hello|hello|1|text/x|mutable|undefined|true|1|true|https://cache.test/dir/item?q=1|GET|201|undefined|v1,v0|true|false|0|true|false|v0|kept|undefined")
}

func TestCacheStorageRules(t *testing.T) {
	e := cacheEnv(t, "https://cache.test/")
	cacheRun(t, e, `
	  const c = await caches.open("rules");
	  const name = async (p) => { try { await p; return "ok" } catch (e) { return e.name } };
	  log.push(await name(c.put(new Request("/p", {method: "POST", body: "x"}), new Response("x"))));
	  log.push(await name(c.put("/r", new Response("x", {status: 206}))));
	  log.push(await name(c.put("/v", new Response("x", {headers: {Vary: "Accept, *"}}))));
	  const used = new Response("x"); await used.text();
	  log.push(await name(c.put("/u", used)));
	  log.push(await name(c.put("data:text/plain,x", new Response("x"))));
	  log.push(await name(c.put("/n", "not a response")));
	  log.push(await name(c.match("http://[bad")));
	  // Vary
	  await c.put(new Request("/vary", {headers: {"Accept-Language": "fr"}}), new Response("fr", {headers: {Vary: "Accept-Language"}}));
	  log.push(String(await c.match("/vary")));
	  log.push(await (await c.match(new Request("/vary", {headers: {"Accept-Language": "fr"}}))).text());
	  log.push(await (await c.match("/vary", {ignoreVary: true})).text());
	  // ignoreMethod
	  await c.put("/m", new Response("m"));
	  log.push(String(await c.match(new Request("/m", {method: "HEAD"}))));
	  log.push(await (await c.match(new Request("/m", {method: "HEAD"}), {ignoreMethod: true})).text());
	  // a stream body, a null body
	  const rs = new ReadableStream({start(ctl) { ctl.enqueue(new TextEncoder().encode("str")); ctl.enqueue(new TextEncoder().encode("eam")); ctl.close(); }});
	  await c.put("/s", new Response(rs));
	  log.push(await (await c.match("/s")).text());
	  await c.put("/null", new Response(null, {status: 204}));
	  const nb = await c.match("/null");
	  log.push(nb.status, String(nb.body));
	  // matchAll/keys: plain (not frozen) arrays, as in Chromium
	  const all = await c.matchAll();
	  log.push(all.length, Object.isFrozen(all), (await c.matchAll("/m")).length, (await c.keys("/m")).length);
	  // put replaces the entry of the same URL and moves it last
	  await c.put("/vary", new Response("again"));
	  log.push((await c.keys()).map(r => new URL(r.url).pathname).join());
	  // estimate counts the caches
	  const est = await navigator.storage.estimate();
	  log.push(est.usageDetails.caches > 0, est.usage >= est.usageDetails.caches);
	`, "TypeError|TypeError|TypeError|TypeError|TypeError|TypeError|TypeError|undefined|fr|fr|undefined|m|stream|204|null|4|false|1|1|/m,/s,/null,/vary|true|true")
}

func TestCacheStorageAdd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a", "/b":
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("body" + r.URL.Path))
		case "/star":
			w.Header().Set("Vary", "*")
			w.Write([]byte("x"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	// 127.0.0.1 is a secure context
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	cacheRun(t, e, `
	  const c = await caches.open("add");
	  const name = async (p) => { try { await p; return "ok" } catch (e) { return e.name } };
	  log.push(await name(c.add("/a")));
	  const r = await c.match("/a");
	  log.push(r.type, r.status, await r.text(), new URL(r.url).pathname);
	  log.push(await name(c.addAll(["/a", "/b"])));
	  log.push((await c.keys()).map(r => new URL(r.url).pathname).join());
	  log.push(await name(c.add("/missing")));
	  log.push(await name(c.addAll(["/b", "/missing"])));
	  log.push(await name(c.add("/star")));
	  log.push(await name(c.addAll(["/a", "/a#x"]))); // not duplicates (Chromium)
	  log.push(await name(c.add(new Request("/a", {method: "POST"}))));
	  log.push(await name(c.addAll([])));
	  log.push(await name(c.addAll(5)));
	  log.push((await c.keys()).length);
	`, "ok|basic|200|body/a|/a|ok|/a,/b|TypeError|TypeError|TypeError|ok|TypeError|ok|TypeError|2")
}

// TestCacheStorageOpaqueOrigin: a document with an opaque origin gets a
// SecurityError from the caches getter (Chromium).
func TestCacheStorageOpaqueOrigin(t *testing.T) {
	e := cacheEnv(t, "https://cache.test/")
	e.W.SetEffectiveOrigin(origin.NewOpaque())
	e.Expect(`try { caches; "no" } catch (e) { e.name }`, "SecurityError")
}
