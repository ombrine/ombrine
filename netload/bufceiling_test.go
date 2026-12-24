package netload

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// RES-01/RES-02: response bodies read whole count against a browser-wide
// ceiling while they are read.
func TestBufferedBodyCeiling(t *testing.T) {
	body := strings.Repeat("x", 3<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	old := MaxBufferedBodies.Load()
	defer MaxBufferedBodies.Store(old)

	base := BufferedBodyBytes()
	MaxBufferedBodies.Store(base + 1<<20)
	_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/big"), Dest: DestEmpty, Cache: CacheNoStore})
	if !errors.Is(err, ErrInsufficientResources) {
		t.Fatalf("3 MB body under a 1 MB browser-wide ceiling: err = %v", err)
	}
	if got := BufferedBodyBytes(); got != base {
		t.Errorf("buffered bytes %d after the refused read, want %d", got, base)
	}
	MaxBufferedBodies.Store(old)
	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/big2"), Dest: DestEmpty, Cache: CacheNoStore})
	if err != nil || len(resp.Body) != len(body) {
		t.Fatalf("under the ceiling: err %v", err)
	}
	if got := BufferedBodyBytes(); got != base {
		t.Errorf("buffered bytes %d after a read, want %d", got, base)
	}
}
