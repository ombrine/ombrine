package doh

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

// stallListener accepts TCP connections on addr and never answers (a
// server whose TLS handshake hangs, as 1.1.1.1 on some networks).
type stallListener struct {
	ln       net.Listener
	accepted atomic.Int64
	mu       sync.Mutex
	conns    []net.Conn
}

func newStallListener(t *testing.T, addr string) *stallListener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	s := &stallListener{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.accepted.Add(1)
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			c.Close()
		}
		s.mu.Unlock()
	})
	return s
}

// newTestDoHAt is newTestDoH listening on addr (another loopback
// address, same port as a first server).
func newTestDoHAt(t *testing.T, addr string) *testDoH {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	d := &testDoH{zone: map[string][]testRR{}, names: map[string]bool{}, methods: map[string]int{}}
	d.mode.Store("")
	d.srv = httptest.NewUnstartedServer(http.HandlerFunc(d.serve))
	d.srv.Listener.Close()
	d.srv.Listener = ln
	d.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	d.srv.EnableHTTP2 = true
	d.srv.StartTLS()
	t.Cleanup(d.srv.Close)
	return d
}

func testPort(d *testDoH) string {
	_, port, _ := net.SplitHostPort(d.srv.Listener.Addr().String())
	return port
}

func failoverResolver(t *testing.T, d *testDoH, mode string, boot ...string) *Resolver {
	t.Helper()
	srv := Server{Name: "Test DNS", Template: "https://example.com:" + testPort(d) + "/dns-query"}
	for _, b := range boot {
		srv.Bootstrap = append(srv.Bootstrap, netip.MustParseAddr(b))
	}
	r, err := New(Config{Mode: mode, Server: srv, System: (&sysResolver{fail: true}).lookup, RootCAs: d.roots(),
		NoSearchDomains: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

// The first bootstrap address accepts TCP and never completes TLS, the
// second works: the lookup succeeds after about staggerDelay, and later
// connections go to the working address first.
func TestFailoverStalledTLSHandshake(t *testing.T) {
	d := newTestDoH(t)
	stall := newStallListener(t, "127.0.0.2:"+testPort(d))
	d.add("www.example.test", TypeA, 300, []byte{192, 0, 2, 1})
	d.add("two.example.test", TypeA, 300, []byte{192, 0, 2, 2})
	r := failoverResolver(t, d, ModeStrict, "127.0.0.2", "127.0.0.1")

	start := time.Now()
	res, err := r.Resolve(context.Background(), "www.example.test")
	el := time.Since(start)
	if err != nil {
		t.Fatalf("lookup failed after %v: %v", el, err)
	}
	if len(res.Addrs) != 1 || res.Addrs[0] != netip.MustParseAddr("192.0.2.1") {
		t.Fatalf("addrs %v", res.Addrs)
	}
	if el > staggerDelay+2*time.Second {
		t.Fatalf("failover took %v", el)
	}
	if stall.accepted.Load() == 0 {
		t.Fatalf("the stalled address was never tried")
	}
	if p := r.client.preferred(); p != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("preferred address %v", p)
	}

	// a new connection (idle ones closed) goes to the working address
	// first: fast, and the stalled one is not tried again
	r.client.Close()
	before := stall.accepted.Load()
	start = time.Now()
	if _, err := r.Resolve(context.Background(), "two.example.test"); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > staggerDelay/2 {
		t.Fatalf("second lookup took %v", el)
	}
	if n := stall.accepted.Load(); n != before {
		t.Fatalf("the stalled address was tried again (%d -> %d connections)", before, n)
	}
}

// Every address hangs in the TLS handshake: the lookup fails within a
// bounded time with a timeout error naming the handshake.
func TestFailoverAllStalledBounded(t *testing.T) {
	d := newTestDoH(t)
	port := testPort(d)
	newStallListener(t, "127.0.0.2:"+port)
	newStallListener(t, "127.0.0.3:"+port)
	r := failoverResolver(t, d, ModeStrict, "127.0.0.2", "127.0.0.3")
	start := time.Now()
	_, err := r.Resolve(context.Background(), "www.example.test")
	el := time.Since(start)
	var se *netload.SecureDNSError
	if !errors.As(err, &se) {
		t.Fatalf("want a secure DNS error, got %v", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error %q", err)
	}
	if el > staggerDelay+attemptTimeout+2*time.Second {
		t.Fatalf("took %v", el)
	}
}

// The server at the first address answers HTTP 500: the query is sent
// again over the second address.
func TestFailoverServerError(t *testing.T) {
	good := newTestDoH(t)
	bad := newTestDoHAt(t, "127.0.0.2:"+testPort(good))
	bad.mode.Store("500")
	good.add("www.example.test", TypeA, 300, []byte{192, 0, 2, 1})
	r := failoverResolver(t, good, ModeStrict, "127.0.0.2", "127.0.0.1")
	if _, err := r.Resolve(context.Background(), "www.example.test"); err != nil {
		t.Fatal(err)
	}
	if bad.queries.Load() == 0 {
		t.Fatalf("the failing server was never asked")
	}
	if p := r.client.preferred(); p != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("preferred address %v", p)
	}
	// later queries skip the failing address
	r.client.Close()
	n := bad.queries.Load()
	if _, err := r.Resolve(context.Background(), "www.example.test"); err != nil {
		t.Fatal(err)
	}
	if bad.queries.Load() != n {
		t.Fatalf("the failing server was asked again")
	}
}

func TestFailoverOrder(t *testing.T) {
	a, b, c6 := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.3")
	cl, err := NewClient(Server{Template: "https://dns.example/dns-query", Bootstrap: []netip.Addr{a, b, c6}})
	if err != nil {
		t.Fatal(err)
	}
	eq := func(got []netip.Addr, want ...netip.Addr) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("order %v, want %v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("order %v, want %v", got, want)
			}
		}
	}
	eq(cl.order(cl.boot), a, b, c6)
	cl.noteBad(a)
	eq(cl.order(cl.boot), b, c6, a)
	cl.noteGood(c6)
	eq(cl.order(cl.boot), c6, b, a)
	if !cl.alternative(c6) || cl.alternative(netip.MustParseAddr("198.51.100.9")) {
		t.Fatalf("alternative")
	}
	cl.noteBad(c6)
	cl.noteBad(b)
	if cl.alternative(a) {
		t.Fatalf("every other address failed")
	}
	eq(cl.order(cl.boot), a, b, c6) // all failed: the usual order
	cl.noteGood(a)
	if cl.preferred() != a {
		t.Fatal("preferred")
	}
}
