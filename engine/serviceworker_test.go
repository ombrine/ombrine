package engine

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

const swApp = `<!doctype html><title>app</title><script>
console.log("app controlled=" + !!navigator.serviceWorker.controller);
if (!navigator.serviceWorker.controller) {
  navigator.serviceWorker.register("/sw.js").then(() => navigator.serviceWorker.ready).then(() => {
    const check = () => navigator.serviceWorker.controller ? console.log("sw ready") : setTimeout(check, 20);
    check();
  }, e => console.log("sw error " + e));
}
</script>`

const swOffline = `
addEventListener("install", e => e.waitUntil(caches.open("v1").then(c => c.addAll(["/app.html", "/style.css"]))));
addEventListener("activate", e => e.waitUntil(clients.claim()));
addEventListener("fetch", e => {
  const p = new URL(e.request.url).pathname;
  if (p === "/hang") { e.respondWith(new Promise(() => {})); return; }
  e.respondWith(caches.match(e.request).then(async r => {
    if (!r) return fetch(e.request);
    if (e.request.mode !== "navigate") return r;
    return new Response(await r.text() + "<script>console.log('served by sw')</script>", {headers: {"Content-Type": "text/html"}});
  }));
});`

// swTestServer serves the offline app on *.localhost (secure
// contexts); offline makes every request fail at the network.
func swTestServer(t *testing.T, script string) (port string, offline *atomic.Bool, with func(*profile.Profile) func(*Config)) {
	t.Helper()
	offline = &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/app.html", "/hang":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(swApp))
		case "/style.css":
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte("body { color: red }"))
		case "/sw.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(script))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	_, port, _ = net.SplitHostPort(addr)
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	return port, offline, func(prof *profile.Profile) func(*Config) {
		return func(c *Config) {
			c.Profile = prof
			var l *netload.Loader
			if prof != nil {
				l = prof.NewLoader()
			} else {
				l = netload.NewLoader()
			}
			l.Client = client
			c.Loader = l
		}
	}
}

func swWaitLog(tp *testPage, prefix string, n int) {
	tp.t.Helper()
	tp.waitFor(prefix, func(*Doc) bool { return len(tp.logs.get("log "+prefix)) >= n })
}

// TestServiceWorkerOffline: a page whose service worker cached it loads
// with the network down, also after a restart of the profile; clearing
// the site's data removes the registration.
func TestServiceWorkerOffline(t *testing.T) {
	port, offline, with := swTestServer(t, swOffline)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	app := "http://a.localhost:" + port + "/app.html"
	tp := newWebPage(t, with(prof))
	tp.load(app)
	swWaitLog(tp, "sw ready", 1)
	offline.Store(true)
	tp.load(app)
	swWaitLog(tp, "served by sw", 1)
	if got := tp.logs.get("log app controlled=true"); len(got) != 1 {
		t.Fatalf("controlled loads: %v; logs %v", got, tp.logs.get(""))
	}
	tp.Close()
	if err := prof.Close(); err != nil {
		t.Fatal(err)
	}

	// after a restart, still offline
	prof, err = profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	if keys := prof.ServiceWorkerKeys(); len(keys) != 1 || keys[0].Origin != "http://a.localhost:"+port {
		t.Errorf("ServiceWorkerKeys = %+v", keys)
	}
	tp = newWebPage(t, with(prof))
	tp.load(app)
	swWaitLog(tp, "served by sw", 1)

	// clearing the site's data unregisters: the offline load fails
	prof.ClearSiteData("http://a.localhost")
	tp.load(app)
	time.Sleep(300 * time.Millisecond)
	if n := len(tp.logs.get("log served by sw")); n != 1 {
		t.Errorf("served by sw %d times after ClearSiteData", n)
	}
	if keys := prof.ServiceWorkerKeys(); len(keys) != 0 {
		t.Errorf("ServiceWorkerKeys after ClearSiteData = %+v", keys)
	}
}

// TestServiceWorkerPrivate: a private profile's registrations live in
// memory: gone with the profile.
func TestServiceWorkerPrivate(t *testing.T) {
	port, offline, with := swTestServer(t, swOffline)
	prof := profile.OpenInMemory()
	app := "http://a.localhost:" + port + "/app.html"
	tp := newWebPage(t, with(prof))
	tp.load(app)
	swWaitLog(tp, "sw ready", 1)
	offline.Store(true)
	tp.load(app)
	swWaitLog(tp, "served by sw", 1)
	tp.Close()
	prof.Close()
	if keys := prof.ServiceWorkerKeys(); len(keys) != 0 {
		t.Errorf("private profile keys after close: %+v", keys)
	}
}

// TestServiceWorkerHungNavigation: a worker that never answers a
// navigation does not hang it: the network answers after the timeout.
func TestServiceWorkerHungNavigation(t *testing.T) {
	port, _, with := swTestServer(t, swOffline)
	tp := newWebPage(t, with(profile.OpenInMemory()))
	tp.load("http://a.localhost:" + port + "/app.html")
	swWaitLog(tp, "sw ready", 1)
	start := time.Now()
	tp.Navigate("http://a.localhost:" + port + "/hang")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && !strings.HasSuffix(tp.url(), "/hang") {
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.HasSuffix(tp.url(), "/hang") {
		t.Fatalf("navigation did not complete; url %s", tp.url())
	}
	swWaitLog(tp, "app controlled=true", 1)
	if d := time.Since(start); d < 5*time.Second || d > 25*time.Second {
		t.Errorf("fallback after %v", d)
	}
}

// TestServiceWorkerJSBlocked: with JavaScript blocked for the site the
// worker does not run: navigations go to the network.
func TestServiceWorkerJSBlocked(t *testing.T) {
	port, offline, with := swTestServer(t, swOffline)
	blocked := atomic.Bool{}
	prof := profile.OpenInMemory()
	defer prof.Close()
	app := "http://a.localhost:" + port + "/app.html"
	tp := newWebPage(t, with(prof), func(c *Config) {
		c.SiteJavaScript = func(*url.URL) (bool, bool) {
			if blocked.Load() {
				return false, true
			}
			return true, false
		}
	})
	tp.load(app)
	swWaitLog(tp, "sw ready", 1)
	blocked.Store(true)
	offline.Store(true)
	tp.load(app)
	time.Sleep(300 * time.Millisecond)
	if n := len(tp.logs.get("log served by sw")); n != 0 {
		t.Errorf("served by sw with JavaScript blocked")
	}
}

// TestServiceWorkersPage: about:serviceworkers lists the registration
// and unregisters it on a verified action.
func TestServiceWorkersPage(t *testing.T) {
	port, _, with := swTestServer(t, swOffline)
	prof := profile.OpenInMemory()
	defer prof.Close()
	tp := newWebPage(t, with(prof))
	tp.load("http://a.localhost:" + port + "/app.html")
	swWaitLog(tp, "sw ready", 1)
	scope := "http://a.localhost:" + port + "/"
	html := tp.Page.serviceWorkersPage(url.Values{}, &ipCtx{})
	if !strings.Contains(html, scope) || !strings.Contains(html, "activated") {
		t.Fatalf("page does not list %s:\n%s", scope, html)
	}
	list := tp.Page.swRegistry().List()
	if len(list) != 1 {
		t.Fatalf("List = %+v", list)
	}
	q := url.Values{"do": {"unregister"}, "top": {list[0].Key.TopSite}, "origin": {list[0].Key.Origin}, "scope": {scope}}
	// not a verified action: nothing happens
	tp.Page.serviceWorkersPage(q, &ipCtx{})
	if len(tp.Page.swRegistry().List()) != 1 {
		t.Fatal("unregistered without an action")
	}
	html = tp.Page.serviceWorkersPage(q, &ipCtx{Action: true})
	if !strings.Contains(html, "unregistered") && !strings.Contains(html, "when its pages close") {
		t.Errorf("no confirmation:\n%s", html)
	}
}
