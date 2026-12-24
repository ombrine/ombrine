package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// TestDumpExitStatus: -dump exits 1 when the main document fails to load
// (its error page is still printed) and 0 for pages the server sent,
// HTTP errors included.
func TestDumpExitStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("loads pages")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(404)
		}
		io.WriteString(w, "<title>t</title><p>body")
	}))
	defer srv.Close()
	// a port nothing listens on: connection refused
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	dead := "http://" + l.Addr().String() + "/"
	l.Close()
	savedDir := dumpProfileDir
	dumpProfileDir = t.TempDir() // not the user's profile
	defer func() { dumpProfileDir = savedDir }()
	saved := os.Stdout
	defer func() { os.Stdout = saved }()
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer devnull.Close()
	os.Stdout = devnull
	for _, c := range []struct {
		url  string
		want int
	}{{srv.URL + "/", 0}, {srv.URL + "/missing", 0}, {dead, 1}} {
		if got := runDump(c.url, 80, 20*time.Second, false, true, ""); got != c.want {
			t.Errorf("%s: exit %d, want %d", c.url, got, c.want)
		}
	}
}
