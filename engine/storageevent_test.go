package engine

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

// seListener is a page that logs the storage events it gets as
// "ev <tag> key|oldValue|newValue|url path|L or S".
const seListener = `<!doctype html><title>listen</title><script>
var tag = new URLSearchParams(location.search).get("tag");
function show(v) { return v === null ? "null" : v }
addEventListener("storage", function(e) {
  if (e.key && e.key.indexOf("flood") == 0) { window.flood = (window.flood || 0) + 1; return }
  console.log("ev " + tag + " " + [show(e.key), show(e.oldValue), show(e.newValue), e.url.replace(/^https?:\/\/[^\/]*/, ""),
    e.storageArea === localStorage ? "L" : e.storageArea === sessionStorage ? "S" : "?",
    e.bubbles, e.cancelable, e.isTrusted, e instanceof StorageEvent].join("|"));
});
console.log("ready " + tag);
</script>%s`

// seServer serves seListener at /listen and, at /frames?tag=T&frame=H,
// the listener embedding H's /listen?tag=T-f (H "" = same origin),
// under any host name.
func seServer(t *testing.T) (port string, with func(*profile.Profile) func(*Config)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		q := r.URL.Query()
		switch r.URL.Path {
		case "/listen":
			w.Write([]byte(strings.Replace(seListener, "%s", "", 1)))
		case "/frames":
			src := "/listen?tag=" + q.Get("tag") + "-f"
			if h := q.Get("frame"); h != "" {
				src = "http://" + h + src
			}
			w.Write([]byte(strings.Replace(seListener, "%s", `<iframe id=f src="`+src+`"></iframe>`, 1)))
		case "/other":
			w.Write([]byte(`<!doctype html><title>other</title><p>other`))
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

// seOpen opens a page on u and waits for its listeners (and its frame's,
// if frameTag is set).
func seOpen(t *testing.T, mod func(*Config), u, tag, frameTag string) *testPage {
	t.Helper()
	tp := newWebPage(t, mod)
	tp.load(u)
	tp.waitFor("ready "+tag, func(*Doc) bool { return tp.logs.has("log ready " + tag) })
	if frameTag != "" {
		tp.waitFor("ready "+frameTag, func(*Doc) bool { return tp.logs.has("log ready " + frameTag) })
	}
	return tp
}

func seEvents(tp *testPage, tag string) []string { return tp.logs.get("log ev " + tag + " ") }

// seWait waits until tp logged n events for tag and returns them.
func seWait(t *testing.T, tp *testPage, tag string, n int) []string {
	t.Helper()
	tp.waitFor("storage events of "+tag, func(*Doc) bool { return len(seEvents(tp, tag)) >= n })
	return seEvents(tp, tag)
}

// TestStorageEventSameOriginPages: a localStorage change in one page
// reaches the other same-origin pages of the profile as a StorageEvent
// (setItem, the same value again: nothing, removeItem of a missing key:
// nothing, removeItem, clear, named properties), never the changing
// page, a page of another origin, another profile (private window or
// container), or a page without a profile; a sessionStorage change stays
// in its tab.
func TestStorageEventSameOriginPages(t *testing.T) {
	port, with := seServer(t)
	a := "http://a.test:" + port
	prof := profile.OpenInMemory()
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	defer priv.Close()
	root, err := profile.Open(profile.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	work, err := root.Containers().Open("work")
	if err != nil {
		t.Fatal(err)
	}

	src := seOpen(t, with(prof), a+"/listen?tag=src", "src", "")
	same := seOpen(t, with(prof), a+"/listen?tag=same", "same", "")
	other := seOpen(t, with(prof), "http://b.test:"+port+"/listen?tag=other", "other", "")
	sub := seOpen(t, with(prof), "http://www.a.test:"+port+"/listen?tag=sub", "sub", "")
	private := seOpen(t, with(priv), a+"/listen?tag=private", "private", "")
	ctr := seOpen(t, with(work), a+"/listen?tag=ctr", "ctr", "")
	noProf := seOpen(t, with(nil), a+"/listen?tag=noprof", "noprof", "")

	src.Eval(`localStorage.setItem("k", "v1"); localStorage.setItem("k", "v1"); localStorage.k = 2;
		localStorage.removeItem("missing"); localStorage.removeItem("k"); localStorage.setItem("j", "x");
		history.replaceState(null, "", "/listen?tag=src&moved"); localStorage.clear(); localStorage.clear();
		sessionStorage.setItem("s", "1"); localStorage.setItem("end", "1"); delete localStorage.end`)
	got := seWait(t, same, "same", 7)
	want := []string{
		"k|null|v1|/listen?tag=src|L|false|false|true|true",
		"k|v1|2|/listen?tag=src|L|false|false|true|true",
		"k|2|null|/listen?tag=src|L|false|false|true|true",
		"j|null|x|/listen?tag=src|L|false|false|true|true",
		"null|null|null|/listen?tag=src&moved|L|false|false|true|true",
		"end|null|1|/listen?tag=src&moved|L|false|false|true|true",
		"end|1|null|/listen?tag=src&moved|L|false|false|true|true",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("same-origin page got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	time.Sleep(200 * time.Millisecond) // deliveries are queued in order: the others had time too
	for _, x := range []struct {
		tp  *testPage
		tag string
	}{{src, "src"}, {other, "other"}, {sub, "sub"}, {private, "private"}, {ctr, "ctr"}, {noProf, "noprof"}} {
		if ev := seEvents(x.tp, x.tag); len(ev) != 0 {
			t.Errorf("%s got %q", x.tag, ev)
		}
	}

	// the private window and the container share nothing with the
	// regular profile, but their own pages do get each other's events
	private2 := seOpen(t, with(priv), a+"/listen?tag=private2", "private2", "")
	private.Eval(`localStorage.setItem("p", "1")`)
	if got := seWait(t, private2, "private2", 1); got[0] != "p|null|1|/listen?tag=private|L|false|false|true|true" {
		t.Errorf("private window: %q", got)
	}
	ctr2 := seOpen(t, with(work), a+"/listen?tag=ctr2", "ctr2", "")
	ctr.Eval(`localStorage.setItem("c", "1")`)
	if got := seWait(t, ctr2, "ctr2", 1); got[0] != "c|null|1|/listen?tag=ctr|L|false|false|true|true" {
		t.Errorf("container: %q", got)
	}
	time.Sleep(100 * time.Millisecond)
	if ev := seEvents(same, "same"); len(ev) != 7 {
		t.Errorf("regular page got private or container events: %q", ev[7:])
	}
}

// TestStorageEventFrames: same-origin frames of one tab get each other's
// localStorage and sessionStorage events; a cross-origin frame (its own
// partitioned area) gets none.
func TestStorageEventFrames(t *testing.T) {
	port, with := seServer(t)
	a := "http://a.test:" + port
	for _, tc := range []struct {
		name string
		prof *profile.Profile
	}{{"profile", profile.OpenInMemory()}, {"no-profile", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			tp := seOpen(t, with(tc.prof), a+"/frames?tag=top", "top", "top-f")
			tp.Eval(`localStorage.setItem("a", "1"); sessionStorage.setItem("b", "2")`)
			if got := strings.Join(seWait(t, tp, "top-f", 2), "\n"); got != "a|null|1|/frames?tag=top|L|false|false|true|true\nb|null|2|/frames?tag=top|S|false|false|true|true" {
				t.Errorf("frame got\n%s", got)
			}
			tp.Eval(`document.getElementById("f").contentWindow.eval('sessionStorage.removeItem("b"); localStorage.clear()')`)
			if got := strings.Join(seWait(t, tp, "top", 2), "\n"); got != "b|2|null|/listen?tag=top-f|S|false|false|true|true\nnull|null|null|/listen?tag=top-f|L|false|false|true|true" {
				t.Errorf("top got\n%s", got)
			}
			if ev := seEvents(tp, "top-f"); len(ev) != 2 {
				t.Errorf("the frame got its own changes: %q", ev)
			}

			x := seOpen(t, with(tc.prof), a+"/frames?tag=x&frame=b.test:"+port, "x", "x-f")
			x.Eval(`localStorage.setItem("c", "1"); sessionStorage.setItem("c", "1")`)
			// the same-origin page of the profile hears it, the frame not
			if tc.prof != nil {
				seWait(t, tp, "top", 3)
			}
			time.Sleep(150 * time.Millisecond)
			if ev := seEvents(x, "x-f"); len(ev) != 0 {
				t.Errorf("cross-origin frame got %q", ev)
			}
		})
	}
}

// TestStorageEventFloodCapped: a page writing in a loop while another
// page's loop is busy queues at most maxQueuedStorageEvents (webapi)
// events there; the rest are dropped, and later events flow again.
func TestStorageEventFloodCapped(t *testing.T) {
	port, with := seServer(t)
	a := "http://a.test:" + port
	prof := profile.OpenInMemory()
	src := seOpen(t, with(prof), a+"/listen?tag=src", "src", "")
	dst := seOpen(t, with(prof), a+"/listen?tag=dst", "dst", "")
	// dst's loop is held (not by script: same-site windows share an
	// agent, so a busy script there would hold src back too)
	held, release := make(chan struct{}), make(chan struct{})
	go dst.Do(context.Background(), func(*Doc) { close(held); <-release })
	<-held
	src.Eval(`for (var i = 0; i < 5000; i++) localStorage.setItem("flood" + (i % 7), String(i)); console.log("flooded")`)
	src.waitFor("flooded", func(*Doc) bool { return src.logs.has("log flooded") })
	close(release)
	// the queued events run in their own task source: poll until they
	// are all in (task sources need not run in posting order)
	got := ""
	for deadline := time.Now().Add(testTimeout); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = evalJS(dst, `window.flood || 0`); got == "1000" {
			break
		}
	}
	time.Sleep(100 * time.Millisecond)
	if got = evalJS(dst, `window.flood || 0`); got != "1000" {
		t.Errorf("events delivered to the busy page: %s, want the cap (1000)", got)
	}
	src.Eval(`localStorage.setItem("after", "1")`)
	if got := seWait(t, dst, "dst", 1); got[0] != "after|null|1|/listen?tag=src|L|false|false|true|true" {
		t.Errorf("after the flood: %q", got)
	}
}

// TestStorageEventNotToBFCache: a page in the back/forward cache gets no
// storage event (Chromium), not even after it is restored; it gets the
// later ones.
func TestStorageEventNotToBFCache(t *testing.T) {
	port, with := seServer(t)
	a := "http://a.test:" + port
	prof := profile.OpenInMemory()
	src := seOpen(t, with(prof), a+"/listen?tag=src", "src", "")
	cached := seOpen(t, with(prof), a+"/listen?tag=cached", "cached", "")
	cached.load(a + "/other")
	if n := bfLen(cached); n != 1 {
		t.Fatalf("bfcache entries: %d, want 1", n)
	}
	src.Eval(`localStorage.setItem("while", "cached")`)
	time.Sleep(200 * time.Millisecond)
	cached.goBackTo("/listen?tag=cached")
	src.Eval(`localStorage.setItem("after", "restore")`)
	if got := seWait(t, cached, "cached", 1); len(got) != 1 || got[0] != "after|null|restore|/listen?tag=src|L|false|false|true|true" {
		t.Errorf("restored page got %q", got)
	}
}
