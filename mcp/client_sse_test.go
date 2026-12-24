package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestClientSSEBounded: an HTTP server's event stream cannot make the
// client buffer more than its message limit, in one event (many data
// lines) or in total (many events).
func TestClientSSEBounded(t *testing.T) {
	const max = 64 << 10
	cases := map[string]func(w http.ResponseWriter){
		"many data lines": func(w http.ResponseWriter) {
			line := "data: " + strings.Repeat("a", 16<<10) + "\n"
			for range 10 {
				_, _ = w.Write([]byte(line))
			}
			_, _ = w.Write([]byte("\n"))
		},
		"many events": func(w http.ResponseWriter) {
			ev := "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{\"data\":\"" + strings.Repeat("b", 1000) + "\"}}\n\n"
			for range 400 {
				_, _ = w.Write([]byte(ev))
			}
		},
	}
	for name, body := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			body(w)
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[]}}\n\n"))
		}))
		c := NewHTTPClient(srv.URL, "", Implementation{Name: "test", Version: "1"})
		c.maxBytes = max
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := c.ListTools(ctx)
		cancel()
		srv.Close()
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// within the limits it works
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\ndata: \"id\":1,\"result\":{\"tools\":[]}}\n\n"))
	}))
	defer srv.Close()
	c := NewHTTPClient(srv.URL, "", Implementation{Name: "test", Version: "1"})
	c.maxBytes = max
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.ListTools(ctx); err != nil {
		t.Errorf("small stream: %v", err)
	}
}
