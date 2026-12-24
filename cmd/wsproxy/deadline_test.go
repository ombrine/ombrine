package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

type auditShortDeadline struct{ net.Conn }

func (c auditShortDeadline) SetReadDeadline(time.Time) error {
	return c.Conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
}

func TestFinalAuditRelayBlockedWrite(t *testing.T) {
	src, peer := net.Pipe()
	dst, sink := net.Pipe()
	defer src.Close()
	defer peer.Close()
	defer dst.Close()
	defer sink.Close()
	done := make(chan struct{})
	go func() {
		pipe(dst, src, auditShortDeadline{src})
		close(done)
	}()
	if _, err := peer.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(150 * time.Millisecond):
		t.Error("expired read deadline does not bound blocked destination write")
	}
	dst.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanup failed")
	}
}

func waitActiveZero(t *testing.T, r *relay, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if r.active.Load() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("active slots = %d after %v, want 0", r.active.Load(), timeout)
}

func dialWS(t *testing.T, srvURL, query, token string) (*websocket.Conn, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/dial?" + query
	cfg, err := websocket.NewConfig(wsURL, "http://good.test")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Protocol = []string{protoPrefix + token}
	return websocket.DialConfig(cfg)
}

func TestRelayBlockedWriteBothDirections(t *testing.T) {
	t.Run("client_to_target", func(t *testing.T) {
		var targetPeer net.Conn
		var mu sync.Mutex
		r := &relay{
			token:         "tok",
			maxConns:      4,
			idleTimeout:   60 * time.Millisecond,
			statusTimeout: 200 * time.Millisecond,
			dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
				c1, c2 := net.Pipe()
				mu.Lock()
				targetPeer = c2
				mu.Unlock()
				return c1, 0, ""
			},
		}
		srv := httptest.NewServer(r.handler())
		defer srv.Close()

		ws, err := dialWS(t, srv.URL, "host=example.org&port=443", "tok")
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		defer func() {
			mu.Lock()
			if targetPeer != nil {
				targetPeer.Close()
			}
			mu.Unlock()
		}()

		var status string
		if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
			t.Fatalf("status = %q (%v)", status, err)
		}
		// Write to relay while targetPeer never reads (net.Pipe blocks on the first write).
		ws.PayloadType = websocket.BinaryFrame
		if _, err := ws.Write([]byte("blocked-to-target")); err != nil {
			t.Fatal(err)
		}
		waitActiveZero(t, r, 600*time.Millisecond)
		// Verify the supervisor closed the WebSocket side too.
		ws.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		buf := make([]byte, 16)
		if _, err := ws.Read(buf); err == nil {
			t.Fatal("expected client socket to be closed after write stall timeout")
		}
	})

	t.Run("target_to_client", func(t *testing.T) {
		// Use a raw TCP connection to the httptest server so we can fill the
		// server's write buffer without reading from the client side.
		var targetPeer net.Conn
		var targetReady = make(chan struct{})
		r := &relay{
			token:         "tok",
			maxConns:      4,
			idleTimeout:   60 * time.Millisecond,
			statusTimeout: 200 * time.Millisecond,
			dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
				c1, c2 := net.Pipe()
				targetPeer = c2
				close(targetReady)
				return c1, 0, ""
			},
		}
		srv := httptest.NewServer(r.handler())
		defer srv.Close()

		ws, err := dialWS(t, srv.URL, "host=example.org&port=443", "tok")
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		var status string
		if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
			t.Fatalf("status = %q (%v)", status, err)
		}
		<-targetReady
		defer targetPeer.Close()

		// Blast data from target while client stops reading; once kernel buffers
		// fill, relay's write to ws stalls and must time out cleanly.
		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			chunk := make([]byte, 64<<10)
			for i := 0; i < 256; i++ {
				if _, err := targetPeer.Write(chunk); err != nil {
					return
				}
			}
		}()

		waitActiveZero(t, r, 1500*time.Millisecond)
		select {
		case <-writeDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("target peer write did not unblock after relay closed both sockets")
		}
	})

	t.Run("both_directions_stalled", func(t *testing.T) {
		// Direct relaySession test with unbuffered net.Pipe on both ends:
		// both copiers block synchronously in Write until timeout closes both.
		wsA, wsB := net.Pipe()
		tcA, tcB := net.Pipe()
		defer wsA.Close()
		defer wsB.Close()
		defer tcA.Close()
		defer tcB.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			relaySession(context.Background(), wsA, tcA, 40*time.Millisecond)
		}()
		// Feed one byte into each side; neither peer reads the opposite side.
		go func() { _, _ = wsB.Write([]byte("a")) }()
		go func() { _, _ = tcB.Write([]byte("b")) }()

		select {
		case <-done:
		case <-time.After(400 * time.Millisecond):
			t.Fatal("relaySession hung when both directions stalled in Write")
		}
	})
}

func TestRelayStatusAndRefusalWriteDeadlines(t *testing.T) {
	t.Run("refuse_on_stalled_conn", func(t *testing.T) {
		// Simulate a non-reading peer via net.Pipe wrapped in websocket.NewClient
		// (only the server's write path is exercised).
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		cfg, err := websocket.NewConfig("ws://example.test/dial", "http://example.test")
		if err != nil {
			t.Fatal(err)
		}
		// Build a server-side websocket.Conn over c1 by performing a tiny
		// manual handshake on c2? Even simpler: use a real TCP listener +
		// huge refusal message? No: net.Pipe blocks on the very first byte!
		// Perform the handshake on c1/c2, then stop reading c2 before refuse().
		r := &relay{token: "tok", statusTimeout: 35 * time.Millisecond}
		wsCh := make(chan *websocket.Conn, 1)
		wsSrv := websocket.Server{
			Handshake: r.handshake,
			Handler: func(ws *websocket.Conn) {
				wsCh <- ws
				r.refuse(ws, codeBusy, "relay: too many connections")
			},
		}
		// Serve one hijacked request over net.Pipe via custom listener.
		ln := &onceListener{ch: make(chan net.Conn, 1)}
		ln.ch <- c1
		srv := &http.Server{Handler: wsSrv}
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			_ = srv.Serve(ln)
		}()
		defer srv.Close()

		cfg.Protocol = []string{"bgo.tok"}
		// Client performs upgrade on c2, then never reads the refusal frame.
		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			client, err := websocket.NewClient(cfg, c2)
			if err == nil {
				// Intentionally do NOT read from client so server's refuse() blocks on net.Pipe.
				<-srvDone
				client.Close()
			}
		}()

		select {
		case <-wsCh:
		case <-time.After(time.Second):
			t.Fatal("handshake did not complete")
		}
		// Close listener so srv.Serve returns as soon as the single connection finishes.
		ln.Close()
		select {
		case <-srvDone:
		case <-time.After(400 * time.Millisecond):
			t.Fatal("refuse() did not time out on non-reading client")
		}
		<-clientDone
	})

	t.Run("ok_status_on_stalled_conn", func(t *testing.T) {
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		t1, t2 := net.Pipe()
		defer t1.Close()
		defer t2.Close()

		r := &relay{
			token:         "tok",
			statusTimeout: 35 * time.Millisecond,
			idleTimeout:   2 * time.Second,
			dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
				return t1, 0, ""
			},
		}
		ln := &onceListener{ch: make(chan net.Conn, 1)}
		ln.ch <- c1
		srv := &http.Server{Handler: r.handler()}
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			_ = srv.Serve(ln)
		}()
		defer srv.Close()

		cfg, err := websocket.NewConfig("ws://example.test/dial?host=example.org&port=443", "http://example.test")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Protocol = []string{"bgo.tok"}
		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			client, err := websocket.NewClient(cfg, c2)
			if err == nil {
				// Stop reading before "ok" so the status write hits statusTimeout.
				<-srvDone
				client.Close()
			}
		}()

		ln.Close()
		select {
		case <-srvDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("ok status write did not time out on non-reading client")
		}
		waitActiveZero(t, r, 200*time.Millisecond)
		<-clientDone
	})
}

type onceListener struct {
	ch     chan net.Conn
	once   sync.Once
	closed chan struct{}
}

func (l *onceListener) Accept() (net.Conn, error) {
	c, ok := <-l.ch
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l *onceListener) Close() error {
	l.once.Do(func() { close(l.ch) })
	return nil
}
func (l *onceListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }

func TestRelaySlotReleaseAndExhaustion(t *testing.T) {
	const limit = 3
	var peersMu sync.Mutex
	var peers []net.Conn
	defer func() {
		peersMu.Lock()
		for _, p := range peers {
			p.Close()
		}
		peersMu.Unlock()
	}()

	echoMode := false
	var modeMu sync.Mutex
	r := &relay{
		token:         "tok",
		maxConns:      limit,
		idleTimeout:   60 * time.Millisecond,
		statusTimeout: 200 * time.Millisecond,
		dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
			c1, c2 := net.Pipe()
			peersMu.Lock()
			peers = append(peers, c2)
			peersMu.Unlock()
			modeMu.Lock()
			echo := echoMode
			modeMu.Unlock()
			if echo {
				go func() {
					defer c2.Close()
					_, _ = io.Copy(c2, c2)
				}()
			}
			return c1, 0, ""
		},
	}
	srv := httptest.NewServer(r.handler())
	defer srv.Close()

	// Run 3 waves of full-capacity stalling connections to verify slots always
	// recover and are never permanently exhausted.
	for wave := 0; wave < 3; wave++ {
		conns := make([]*websocket.Conn, 0, limit)
		for i := 0; i < limit; i++ {
			ws, err := dialWS(t, srv.URL, "host=example.org&port=443", "tok")
			if err != nil {
				t.Fatalf("wave %d conn %d dial: %v", wave, i, err)
			}
			var status string
			if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
				t.Fatalf("wave %d conn %d status=%q err=%v", wave, i, status, err)
			}
			ws.PayloadType = websocket.BinaryFrame
			if _, err := ws.Write([]byte("stall")); err != nil {
				t.Fatalf("wave %d conn %d write: %v", wave, i, err)
			}
			conns = append(conns, ws)
		}

		// With all slots full, an extra connection must be refused with codeBusy.
		extra, err := dialWS(t, srv.URL, "host=example.org&port=443", "tok")
		if err != nil {
			t.Fatalf("wave %d extra dial: %v", wave, err)
		}
		var msg string
		if err := websocket.Message.Receive(extra, &msg); err != nil || !strings.HasPrefix(msg, "err 4006 ") {
			t.Fatalf("wave %d extra status = %q (%v), want err 4006 ...", wave, msg, err)
		}
		extra.Close()

		// All stalling connections must time out and release every slot.
		waitActiveZero(t, r, 600*time.Millisecond)
		for _, c := range conns {
			c.Close()
		}
	}

	// After the stalling waves, normal connections must still work end to end.
	modeMu.Lock()
	echoMode = true
	modeMu.Unlock()
	ws, err := dialWS(t, srv.URL, "host=example.org&port=443", "tok")
	if err != nil {
		t.Fatalf("post-recovery dial: %v", err)
	}
	var status string
	if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
		t.Fatalf("post-recovery status=%q err=%v", status, err)
	}
	ws.PayloadType = websocket.BinaryFrame
	if _, err := ws.Write([]byte("ping")); err != nil {
		t.Fatalf("post-recovery write: %v", err)
	}
	buf := make([]byte, 16)
	n, err := ws.Read(buf)
	if err != nil || string(buf[:n]) != "ping" {
		t.Fatalf("post-recovery echo = %q (%v), want ping", buf[:n], err)
	}
	ws.Close()
	waitActiveZero(t, r, 500*time.Millisecond)
}
