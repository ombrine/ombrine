package netload

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A navigation's connection is reused by the page's own subresource
// requests (transportClasses): a typed URL (browser class) and a link
// (page class) dial through the pool of the class their subresources
// use, so the page does not pay a second handshake.
func TestNavigationConnectionShared(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	port := mustURL(t, srv.URL).Port()
	l := NewLoader()
	l.LookupIP = lookupTo(map[string]string{"loop.test": "127.0.0.1"})
	base := "http://loop.test:" + port
	// typed navigation, then a subresource and a link of that page
	if _, err := get(t, l, base+"/", func(r *Request) { r.Dest = DestDocument }); err != nil {
		t.Fatal(err)
	}
	for _, d := range []Destination{DestStyle, DestImage, DestDocument} {
		if _, err := get(t, l, base+"/x", func(r *Request) { r.Dest = d; r.Initiator = mustURL(t, base+"/") }); err != nil {
			t.Fatal(err)
		}
	}
	if n := conns.Load(); n != 1 {
		t.Errorf("%d connections, want 1 shared by the navigation and its subresources", n)
	}
}

// Sharing never widens what a class may reach: a public page's request
// still cannot use (or dial) a connection to a loopback host that a
// typed navigation opened, and a typed navigation to a loopback host
// still works after the stricter pools refuse it.
func TestNavigationConnectionShareKeepsRules(t *testing.T) {
	srv, hits := okServer(t)
	port := mustURL(t, srv.URL).Port()
	l := NewLoader()
	l.LookupIP = lookupTo(map[string]string{"router.test": "127.0.0.1", "router2.test": "127.0.0.1"})
	u := "http://router.test:" + port + "/"
	if _, err := get(t, l, u, func(r *Request) { r.Dest = DestDocument }); err != nil {
		t.Fatalf("typed navigation to a loopback host: %v", err)
	}
	before := hits.Load()
	_, err := get(t, l, u, func(r *Request) { r.Dest = DestImage; r.Initiator = mustURL(t, "https://public.example/") })
	if !errors.Is(err, ErrLocalNetworkAccess) || hits.Load() != before {
		t.Errorf("public page reached a loopback host over a shared connection: err=%v", err)
	}
	if got := l.transportClasses(classBrowser, "router.test"); len(got) != 2 || got[0] != classPage || got[1] != classBrowser {
		t.Errorf("transportClasses(browser, loopback host) = %v", got)
	}
	if got := l.transportClasses(classPublic, "example.com"); len(got) != 1 || got[0] != classPublic {
		t.Errorf("transportClasses(public) = %v", got)
	}
	// a POST navigation that falls back sends its body once
	var bodies atomic.Int32
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) == "a=1" {
			bodies.Add(1)
		}
	}))
	t.Cleanup(srv2.Close)
	if _, err := get(t, l, "http://router2.test:"+mustURL(t, srv2.URL).Port()+"/", func(r *Request) {
		r.Dest, r.Method, r.Body = DestDocument, "POST", []byte("a=1")
	}); err != nil || bodies.Load() != 1 {
		t.Errorf("POST navigation after fallback: err=%v bodies=%d", err, bodies.Load())
	}
}
