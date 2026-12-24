package engine

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"browser/netload"
	"browser/profile"
)

// cacheProbe reports the body cached under /k in cache "c" (or "none"),
// then caches its tag there. Hosts are *.localhost: secure contexts.
const cacheProbe = `<script>
var tag = new URLSearchParams(location.search).get("tag");
(async function() {
  try {
    var c = await caches.open("c"), r = await c.match("/k"), old = r ? await r.text() : "none";
    await c.put("/k", new Response(tag));
    console.log("cprobe " + tag + " " + old);
  } catch (e) { console.log("cprobe " + tag + " error " + e.name) }
})();
</script>`

// cacheWorker checks the Cache API inside a dedicated worker.
const cacheWorker = `(async function() {
  try {
    var c = await self.caches.open("w");
    await c.put("/wk", new Response("from-worker"));
    var r = await (await caches.match("/wk")).text();
    postMessage("worker " + (self.caches instanceof CacheStorage) + " " + r);
  } catch (e) { postMessage("worker error " + e.name + " " + e.message) }
})();`

func cacheTestServer(t *testing.T) (port string, withLoader func(*profile.Profile) func(*Config)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/probe":
			w.Write([]byte(cacheProbe))
		case "/top":
			q := r.URL.Query()
			w.Write([]byte(`<p>top</p><iframe src="http://` + q.Get("frame") + `/probe?tag=` + q.Get("tag") + `"></iframe>`))
		case "/worker.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(cacheWorker))
		case "/workerpage":
			w.Write([]byte(`<script>var wk = new Worker("/worker.js"); wk.onmessage = function(e) { console.log(e.data) }</script>`))
		case "/sandboxed":
			w.Write([]byte(`<iframe sandbox="allow-scripts" srcdoc="<script>try { caches; console.log('sandbox ok') } catch (e) { console.log('sandbox ' + e.name) }</script>"></iframe>`))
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
	return port, func(prof *profile.Profile) func(*Config) {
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

func cacheProbeLog(tp *testPage, tag string) string {
	tp.t.Helper()
	prefix := "log cprobe " + tag + " "
	tp.waitFor("cprobe "+tag, func(*Doc) bool { return len(tp.logs.get(prefix)) > 0 })
	return tp.logs.get(prefix)[0]
}

// TestCacheStoragePersistsAcrossRestart: caches written with a
// persistent profile are there after a restart, and go with
// ClearSiteData.
func TestCacheStoragePersistsAcrossRestart(t *testing.T) {
	port, with := cacheTestServer(t)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	tp := newWebPage(t, with(prof))
	tp.load("http://a.localhost:" + port + "/probe?tag=first")
	if got := cacheProbeLog(tp, "first"); got != "none" {
		t.Fatalf("first run: %q", got)
	}
	tp.Close()
	if err := prof.Close(); err != nil {
		t.Fatal(err)
	}

	prof, err = profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	tp = newWebPage(t, with(prof))
	tp.load("http://a.localhost:" + port + "/probe?tag=second")
	if got := cacheProbeLog(tp, "second"); got != "first" {
		t.Fatalf("after restart: %q", got)
	}
	if su := prof.SiteDataUsage(); len(su) != 1 || su[0].Site != "http://a.localhost" || su[0].Bytes <= 0 {
		t.Errorf("SiteDataUsage %+v", su)
	}
	prof.ClearSiteData("http://a.localhost")
	tp.load("http://a.localhost:" + port + "/probe?tag=third")
	if got := cacheProbeLog(tp, "third"); got != "none" {
		t.Fatalf("after ClearSiteData: %q", got)
	}
}

// TestCacheStoragePartitioning: a frame of origin B gets other caches
// under top-level site A than as a top-level page; private (in-memory)
// profiles and pages without a profile behave the same.
func TestCacheStoragePartitioning(t *testing.T) {
	port, with := cacheTestServer(t)
	b := "b.localhost:" + port
	for _, tc := range []struct {
		name string
		prof *profile.Profile
	}{{"private", profile.OpenInMemory()}, {"no-profile", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			tp := newWebPage(t, with(tc.prof))
			steps := []struct{ url, tag, want string }{
				{"http://" + b + "/probe?tag=first", "first", "none"},
				{"http://a.localhost:" + port + "/top?frame=" + b + "&tag=underA", "underA", "none"},
				{"http://c.localhost:" + port + "/top?frame=" + b + "&tag=underC", "underC", "none"},
				{"http://x.a.localhost:" + port + "/top?frame=" + b + "&tag=underA2", "underA2", "underA"},
				{"http://" + b + "/probe?tag=final", "final", "first"},
			}
			for _, s := range steps {
				tp.load(s.url)
				if got := cacheProbeLog(tp, s.tag); got != s.want {
					t.Errorf("%s: %q, want %q", s.tag, got, s.want)
				}
			}
			if tc.prof != nil {
				bk := tc.prof.StorageBucket(profile.StorageKey{TopSite: "http://a.localhost", Origin: "http://" + b})
				if !bk.CacheStorage().InMemory() {
					t.Error("private profile caches on disk")
				}
				if names, _ := bk.CacheStorage().Names(); len(names) != 1 || names[0] != "c" {
					t.Errorf("partition (a, b) caches %v", names)
				}
			}
		})
	}
}

// TestCacheStorageWorkerAndSandbox: workers see self.caches (their
// creator's bucket); sandboxed frames get a SecurityError; insecure
// documents have no caches.
func TestCacheStorageWorkerAndSandbox(t *testing.T) {
	port, with := cacheTestServer(t)
	tp := newWebPage(t, with(profile.OpenInMemory()))
	tp.load("http://a.localhost:" + port + "/workerpage")
	tp.waitFor("worker", func(*Doc) bool { return len(tp.logs.get("log worker")) > 0 })
	if got := tp.logs.get("log worker")[0]; got != " true from-worker" {
		t.Errorf("worker: %q", got)
	}
	tp.load("http://a.localhost:" + port + "/sandboxed")
	tp.waitFor("sandbox", func(*Doc) bool { return len(tp.logs.get("log sandbox")) > 0 })
	if got := tp.logs.get("log sandbox")[0]; got != " SecurityError" {
		t.Errorf("sandboxed frame: %q", got)
	}
	tp.load("http://insecure.test:" + port + "/workerpage")
	tp.Eval(`console.log("insecure " + typeof caches + " " + ("caches" in window))`)
	tp.waitFor("insecure", func(*Doc) bool { return len(tp.logs.get("log insecure")) > 0 })
	if got := tp.logs.get("log insecure")[0]; got != " undefined false" {
		t.Errorf("insecure context: %q", got)
	}
}
