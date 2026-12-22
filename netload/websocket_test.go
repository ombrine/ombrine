package netload

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// wsTestServer answers WebSocket handshakes; the path selects the
// response.
func wsTestServer(t *testing.T, tlsSrv bool) *httptest.Server {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", 500)
			return
		}
		c, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		accept := WebSocketAccept(key)
		head := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
		switch r.URL.Path {
		case "/ok":
			head += "Sec-WebSocket-Accept: " + accept + "\r\n"
			if p := r.Header.Get("Sec-WebSocket-Protocol"); p != "" {
				head += "Sec-WebSocket-Protocol: " + strings.TrimSpace(strings.Split(p, ",")[0]) + "\r\n"
			}
			head += "X-Origin: " + r.Header.Get("Origin") + "\r\nX-Cookie: " + r.Header.Get("Cookie") + "\r\n"
			head += "Set-Cookie: ws=1; Path=/\r\n\r\nHELLO"
		case "/longline":
			head += "Sec-WebSocket-Accept: " + accept + "\r\nX-Long: " + strings.Repeat("a", 9000) + "\r\n\r\n"
		case "/huge":
			for i := 0; i < 50; i++ {
				head += "X-Big: " + strings.Repeat("b", 7000) + "\r\n"
			}
			head += "Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
		case "/endless":
			brw.WriteString(head)
			for i := 0; i < 100000; i++ {
				if _, err := brw.WriteString("X-More: " + strings.Repeat("c", 100) + "\r\n"); err != nil {
					return
				}
			}
			brw.Flush()
			return
		case "/badaccept":
			head += "Sec-WebSocket-Accept: AAAA\r\n\r\n"
		case "/proto":
			head += "Sec-WebSocket-Accept: " + accept + "\r\nSec-WebSocket-Protocol: other\r\n\r\n"
		case "/status":
			head = "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n"
		}
		brw.WriteString(head)
		brw.Flush()
		time.Sleep(200 * time.Millisecond)
	})
	var srv *httptest.Server
	if tlsSrv {
		srv = httptest.NewTLSServer(h)
	} else {
		srv = httptest.NewServer(h)
	}
	t.Cleanup(srv.Close)
	return srv
}

func wsURL(srv *httptest.Server, path string) *url.URL {
	u, _ := url.Parse(srv.URL + path)
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	return u
}

func TestDialWebSocket(t *testing.T) {
	srv := wsTestServer(t, false)
	page := mustURL(t, srv.URL+"/page")
	l := NewLoader()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wc, err := l.DialWebSocket(ctx, WebSocketRequest{URL: wsURL(srv, "/ok"), Initiator: page, Origin: srv.URL, Protocols: []string{"chat", "x"}})
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Conn.Close()
	if wc.Protocol != "chat" || wc.Header.Get("X-Origin") != srv.URL {
		t.Errorf("protocol %q origin %q", wc.Protocol, wc.Header.Get("X-Origin"))
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(wc.Reader, b); err != nil || string(b) != "HELLO" {
		t.Errorf("data after the handshake: %q %v", b, err)
	}
	// The cookie set by the handshake is sent on the next one.
	wc2, err := l.DialWebSocket(ctx, WebSocketRequest{URL: wsURL(srv, "/ok"), Initiator: page, Origin: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	wc2.Conn.Close()
	if got := wc2.Header.Get("X-Cookie"); got != "ws=1" {
		t.Errorf("cookie on second handshake: %q", got)
	}
	for _, path := range []string{"/longline", "/huge", "/endless", "/badaccept", "/proto", "/status"} {
		_, err := l.DialWebSocket(ctx, WebSocketRequest{URL: wsURL(srv, path), Initiator: page, Origin: srv.URL, Protocols: []string{"chat"}})
		if !errors.Is(err, ErrWebSocketHandshake) {
			t.Errorf("%s: err = %v, want ErrWebSocketHandshake", path, err)
		}
	}
}

// WebSocket connections follow the same network policy as fetches.
func TestDialWebSocketPolicy(t *testing.T) {
	srv := wsTestServer(t, false)
	port := mustURL(t, srv.URL).Port()
	l := NewLoader()
	l.LookupIP = lookupTo(map[string]string{"intranet.test": "127.0.0.1", "md.test": "169.254.169.254"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cases := []struct {
		name      string
		u         string
		initiator string
		want      error
	}{
		{"public page to loopback", wsURL(srv, "/ok").String(), "https://public.example/", ErrLocalNetworkAccess},
		{"public page to a name resolving to loopback", "ws://intranet.test:" + port + "/ok", "http://public.example/", ErrLocalNetworkAccess},
		{"no document", wsURL(srv, "/ok").String(), "", ErrLocalNetworkAccess},
		{"private page to loopback", wsURL(srv, "/ok").String(), "http://10.0.0.5/", ErrLocalNetworkAccess},
		{"metadata", "ws://md.test/", srv.URL, ErrCloudMetadata},
		{"bad port", "ws://127.0.0.1:6667/", srv.URL, ErrBadPort},
		{"mixed content", "ws://intranet.test:" + port + "/ok", "https://secure.example/", ErrMixedContent},
		{"loopback page", wsURL(srv, "/ok").String(), srv.URL + "/", nil},
	}
	for _, c := range cases {
		wr := WebSocketRequest{URL: mustURL(t, c.u)}
		if c.initiator != "" {
			wr.Initiator = mustURL(t, c.initiator)
		}
		wc, err := l.DialWebSocket(ctx, wr)
		if wc != nil {
			wc.Conn.Close()
		}
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	// A cancelled context ends the handshake promptly.
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(time.Second) }))
	defer stall.Close()
	cctx, ccancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer ccancel()
	start := time.Now()
	if _, err := l.DialWebSocket(cctx, WebSocketRequest{URL: wsURL(stall, "/"), Initiator: mustURL(t, stall.URL)}); err == nil {
		t.Error("stalled handshake succeeded")
	}
	if time.Since(start) > 900*time.Millisecond {
		t.Errorf("handshake not bounded by the context: %v", time.Since(start))
	}
}

// wss: with the supplied client's TLS configuration, and connections
// through the loader's HTTP proxy (CONNECT tunnel).
func TestDialWebSocketTLSAndProxy(t *testing.T) {
	srv := wsTestServer(t, true)
	var connects atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" {
			http.Error(w, "CONNECT only", 405)
			return
		}
		connects.Add(1)
		up, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		c, brw, _ := w.(http.Hijacker).Hijack()
		brw.WriteString("HTTP/1.1 200 Connection established\r\n\r\n")
		brw.Flush()
		go func() { io.Copy(up, brw); up.Close() }()
		io.Copy(c, up)
		c.Close()
	}))
	defer proxy.Close()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(mustURL(t, proxy.URL))
	l := &Loader{Client: &http.Client{Transport: tr}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wc, err := l.DialWebSocket(ctx, WebSocketRequest{URL: wsURL(srv, "/ok"), Initiator: mustURL(t, srv.URL), Origin: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Conn.Close()
	br := bufio.NewReader(wc.Reader)
	b := make([]byte, 5)
	if _, err := io.ReadFull(br, b); err != nil || string(b) != "HELLO" {
		t.Errorf("wss data: %q %v", b, err)
	}
	if connects.Load() != 1 {
		t.Errorf("proxy saw %d CONNECTs, want 1", connects.Load())
	}
}
