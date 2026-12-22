package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// Reproducer for the leak filed in TODO.md ("Race/flake findings (lab)"):
// an open WebSocket survives Window.Close. The connection context only
// bounds the dial/handshake (wsConnect clears the deadline afterwards), so
// once open, nothing ties the socket to the window: the reader goroutine
// (network_ws.go wsReader, blocked in io.ReadFull) and the writer goroutine
// (wsWriter, blocked on wc.wake) live as long as the server keeps the TCP
// connection, and frames are still read and posted to the dead window.
// In the browser every tab closed (or navigated away) with an open socket
// leaks two goroutines and a connection. Run with BROWSER_RACE_REPRO=1.
func TestRaceWebSocketSurvivesWindowClose(t *testing.T) {
	if os.Getenv("BROWSER_RACE_REPRO") == "" {
		t.Skip("set BROWSER_RACE_REPRO=1 (lab reproducer)")
	}
	var open atomic.Int64
	mux := http.NewServeMux()
	mux.Handle("/hold", websocket.Handler(func(c *websocket.Conn) {
		open.Add(1)
		defer open.Add(-1)
		buf := make([]byte, 512)
		c.SetReadDeadline(time.Now().Add(20 * time.Second))
		for {
			if _, err := c.Read(buf); err != nil {
				return
			}
		}
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	e.Run(`var done = false; var ws = new WebSocket("` + "ws" + strings.TrimPrefix(srv.URL, "http") + `/hold"); ws.onopen = () => { done = true };`)
	waitDone(t, e)
	e.W.Close()
	if !e.Wait(5*time.Second, func() bool { return open.Load() == 0 }) {
		t.Fatalf("WebSocket still connected 5s after Window.Close (server sees %d open connection)", open.Load())
	}
}
