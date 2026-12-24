package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/profile"
)

// Closing a page fires pagehide, visibilitychange and unload (closeunload.go):
// what they store is kept, beacons go out, navigations and pop-ups from
// them do not happen, and a handler that never returns is cut short.

type unloadServer struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	beacon chan string
}

func newUnloadServer(t *testing.T, page string) *unloadServer {
	s := &unloadServer{beacon: make(chan string, 4)}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		if r.URL.Path == "/beacon" {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<10))
			s.beacon <- string(b)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, page)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *unloadServer) requested(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.paths {
		if p == path {
			return true
		}
	}
	return false
}

const unloadPage = `<!doctype html><body>p<script>
var order = [];
function rec(x) { order.push(x); localStorage.setItem("order", order.join(",")) }
addEventListener("pagehide", function(e) { rec("pagehide:" + e.persisted) });
document.addEventListener("visibilitychange", function() { rec("visibilitychange:" + document.visibilityState) });
addEventListener("unload", function() {
  rec("unload");
  navigator.sendBeacon("/beacon", "bye");
  localStorage.setItem("open", String(window.open("/popup")));
  location.href = "/nav";
  rec("after-nav");
});
</script>`

func TestCloseFiresUnloadEvents(t *testing.T) {
	s := newUnloadServer(t, unloadPage)
	prof := profile.OpenInMemory()
	opened := false
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.OnNewTab = func(NewTabRequest) { opened = true }
	})
	tp.load(s.URL + "/p")
	tp.Close()
	st := prof.LocalStorage(strings.TrimSuffix(s.URL, "/"))
	got, _ := st.Get("order")
	want := "visibilitychange:hidden,pagehide:false,unload,after-nav"
	if got != want && got != strings.Replace(want, "visibilitychange:hidden,", "", 1) {
		t.Fatalf("events on close = %q, want %q", got, want)
	}
	if v, _ := st.Get("open"); v != "null" || opened {
		t.Errorf("window.open from unload: %q (opened %v)", v, opened)
	}
	select {
	case b := <-s.beacon:
		if b != "bye" {
			t.Errorf("beacon body %q", b)
		}
	case <-time.After(5 * time.Second):
		t.Error("the beacon sent from unload never arrived")
	}
	time.Sleep(200 * time.Millisecond)
	if s.requested("/nav") || s.requested("/popup") {
		t.Error("a closing page navigated or opened a window")
	}
}

// TestCloseUnloadVisibleOrder: a visible page that closes becomes
// hidden (visibilitychange) before pagehide and unload, as in Chrome.
func TestCloseUnloadVisibleOrder(t *testing.T) {
	s := newUnloadServer(t, unloadPage)
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof))
	tp.load(s.URL + "/p")
	tp.SetVisible(true)
	tp.idle()
	tp.Close()
	got, _ := prof.LocalStorage(strings.TrimSuffix(s.URL, "/")).Get("order")
	if !strings.HasPrefix(got, "visibilitychange:hidden,pagehide:false,unload") {
		t.Fatalf("events on close = %q", got)
	}
}

// TestCloseUnloadBounded: an unload handler that never returns delays
// Close by about closeUnloadBudget, no more.
func TestCloseUnloadBounded(t *testing.T) {
	s := newUnloadServer(t, `<!doctype html><body>p<script>
addEventListener("unload", function() { localStorage.setItem("began", "1"); for (;;) {} });
</script>`)
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof))
	tp.load(s.URL + "/p")
	start := time.Now()
	tp.Close()
	if d := time.Since(start); d > closeUnloadBudget+3*time.Second {
		t.Errorf("Close took %v", d)
	}
	if v, _ := prof.LocalStorage(strings.TrimSuffix(s.URL, "/")).Get("began"); v != "1" {
		t.Error("the unload handler did not run")
	}
}
