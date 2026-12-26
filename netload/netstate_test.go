package netload

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func countingResolver(n *atomic.Int64, addr string) func(context.Context, string) ([]netip.Addr, error) {
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		n.Add(1)
		if strings.HasPrefix(host, "nx.") {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		if strings.HasPrefix(host, "timeout.") {
			return nil, &net.DNSError{Err: "timeout", Name: host, IsTimeout: true}
		}
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
}

func TestDNSCacheTTLAndNegative(t *testing.T) {
	var calls atomic.Int64
	res := countingResolver(&calls, "192.0.2.1")
	c := NewDNSCache()
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if a, err := c.lookup(ctx, "https://a.test", "www.a.test", res); err != nil || len(a) != 1 {
			t.Fatal(a, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d resolver calls for 3 lookups", calls.Load())
	}
	now = now.Add(dnsTTL + time.Second)
	c.lookup(ctx, "https://a.test", "www.a.test", res)
	if calls.Load() != 2 {
		t.Fatalf("expired entry reused (%d calls)", calls.Load())
	}
	// "not found" is cached briefly, a timeout not at all
	for i := 0; i < 2; i++ {
		if _, err := c.lookup(ctx, "https://a.test", "nx.a.test", res); err == nil {
			t.Fatal("nx resolved")
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("negative answer not cached (%d calls)", calls.Load())
	}
	now = now.Add(dnsNegativeTTL + time.Second)
	c.lookup(ctx, "https://a.test", "nx.a.test", res)
	if calls.Load() != 4 {
		t.Fatalf("negative entry outlived its TTL (%d calls)", calls.Load())
	}
	c.lookup(ctx, "https://a.test", "timeout.a.test", res)
	c.lookup(ctx, "https://a.test", "timeout.a.test", res)
	if calls.Load() != 6 {
		t.Fatalf("a timeout was cached (%d calls)", calls.Load())
	}
}

// Entries are per network partition, and partition "" (opaque top-level
// origins) is never cached; Clear flushes everything.
func TestDNSCachePartitionsAndClear(t *testing.T) {
	var calls atomic.Int64
	res := countingResolver(&calls, "192.0.2.1")
	c := NewDNSCache()
	ctx := context.Background()
	c.lookup(ctx, "https://a.test", "cdn.test", res)
	c.lookup(ctx, "https://b.test", "cdn.test", res)
	c.lookup(ctx, "https://a.test cross-site", "cdn.test", res)
	if calls.Load() != 3 {
		t.Fatalf("partitions shared an entry (%d calls)", calls.Load())
	}
	c.lookup(ctx, "", "cdn.test", res)
	c.lookup(ctx, "", "cdn.test", res)
	if calls.Load() != 5 {
		t.Fatalf("partition \"\" was cached (%d calls)", calls.Load())
	}
	c.Clear()
	if c.Len() != 0 {
		t.Fatal("Clear left entries")
	}
	c.lookup(ctx, "https://a.test", "cdn.test", res)
	if calls.Load() != 6 {
		t.Fatalf("entry survived Clear (%d calls)", calls.Load())
	}
}

func TestDNSCacheBoundedAndCoalesced(t *testing.T) {
	var calls atomic.Int64
	c := NewDNSCache()
	ctx := context.Background()
	res := countingResolver(&calls, "192.0.2.1")
	for i := 0; i < 3*dnsMaxEntries; i++ {
		c.lookup(ctx, "https://a.test", fmt.Sprintf("h%d.test", i), res)
	}
	if n := c.Len(); n > dnsMaxEntries {
		t.Fatalf("%d entries, max %d", n, dnsMaxEntries)
	}
	// concurrent lookups of one name share a query
	calls.Store(0)
	release := make(chan struct{})
	slow := func(ctx context.Context, host string) ([]netip.Addr, error) {
		calls.Add(1)
		<-release
		return []netip.Addr{netip.MustParseAddr("192.0.2.2")}, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.lookup(ctx, "https://a.test", "slow.test", slow)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("%d queries for 20 concurrent lookups", calls.Load())
	}
	// a waiter whose context ends gives up alone
	block := make(chan struct{})
	defer close(block)
	never := func(ctx context.Context, host string) ([]netip.Addr, error) {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return nil, errors.New("gone")
	}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := c.lookup(cctx, "https://a.test", "never.test", never); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled waiter: %v", err)
	}
}

// netTestServer is a loopback TLS server for a.test/b.test; the loader
// resolves every name to it (LookupIP) and trusts its certificate.
type netTestServer struct {
	srv      *httptest.Server
	port     string
	conns    atomic.Int64 // TCP connections accepted
	resumed  atomic.Int64 // requests on resumed TLS sessions
	requests atomic.Int64
	lookups  atomic.Int64
	delay    atomic.Int64 // every response waits this long (ns)
}

func newNetTestServer(t *testing.T, h2 bool) *netTestServer {
	ts := &netTestServer{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.requests.Add(1)
		if d := ts.delay.Load(); d > 0 {
			time.Sleep(time.Duration(d))
		}
		if r.TLS != nil && r.TLS.DidResume {
			ts.resumed.Add(1)
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte("ok"))
	}))
	cert, _ := testCert(t, "a.test", "b.test", "c.test")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.EnableHTTP2 = h2
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			ts.conns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	ts.srv = srv
	_, ts.port, _ = net.SplitHostPort(srv.Listener.Addr().String())
	return ts
}

// loader returns a loader using state (nil: its own) that reaches ts.
func (ts *netTestServer) loader(t *testing.T, state *NetworkState) *Loader {
	l := NewLoader()
	l.Net = state
	l.AllowPrivateNetwork = true
	l.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		ts.lookups.Add(1)
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	l.init()
	roots := ts.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	l.pools.configure = func(p *connPool) {
		p.tr.Proxy = nil
		p.tr.TLSClientConfig.RootCAs = roots
		p.tr.TLSClientConfig.ServerName = ""
	}
	t.Cleanup(l.CloseIdleConnections)
	return l
}

func (ts *netTestServer) url(host, path string) string {
	return "https://" + host + ":" + ts.port + path
}

// fetchFrom fetches path on host as a subresource of a document on top.
func (ts *netTestServer) fetchFrom(t *testing.T, l *Loader, top, host string) {
	t.Helper()
	doc := mustURL(t, ts.url(top, "/doc"))
	_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, ts.url(host, "/r")), Dest: DestEmpty, Initiator: doc, TopLevel: doc,
		InitiatorAddressSpace: AddressLoopback})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDNSCacheInLoader(t *testing.T) {
	ts := newNetTestServer(t, true)
	l := ts.loader(t, nil)
	ts.fetchFrom(t, l, "a.test", "a.test")
	l.CloseIdleConnections()
	ts.fetchFrom(t, l, "a.test", "a.test")
	if n := ts.lookups.Load(); n != 1 {
		t.Fatalf("%d lookups for two dials in one partition", n)
	}
	l.CloseIdleConnections()
	ts.fetchFrom(t, l, "b.test", "a.test") // another top-level site
	if n := ts.lookups.Load(); n != 2 {
		t.Fatalf("partitions shared a DNS entry (%d lookups)", n)
	}
	// a private profile's state is its own
	lp := ts.loader(t, NewNetworkState(false))
	ts.fetchFrom(t, lp, "a.test", "a.test")
	if n := ts.lookups.Load(); n != 3 {
		t.Fatalf("private loader reused the normal cache (%d lookups)", n)
	}
	// clearing site data flushes it
	l.Net.Clear()
	ts.fetchFrom(t, l, "a.test", "a.test")
	if n := ts.lookups.Load(); n != 4 {
		t.Fatalf("Clear kept DNS entries (%d lookups)", n)
	}
}

// The address checks run on every dial, also with a cached answer.
func TestDNSCacheKeepsLocalNetworkGuard(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	l.AllowPrivateNetwork = false
	top := mustURL(t, ts.url("a.test", "/"))
	// a typed URL (browser class) caches a.test -> 127.0.0.1
	if _, err := l.Fetch(context.Background(), Request{URL: top, Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	l.CloseIdleConnections()
	pub := mustURL(t, "https://public.example/")
	_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, ts.url("a.test", "/x")), Dest: DestEmpty, Initiator: pub, TopLevel: top,
		InitiatorAddressSpace: AddressPublic})
	if !errors.Is(err, ErrLocalNetworkAccess) {
		t.Fatalf("public initiator reached loopback through the cache: %v", err)
	}
}

func TestTLSResumptionPartitioned(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprint("h2=", h2), func(t *testing.T) {
			ts := newNetTestServer(t, h2)
			l := ts.loader(t, nil)
			ts.fetchFrom(t, l, "a.test", "c.test")
			l.CloseIdleConnections()
			ts.fetchFrom(t, l, "a.test", "c.test")
			if ts.resumed.Load() != 1 {
				t.Fatalf("same partition: %d resumed of %d", ts.resumed.Load(), ts.requests.Load())
			}
			l.CloseIdleConnections()
			ts.fetchFrom(t, l, "b.test", "c.test")
			if ts.resumed.Load() != 1 {
				t.Fatal("a session of top-level a.test resumed under b.test")
			}
			l.Net.Clear()
			ts.fetchFrom(t, l, "a.test", "c.test")
			if ts.resumed.Load() != 1 {
				t.Fatal("a session survived Clear")
			}
			// private browsing: no resumption at all
			lp := ts.loader(t, NewNetworkState(false))
			ts.fetchFrom(t, lp, "a.test", "c.test")
			lp.CloseIdleConnections()
			ts.fetchFrom(t, lp, "a.test", "c.test")
			if ts.resumed.Load() != 1 {
				t.Fatal("private loader resumed a session")
			}
		})
	}
	c := NewTLSSessionCache(2)
	if c.forPartition("") != nil {
		t.Fatal("opaque partition got a session cache")
	}
	var nilCache *TLSSessionCache
	if nilCache.forPartition("https://a.test") != nil {
		t.Fatal("nil cache")
	}
}

type fakeRemoteIPConn struct {
	net.Conn
	ip netip.Addr
}

func (c *fakeRemoteIPConn) RemoteAddr() net.Addr {
	port := uint16(443)
	if ta, ok := c.Conn.RemoteAddr().(*net.TCPAddr); ok {
		port = uint16(ta.Port)
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(c.ip, port))
}

// TLS session keys include the destination IP (as in Chromium), so a
// session ticket from one backend IP of a host is not sent to another.
func TestTLSResumptionKeyedByDestinationIP(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	var curIP atomic.Pointer[netip.Addr]
	ip1 := netip.MustParseAddr("198.51.100.1")
	ip2 := netip.MustParseAddr("198.51.100.2")
	curIP.Store(&ip1)
	prevConfigure := l.pools.configure
	l.pools.configure = func(p *connPool) {
		prevConfigure(p)
		g := p.dialer
		g.dialIP = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := g.d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &fakeRemoteIPConn{Conn: c, ip: *curIP.Load()}, nil
		}
	}
	ts.fetchFrom(t, l, "a.test", "c.test")
	l.CloseIdleConnections()
	ts.fetchFrom(t, l, "a.test", "c.test")
	if ts.resumed.Load() != 1 {
		t.Fatalf("same IP: %d resumed, want 1", ts.resumed.Load())
	}
	// Switching destination IP within the same host and partition must not resume ip1's session.
	curIP.Store(&ip2)
	l.CloseIdleConnections()
	ts.fetchFrom(t, l, "a.test", "c.test")
	if ts.resumed.Load() != 1 {
		t.Fatalf("different IP resumed prior IP's TLS session (%d resumed, want 1)", ts.resumed.Load())
	}
	// A second connection to ip2 resumes ip2's own session.
	l.CloseIdleConnections()
	ts.fetchFrom(t, l, "a.test", "c.test")
	if ts.resumed.Load() != 2 {
		t.Fatalf("same second IP: %d resumed, want 2", ts.resumed.Load())
	}
}

func TestNetPartition(t *testing.T) {
	a, b := mustURL(t, "https://www.a.test/p"), mustURL(t, "https://x.b.test/")
	cases := []struct {
		req  Request
		want string
	}{
		{Request{URL: a, Dest: DestDocument}, "https://a.test"},
		{Request{URL: b, Dest: DestImage, Initiator: a, TopLevel: a}, "https://a.test"},
		{Request{URL: a, Dest: DestImage, Initiator: b, TopLevel: a}, "https://a.test cross-site"},
		{Request{URL: b, Dest: DestIframe, Initiator: a, TopLevel: a}, "https://a.test cross-site"},
		{Request{URL: b, Dest: DestImage, Initiator: mustURL(t, "data:text/html,x"), TopLevel: mustURL(t, "data:text/html,x")}, ""},
	}
	for _, c := range cases {
		if got := netPartition(&c.req, c.req.URL); got != c.want {
			t.Errorf("%v from %v: %q, want %q", c.req.URL, c.req.Initiator, got, c.want)
		}
	}
}

func TestPreconnect(t *testing.T) {
	ts := newNetTestServer(t, true)
	l := ts.loader(t, nil)
	doc := mustURL(t, ts.url("a.test", "/doc"))
	pre := Request{URL: mustURL(t, ts.url("c.test", "/")), Dest: DestEmpty, Initiator: doc, TopLevel: doc, InitiatorAddressSpace: AddressLoopback}
	if err := l.Preconnect(context.Background(), pre); err != nil {
		t.Fatal(err)
	}
	if ts.conns.Load() != 1 {
		t.Fatalf("%d connections after a preconnect", ts.conns.Load())
	}
	if err := l.Preconnect(context.Background(), pre); !errors.Is(err, ErrPreconnectSkipped) {
		t.Fatalf("duplicate preconnect: %v", err)
	}
	// the document's request uses it
	ts.fetchFrom(t, l, "a.test", "c.test")
	if ts.conns.Load() != 1 {
		t.Fatalf("the request did not use the preconnected connection (%d connections)", ts.conns.Load())
	}
	// another partition does not get it
	l.CloseIdleConnections()
	if err := l.Preconnect(context.Background(), pre); err != nil {
		t.Fatal(err)
	}
	ts.fetchFrom(t, l, "b.test", "c.test")
	if ts.conns.Load() != 3 {
		t.Fatalf("a preconnect of a.test served b.test (%d connections)", ts.conns.Load())
	}
	// unused connections are closed after warmIdle
	old := warmIdle
	warmIdle = 50 * time.Millisecond
	defer func() { warmIdle = old }()
	l.CloseIdleConnections()
	pre2 := pre
	pre2.URL = mustURL(t, ts.url("b.test", "/"))
	if err := l.Preconnect(context.Background(), pre2); err != nil {
		t.Fatal(err)
	}
	if l.pools.warm.size() != 1 {
		t.Fatalf("warm pool %d", l.pools.warm.size())
	}
	time.Sleep(200 * time.Millisecond)
	if l.pools.warm.size() != 0 {
		t.Fatal("unused preconnected connection kept open")
	}
	// never for other schemes
	for _, s := range []string{"ftp://c.test/", "data:text/plain,x", "file:///etc/passwd", "ws://c.test/"} {
		r := pre
		r.URL = mustURL(t, s)
		if err := l.Preconnect(context.Background(), r); !errors.Is(err, ErrPreconnectSkipped) {
			t.Errorf("%s: %v", s, err)
		}
		if err := l.PrefetchDNS(context.Background(), r); !errors.Is(err, ErrPreconnectSkipped) {
			t.Errorf("dns-prefetch %s: %v", s, err)
		}
	}
	// opaque top-level origins share nothing
	r := pre
	r.Initiator, r.TopLevel = mustURL(t, "data:text/html,x"), mustURL(t, "data:text/html,x")
	if err := l.Preconnect(context.Background(), r); !errors.Is(err, ErrPreconnectSkipped) {
		t.Errorf("opaque top-level: %v", err)
	}
}

// Preconnects obey the local network guard of the requests they stand
// for, and the per-class limits.
func TestPreconnectGuardAndLimits(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	l.AllowPrivateNetwork = false
	pub := mustURL(t, "https://public.example/")
	r := Request{URL: mustURL(t, ts.url("c.test", "/")), Dest: DestEmpty, Initiator: pub, TopLevel: pub, InitiatorAddressSpace: AddressPublic}
	if err := l.Preconnect(context.Background(), r); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Fatalf("public page preconnected to loopback: %v", err)
	}
	if ts.conns.Load() != 0 {
		t.Fatal("a connection was made")
	}
	var p warmPool
	n := 0
	for i := 0; i < 3*warmMaxDialing; i++ {
		if p.begin(warmKey{addr: fmt.Sprint("h", i, ":443")}) {
			n++
		}
	}
	if n != warmMaxDialing {
		t.Fatalf("%d preconnects under way, max %d", n, warmMaxDialing)
	}
}

// DNS prefetch fills the cache of the request's partition only.
func TestPrefetchDNS(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	doc := mustURL(t, ts.url("a.test", "/doc"))
	r := Request{URL: mustURL(t, ts.url("c.test", "/")), Dest: DestEmpty, Initiator: doc, TopLevel: doc, InitiatorAddressSpace: AddressLoopback}
	if err := l.PrefetchDNS(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if ts.lookups.Load() != 1 || ts.conns.Load() != 0 {
		t.Fatalf("lookups %d conns %d", ts.lookups.Load(), ts.conns.Load())
	}
	ts.fetchFrom(t, l, "a.test", "c.test")
	if ts.lookups.Load() != 1 {
		t.Fatalf("the prefetched answer was not used (%d lookups)", ts.lookups.Load())
	}
	l.CloseIdleConnections()
	ts.fetchFrom(t, l, "b.test", "c.test")
	if ts.lookups.Load() != 2 {
		t.Fatalf("the prefetch leaked into another partition (%d lookups)", ts.lookups.Load())
	}
}
