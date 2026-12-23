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

// storageProbe is a page that reports the localStorage item "k" and the
// IndexedDB record "k" it sees, then stores its tag in both.
const storageProbe = `<script>
var tag = new URLSearchParams(location.search).get("tag");
var ls;
try { ls = localStorage.getItem("k"); localStorage.setItem("k", tag) } catch (e) { ls = "error " + e.name }
try {
  var r = indexedDB.open("db", 1);
  r.onupgradeneeded = function() { r.result.createObjectStore("s") };
  r.onsuccess = function() {
    var db = r.result, tx = db.transaction("s", "readwrite"), st = tx.objectStore("s"), g = st.get("k");
    g.onsuccess = function() {
      var old = g.result;
      st.put(tag, "k");
      tx.oncomplete = function() { console.log("probe " + tag + " ls=" + ls + " idb=" + old); db.close() };
    };
  };
  r.onerror = function() { console.log("probe " + tag + " ls=" + ls + " idb-error " + r.error.name) };
} catch (e) { console.log("probe " + tag + " ls=" + ls + " idb-throw " + e.name) }
</script>`

// multiHostServer serves storageProbe at /probe and, at /top?tag=T&frame=H,
// a page embedding H's /probe?tag=T, under any host name: the returned
// loader config resolves every host to the server.
func multiHostServer(t *testing.T) (port string, withLoader func(*profile.Profile) func(*Config)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/probe":
			w.Write([]byte(storageProbe))
		case "/top":
			q := r.URL.Query()
			w.Write([]byte(`<p>top</p><iframe src="http://` + q.Get("frame") + `/probe?tag=` + q.Get("tag") + `"></iframe>`))
		case "/sandboxed":
			w.Write([]byte(`<iframe sandbox="allow-scripts" src="/probe?tag=sandboxed"></iframe>`))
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

// probeLog waits for the probe line of tag and returns what follows the
// tag.
func probeLog(tp *testPage, tag string) string {
	tp.t.Helper()
	prefix := "log probe " + tag + " "
	tp.waitFor("probe "+tag, func(*Doc) bool { return len(tp.logs.get(prefix)) > 0 })
	return tp.logs.get(prefix)[0]
}

// TestIndexedDBPersistsAcrossRestart: IndexedDB data written with a
// persistent profile is there after the browser (page and profile)
// restarts.
func TestIndexedDBPersistsAcrossRestart(t *testing.T) {
	port, with := multiHostServer(t)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	tp := newWebPage(t, with(prof))
	tp.load("http://a.test:" + port + "/probe?tag=first")
	if got := probeLog(tp, "first"); got != "ls=null idb=undefined" {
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
	tp.load("http://a.test:" + port + "/probe?tag=second")
	if got := probeLog(tp, "second"); got != "ls=first idb=first" {
		t.Fatalf("after restart: %q", got)
	}
	if su := prof.SiteDataUsage(); len(su) != 1 || su[0].Site != "http://a.test" || su[0].Bytes <= 0 {
		t.Errorf("SiteDataUsage %+v", su)
	}
}

// TestStoragePartitioning: a frame of origin B embedded under top-level
// site A sees other localStorage and IndexedDB than B as a top-level
// page, and than B embedded under site C.
func TestStoragePartitioning(t *testing.T) {
	port, with := multiHostServer(t)
	b := "b.test:" + port
	for _, tc := range []struct {
		name string
		prof *profile.Profile
	}{{"profile", profile.OpenInMemory()}, {"no-profile", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			tp := newWebPage(t, with(tc.prof))
			steps := []struct{ url, tag, want string }{
				{"http://" + b + "/probe?tag=first", "first", "ls=null idb=undefined"},
				{"http://a.test:" + port + "/top?frame=" + b + "&tag=underA", "underA", "ls=null idb=undefined"},
				{"http://www.c.test:" + port + "/top?frame=" + b + "&tag=underC", "underC", "ls=null idb=undefined"},
				// same partition again (another host of site a.test)
				{"http://x.a.test:" + port + "/top?frame=" + b + "&tag=underA2", "underA2", "ls=underA idb=underA"},
				{"http://" + b + "/probe?tag=final", "final", "ls=first idb=first"},
			}
			for _, s := range steps {
				tp.load(s.url)
				if got := probeLog(tp, s.tag); got != s.want {
					t.Errorf("%s: %q, want %q", s.tag, got, s.want)
				}
			}
			if tc.prof != nil {
				ls := tc.prof.LocalStorageFor(profile.StorageKey{TopSite: "http://a.test", Origin: "http://" + b})
				if v, _ := ls.Get("k"); v != "underA2" {
					t.Errorf("profile partition (a.test, b) has %q", v)
				}
				if v, _ := tc.prof.LocalStorage("http://" + b).Get("k"); v != "final" {
					t.Errorf("profile first-party b has %q", v)
				}
			}
		})
	}
}

// TestStorageOpaqueOriginsDenied: sandboxed frames without
// allow-same-origin and data: documents get a SecurityError from
// indexedDB.open (and localStorage).
func TestStorageOpaqueOriginsDenied(t *testing.T) {
	port, with := multiHostServer(t)
	prof := profile.OpenInMemory()
	tp := newWebPage(t, with(prof))
	tp.load("http://a.test:" + port + "/sandboxed")
	if got := probeLog(tp, "sandboxed"); got != "ls=error SecurityError idb-throw SecurityError" {
		t.Errorf("sandboxed frame: %q", got)
	}
	tp.load("data:text/html,<p>data</p>")
	tp.Eval(`try { indexedDB.open("x"); console.log("data-idb ok") } catch (e) { console.log("data-idb " + e.name) }`)
	tp.waitFor("data: probe", func(*Doc) bool { return len(tp.logs.get("log data-idb")) > 0 })
	if got := tp.logs.get("log data-idb")[0]; got != " SecurityError" {
		t.Errorf("data: document: %q", got)
	}
	if su := prof.SiteDataUsage(); len(su) != 0 {
		t.Errorf("opaque origins stored data: %+v", su)
	}
}
