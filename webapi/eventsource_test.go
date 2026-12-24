package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sseServer serves event streams for the EventSource tests.
type sseServer struct {
	*httptest.Server
	mu    sync.Mutex
	conns map[string]int    // connections per path
	hdrs  map[string]string // last request's headers per path (Accept|Cache-Control|Last-Event-ID|Origin|Cookie)
	// active counts /basic2 handlers in progress
	active atomic.Int32
}

func (s *sseServer) hdr(p string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hdrs[p]
}

func (s *sseServer) count(p string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[p]
}

func newSSEServer(t *testing.T) *sseServer {
	s := &sseServer{conns: map[string]int{}, hdrs: map[string]string{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.conns[r.URL.Path]++
		n := s.conns[r.URL.Path]
		s.hdrs[r.URL.Path] = strings.Join([]string{r.Header.Get("Accept"), r.Header.Get("Cache-Control"),
			r.Header.Get("Last-Event-ID"), r.Header.Get("Origin"), r.Header.Get("Cookie")}, "|")
		s.mu.Unlock()
		flush := func() { w.(http.Flusher).Flush() }
		sse := func() {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-store")
		}
		switch r.URL.Path {
		case "/basic":
			sse()
			if n == 1 {
				fmt.Fprint(w, "\xef\xbb\xbf: comment\nretry: 1\n\ndata: one\n\nevent: named\ndata: two\r\ndata: lines\r\n\r\nid: 42\ndata: three\n\nid: a\x00b\ndata: four\r\r")
				flush()
				return // the end of the stream: reconnect
			}
			fmt.Fprintf(w, "data: again %s\n\n", r.Header.Get("Last-Event-ID"))
			flush()
			<-r.Context().Done()
		case "/split":
			// one event split across chunks and delays
			sse()
			w.WriteHeader(200)
			flush()
			for _, part := range []string{"da", "ta: sp", "lit\r", "\n", "\n"} {
				time.Sleep(30 * time.Millisecond)
				fmt.Fprint(w, part)
				flush()
			}
			<-r.Context().Done()
		case "/404":
			w.WriteHeader(404)
		case "/204":
			sse()
			w.WriteHeader(204)
		case "/plain":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "data: x\n\n")
		case "/latin1":
			w.Header().Set("Content-Type", "text/event-stream; charset=iso-8859-1")
			fmt.Fprint(w, "data: x\n\n")
		case "/redirect":
			http.Redirect(w, r, "/basic2", http.StatusFound)
		case "/basic2":
			s.active.Add(1)
			defer s.active.Add(-1)
			sse()
			fmt.Fprint(w, "data: redirected\n\n")
			flush()
			<-r.Context().Done()
		case "/cors":
			sse()
			w.Header().Set("Access-Control-Allow-Origin", "*")
			fmt.Fprint(w, "data: cors\n\n")
			flush()
			<-r.Context().Done()
		case "/cors-creds":
			sse()
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			fmt.Fprint(w, "data: creds\n\n")
			flush()
			<-r.Context().Done()
		case "/nocors":
			sse()
			fmt.Fprint(w, "data: secret\n\n")
		case "/long":
			// an endless line: the connection fails (no reconnection)
			sse()
			fmt.Fprint(w, "data: ")
			chunk := strings.Repeat("x", 64<<10)
			for i := 0; i < 200; i++ {
				if _, err := fmt.Fprint(w, chunk); err != nil {
					return
				}
			}
		case "/drop":
			// network error mid-stream: reconnect
			sse()
			if n == 1 {
				w.Header().Set("Content-Length", "1000")
				fmt.Fprint(w, "id: 9\ndata: before\n\n")
				flush()
				if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
					c.Close()
				}
				return
			}
			fmt.Fprintf(w, "data: after %s\n\n", r.Header.Get("Last-Event-ID"))
			flush()
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestEventSourceBasic(t *testing.T) {
	srv := newSSEServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`
	  var log = [], done = false;
	  var es = new EventSource("/basic");
	  log.push("ctor " + es.readyState + " " + es.url.replace(location.origin, "") + " " + es.withCredentials);
	  es.onopen = e => log.push("open " + es.readyState + " " + e.constructor.name);
	  es.onmessage = e => {
	    log.push("message " + JSON.stringify(e.data) + " id=" + e.lastEventId + " origin=" + (e.origin === location.origin) + " " + e.constructor.name);
	    if (e.data.startsWith("again")) { es.close(); log.push("closed " + es.readyState); done = true; }
	  };
	  es.addEventListener("named", e => log.push("named " + JSON.stringify(e.data)));
	  es.onerror = e => log.push("error " + es.readyState);
	  log.push([EventSource.CONNECTING, EventSource.OPEN, EventSource.CLOSED, es.CONNECTING, es.OPEN, es.CLOSED].join());
	`)
	waitDone(t, e)
	e.Expect(`log.join("\n")`, strings.Join([]string{
		"ctor 0 /basic false",
		"0,1,2,0,1,2",
		"open 1 Event",
		`message "one" id= origin=true MessageEvent`,
		`named "two\nlines"`,
		`message "three" id=42 origin=true MessageEvent`,
		`message "four" id=42 origin=true MessageEvent`,
		"error 0",
		"open 1 Event",
		`message "again 42" id=42 origin=true MessageEvent`,
		"closed 2",
	}, "\n"))
	if h := srv.hdr("/basic"); !strings.HasPrefix(h, "text/event-stream|no-cache|42|") {
		t.Errorf("request headers %q", h)
	}
	// no reconnection after close()
	time.Sleep(300 * time.Millisecond)
	if n := srv.count("/basic"); n != 2 {
		t.Errorf("%d connections, want 2", n)
	}
}

func TestEventSourceFailures(t *testing.T) {
	srv := newSSEServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`
	  var log = {}, pending = 0, done = false;
	  function probe(u) {
	    pending++;
	    var es = new EventSource(u), out = [];
	    log[u] = out;
	    es.onopen = () => out.push("open");
	    es.onmessage = e => out.push("msg:" + e.data);
	    es.onerror = () => { out.push("error " + es.readyState); if (es.readyState === 2 && --pending === 0) done = true; };
	  }
	  ["/404", "/204", "/plain", "/latin1", "/long"].forEach(probe);
	  try { new EventSource("http://[bad"); } catch (e) { log.bad = e.name; }
	  try { new EventSource(); } catch (e) { log.noarg = e.name; }
	  try { new EventSource("/x", 5); } catch (e) { log.badinit = e.name; }
	`)
	if !e.WaitJS(10*time.Second, "done") {
		t.Fatalf("timeout: %s", e.String("JSON.stringify(log)"))
	}
	e.Expect(`JSON.stringify(log)`, `{"/404":["error 2"],"/204":["error 2"],"/plain":["error 2"],"/latin1":["error 2"],"/long":["open","error 2"],"bad":"SyntaxError","noarg":"TypeError","badinit":"TypeError"}`)
	time.Sleep(400 * time.Millisecond)
	for _, p := range []string{"/404", "/204", "/plain", "/long"} {
		if n := srv.count(p); n != 1 {
			t.Errorf("%s: %d connections, want 1 (no reconnection after a failure)", p, n)
		}
	}
}

func TestEventSourceSplitRedirectReconnect(t *testing.T) {
	srv := newSSEServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`
	  var log = [], done = false, n = 0;
	  function track(u, last) {
	    var es = new EventSource(u);
	    es.onmessage = e => { log.push(u + " " + e.data + " " + e.lastEventId); if (!last || e.data.startsWith(last)) { es.close(); if (++n === 3) done = true; } };
	    es.onerror = () => log.push(u + " error " + es.readyState);
	  }
	  track("/split"); track("/redirect", "redirected"); track("/drop", "after");
	`)
	waitDone(t, e)
	got := e.String(`log.sort().join("\n")`)
	want := strings.Join([]string{
		"/drop after 9 9",
		"/drop before 9",
		"/drop error 0",
		"/redirect redirected ",
		"/split split ",
	}, "\n")
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEventSourceCORS(t *testing.T) {
	same := newSSEServer(t)
	other := newSSEServer(t)
	e := netEnv(t, same.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(fmt.Sprintf(`var O = %q;`, other.URL) + `
	  var log = {}, pending = 3, done = false;
	  function probe(k, u, init) {
	    var es = new EventSource(u, init), out = [];
	    log[k] = out;
	    es.onmessage = e => { out.push(e.data + " " + (e.origin === O)); es.close(); if (--pending === 0) done = true; };
	    es.onerror = () => { out.push("error " + es.readyState); if (es.readyState === 2 && --pending === 0) done = true; };
	  }
	  probe("star", O + "/cors");
	  probe("deny", O + "/nocors");
	  probe("creds", O + "/cors-creds", {withCredentials: true});
	`)
	waitDone(t, e)
	e.Expect(`JSON.stringify(log)`, `{"star":["cors true"],"deny":["error 2"],"creds":["creds true"]}`)
	if h := other.hdr("/cors"); !strings.Contains(h, "|"+same.URL+"|") {
		t.Errorf("cross-origin request headers %q: want Origin %s", h, same.URL)
	}
}

// Closing the window ends the connection.
func TestEventSourceWindowClose(t *testing.T) {
	srv := newSSEServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`var got = false; var es = new EventSource("/basic2"); es.onmessage = () => got = true;`)
	if !e.WaitJS(5*time.Second, "got") {
		t.Fatal("no message")
	}
	if srv.active.Load() != 1 {
		t.Fatalf("%d active streams", srv.active.Load())
	}
	e.W.Close()
	deadline := time.Now().Add(3 * time.Second)
	for srv.active.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if srv.active.Load() > 0 {
		t.Error("the stream stayed connected after Window.Close")
	}
}
