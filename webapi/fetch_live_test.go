package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// liveFetchServer serves bodies that arrive over time.
type liveFetchServer struct {
	*httptest.Server
	release chan struct{} // /gated sends its second chunk once closed
	written atomic.Int64  // /big bytes written so far
	bigDone atomic.Bool
}

func newLiveFetchServer(t *testing.T) *liveFetchServer {
	s := &liveFetchServer{release: make(chan struct{})}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flush := func() { w.(http.Flusher).Flush() }
		switch r.URL.Path {
		case "/gated":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "first")
			flush()
			select {
			case <-s.release:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, "second")
		case "/big":
			w.Header().Set("Content-Type", "application/octet-stream")
			chunk := make([]byte, 64<<10)
			for i := 0; i < 512; i++ { // 32 MiB
				n, err := w.Write(chunk)
				s.written.Add(int64(n))
				if err != nil {
					return
				}
			}
			s.bigDone.Store(true)
		case "/sized":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"s":%q}`, strings.Repeat("y", 2<<20))
		case "/truncated":
			w.Header().Set("Content-Length", "100000")
			w.Write(make([]byte, 30000))
			flush()
			time.Sleep(50 * time.Millisecond)
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
		case "/slowbody":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "head")
			flush()
			select {
			case <-time.After(5 * time.Second):
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// fetch() resolves at the headers and the body's chunks reach script as
// they arrive.
func TestFetchLiveIncremental(t *testing.T) {
	srv := newLiveFetchServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`
	  var log = [], done = false, gotFirst = false;
	  (async () => {
	    let r = await fetch("/gated");
	    log.push("resolved " + r.status);
	    let rd = r.body.getReader(), dec = new TextDecoder(), text = "";
	    for (;;) {
	      let x = await rd.read();
	      if (x.done) break;
	      text += dec.decode(x.value, {stream: true});
	      if (!gotFirst) { gotFirst = true; log.push("chunk " + text); }
	    }
	    log.push("end " + text + " " + r.bodyUsed);
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	if !e.WaitJS(5*time.Second, "gotFirst") {
		t.Fatalf("first chunk not delivered before the body ended: %s", e.String("JSON.stringify(log)"))
	}
	close(srv.release)
	waitDone(t, e)
	e.Expect(`log.join("|")`, "resolved 200|chunk first|end firstsecond true")
}

// A body nobody reads is not read far ahead of the consumer.
func TestFetchLiveBackpressure(t *testing.T) {
	srv := newLiveFetchServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`
	  var log = [], done = false, rd, total = 0;
	  (async () => {
	    let r = await fetch("/big");
	    rd = r.body.getReader();
	    let x = await rd.read();
	    total += x.value.length;
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	waitDone(t, e)
	time.Sleep(500 * time.Millisecond)
	e.RunTasks()
	if srv.bigDone.Load() || srv.written.Load() > 16<<20 {
		t.Fatalf("server wrote %d bytes while script read one chunk: no backpressure", srv.written.Load())
	}
	held, _, _, _, _ := e.W.NetBudgetUsageForTest()
	if held > 1<<20 {
		t.Errorf("%d bytes held in the budget for a stalled body", held)
	}
	// reading on drains the rest
	e.Run(`done = false; (async () => { for (;;) { let x = await rd.read(); if (x.done) break; total += x.value.length; } done = true; })();`)
	if !e.WaitJS(20*time.Second, "done") {
		t.Fatal("timeout reading the rest")
	}
	e.Expect("total", fmt.Sprint(32<<20))
}

func TestFetchLiveConsumers(t *testing.T) {
	srv := newLiveFetchServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	e.Run(`
	  var log = [], done = false;
	  (async () => {
	    let j = await (await fetch("/sized")).json();
	    log.push("json " + j.s.length);
	    let r = await fetch("/sized");
	    let c = r.clone();
	    let [a, b] = await Promise.all([r.text(), c.arrayBuffer()]);
	    log.push("clone " + a.length + " " + b.byteLength + " " + r.bodyUsed + " " + c.bodyUsed);
	    let bl = await (await fetch("/sized")).blob();
	    log.push("blob " + bl.size + " " + bl.type);
	    let r2 = await fetch("/sized");
	    try { r2.body.getReader(); await r2.text(); log.push("locked read ok"); } catch (e) { log.push("locked " + e.name); }
	    try { await (await fetch("/truncated")).arrayBuffer(); log.push("truncated ok"); } catch (e) { log.push("truncated " + e.name); }
	    let r3 = await fetch("/truncated"), rd = r3.body.getReader(), n = 0;
	    try { for (;;) { let x = await rd.read(); if (x.done) break; n += x.value.length; } log.push("stream truncated ok"); } catch (e) { log.push("stream truncated " + e.name + " " + (n > 0)); }
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	if !e.WaitJS(20*time.Second, "done") {
		t.Fatalf("timeout: %s", e.String("JSON.stringify(log)"))
	}
	n := 2<<20 + 8
	e.Expect(`log.join("|")`, fmt.Sprintf("json %d|clone %d %d true true|blob %d application/json|locked TypeError|truncated TypeError|stream truncated TypeError true", 2<<20, n, n, n))
}

// An abort after the response arrived errors the body with the reason.
func TestFetchLiveAbort(t *testing.T) {
	srv := newLiveFetchServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	defer e.W.Close()
	start := time.Now()
	e.Run(`
	  var log = [], done = false;
	  (async () => {
	    let ac = new AbortController();
	    let r = await fetch("/slowbody", {signal: ac.signal});
	    let rd = r.body.getReader();
	    let x = await rd.read();
	    log.push(new TextDecoder().decode(x.value));
	    let p = rd.read();
	    ac.abort();
	    try { await p; log.push("read ok"); } catch (e) { log.push("read " + e.name); }
	    let ac2 = new AbortController();
	    let r2 = await fetch("/slowbody", {signal: ac2.signal});
	    let tp = r2.text();
	    ac2.abort(new Error("mine"));
	    try { await tp; log.push("text ok"); } catch (e) { log.push("text " + e.message); }
	    let ac3 = new AbortController();
	    let r3 = await fetch("/slowbody", {signal: ac3.signal});
	    ac3.abort();
	    try { await r3.arrayBuffer(); log.push("later ok"); } catch (e) { log.push("later " + e.name); }
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	waitDone(t, e)
	if time.Since(start) > 3*time.Second {
		t.Errorf("aborts took %v", time.Since(start))
	}
	e.Expect(`log.join("|")`, "head|read AbortError|text mine|later AbortError")
	// the aborted requests leave the scheduler
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, _, inflight, _, _ := e.W.NetBudgetUsageForTest()
		if inflight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d requests still in flight", inflight)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
