//go:build js && wasm

package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall/js"
	"time"
)

// Network is the browser's network inside a web page (netload's dial
// override): in-page HTTP servers first (Sites: embedded pages under
// reserved names; the hosting page's own http origin through fetch()),
// then the WebSocket relay if one is configured.
type Network struct {
	// Sites serves http://<name>/ for each name (host:port, port 80
	// for plain http). Use names under .test, which HTTPS-Only exempts.
	Sites map[string]http.Handler
	// SameOrigin serves the hosting page's origin (when it is http) with
	// fetch(): same-origin requests only, so no relay is needed.
	SameOrigin bool
	// Relay is the WebSocket relay for everything else (nil: none).
	Relay *Proxy
}

// ErrNoNetwork is returned for hosts neither served in the page nor
// reachable without a relay.
var ErrNoNetwork = errors.New("web: no network (start cmd/wsproxy and set browserGo.proxy in the page)")

// DialContext implements netload.DialFunc.
func (n *Network) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host := strings.ToLower(addr)
	if h, ok := n.Sites[host]; ok {
		return servePipe(h), nil
	}
	if n.SameOrigin {
		if o, ok := pageOrigin(); ok && host == o.hostPort {
			return servePipe(fetchHandler{origin: o.origin}), nil
		}
	}
	if n.Relay != nil {
		return n.Relay.DialContext(ctx, network, addr)
	}
	return nil, &net.OpError{Op: "dial", Net: network, Addr: wsAddr(addr), Err: ErrNoNetwork}
}

type origin struct{ origin, hostPort string }

// pageOrigin is location's origin when it is http(s) and the host:port
// form the dialer sees for it; https origins are excluded (TLS to the
// page's own server would need its certificate in the module).
func pageOrigin() (origin, bool) {
	loc := js.Global().Get("location")
	if !loc.Truthy() || loc.Get("protocol").String() != "http:" {
		return origin{}, false
	}
	hp := strings.ToLower(loc.Get("host").String())
	if !strings.Contains(hp, ":") || strings.HasSuffix(hp, "]") {
		hp += ":80"
	}
	return origin{origin: loc.Get("origin").String(), hostPort: hp}, true
}

// servePipe returns the client end of an in-memory connection whose
// server end is served by h (one connection, keep-alive included).
func servePipe(h http.Handler) net.Conn {
	cli, srv := net.Pipe()
	l := &oneListener{c: srv, done: make(chan struct{})}
	s := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		ConnState: func(_ net.Conn, st http.ConnState) {
			if st == http.StateClosed || st == http.StateHijacked {
				l.Close()
			}
		}}
	go s.Serve(l)
	return cli
}

// oneListener hands out a single connection, then blocks until closed.
type oneListener struct {
	mu   sync.Mutex
	c    net.Conn
	done chan struct{}
	shut bool
}

func (l *oneListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	c := l.c
	l.c = nil
	l.mu.Unlock()
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.shut {
		l.shut = true
		close(l.done)
	}
	return nil
}

func (l *oneListener) Addr() net.Addr { return wsAddr("in-page") }

// maxFetchBody caps a same-origin response body read through fetch().
const maxFetchBody = 256 << 20

// fetchHandler answers requests for the page's own origin with fetch().
type fetchHandler struct{ origin string }

func (f fetchHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	init := js.Global().Get("Object").New()
	init.Set("method", r.Method)
	init.Set("credentials", "same-origin")
	init.Set("redirect", "manual")
	hdr := js.Global().Get("Headers").New()
	for k, vs := range r.Header {
		switch strings.ToLower(k) {
		case "cookie", "host", "connection", "accept-encoding", "user-agent", "content-length":
			continue // forbidden or the page browser's own
		}
		for _, v := range vs {
			hdr.Call("append", k, v)
		}
	}
	init.Set("headers", hdr)
	if r.Body != nil && r.Method != "GET" && r.Method != "HEAD" {
		b, err := io.ReadAll(io.LimitReader(r.Body, maxFetchBody))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		arr := js.Global().Get("Uint8Array").New(len(b))
		js.CopyBytesToJS(arr, b)
		init.Set("body", arr)
	}
	resp, err := await(js.Global().Call("fetch", f.origin+r.URL.RequestURI(), init), 60*time.Second)
	if err != nil {
		http.Error(w, "fetch: "+err.Error(), http.StatusBadGateway)
		return
	}
	if resp.Get("type").String() == "opaqueredirect" {
		// redirect: manual hides the target; follow it in the page
		// browser by asking again with redirect: follow
		init.Set("redirect", "follow")
		if resp, err = await(js.Global().Call("fetch", f.origin+r.URL.RequestURI(), init), 60*time.Second); err != nil {
			http.Error(w, "fetch: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	it := resp.Get("headers").Call("entries")
	for i := 0; i < 1000; i++ {
		e := it.Call("next")
		if e.Get("done").Bool() {
			break
		}
		kv := e.Get("value")
		k := kv.Index(0).String()
		switch strings.ToLower(k) {
		case "content-encoding", "content-length", "transfer-encoding", "connection":
			continue // fetch() decoded the body
		}
		w.Header().Add(k, kv.Index(1).String())
	}
	buf, err := await(resp.Call("arrayBuffer"), 60*time.Second)
	if err != nil {
		http.Error(w, "fetch body: "+err.Error(), http.StatusBadGateway)
		return
	}
	arr := js.Global().Get("Uint8Array").New(buf)
	n := arr.Get("length").Int()
	if n > maxFetchBody {
		http.Error(w, "fetch body too large", http.StatusBadGateway)
		return
	}
	b := make([]byte, n)
	js.CopyBytesToGo(b, arr)
	st := resp.Get("status").Int()
	if st < 200 || st > 999 {
		st = http.StatusBadGateway
	}
	w.WriteHeader(st)
	io.Copy(w, bytes.NewReader(b))
}
