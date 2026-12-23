package netload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClassifyIP(t *testing.T) {
	cases := map[string]AddressSpace{
		"127.0.0.1": AddressLoopback, "127.255.0.9": AddressLoopback, "::1": AddressLoopback,
		"0.0.0.0": AddressLoopback, "::": AddressLoopback, "::ffff:127.0.0.1": AddressLoopback,
		"10.1.2.3": AddressPrivate, "172.16.0.1": AddressPrivate, "172.31.255.255": AddressPrivate,
		"192.168.1.1": AddressPrivate, "169.254.169.254": AddressPrivate, "100.64.0.1": AddressPrivate,
		"100.127.255.254": AddressPrivate, "fd00::1": AddressPrivate, "fc00::1": AddressPrivate,
		"fe80::1": AddressPrivate, "::ffff:192.168.0.1": AddressPrivate, "64:ff9b::a00:1": AddressPrivate,
		"8.8.8.8": AddressPublic, "172.32.0.1": AddressPublic, "100.128.0.1": AddressPublic,
		"2001:4860:4860::8888": AddressPublic, "64:ff9b::808:808": AddressPublic,
	}
	for s, want := range cases {
		if got := ClassifyIP(netip.MustParseAddr(s)); got != want {
			t.Errorf("ClassifyIP(%s) = %v, want %v", s, got, want)
		}
	}
	for _, s := range []string{"169.254.169.254", "fd00:ec2::254", "::ffff:169.254.169.254", "100.100.100.200"} {
		if !IsCloudMetadataIP(netip.MustParseAddr(s)) {
			t.Errorf("%s is not a metadata address", s)
		}
	}
	if IsCloudMetadataIP(netip.MustParseAddr("169.254.169.253")) {
		t.Error("169.254.169.253 counted as metadata")
	}
}

func TestBadPorts(t *testing.T) {
	for _, p := range []int{0, 1, 21, 22, 25, 110, 143, 465, 587, 993, 2049, 4190, 5060, 6000, 6566, 6667, 6679, 6697, 10080} {
		if !IsBadPort(p) {
			t.Errorf("port %d not bad", p)
		}
	}
	for _, p := range []int{80, 443, 8080, 3000, 8443, 10081} {
		if IsBadPort(p) {
			t.Errorf("port %d bad", p)
		}
	}
	l := NewLoader()
	for _, u := range []string{"http://127.0.0.1:25/", "https://127.0.0.1:6667/", "http://127.0.0.1:025/"} {
		// browser-initiated too: no connection is attempted
		if _, err := get(t, l, u); !errors.Is(err, ErrBadPort) {
			t.Errorf("%s: err = %v, want ErrBadPort", u, err)
		}
	}
	// A redirect to a bad port is refused on that hop.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:6000/", http.StatusFound)
	}))
	defer srv.Close()
	if _, err := get(t, l, srv.URL+"/"); !errors.Is(err, ErrBadPort) {
		t.Errorf("redirect to bad port: err = %v", err)
	}
	// WebSocket URLs as well.
	if _, err := l.DialWebSocket(context.Background(), WebSocketRequest{URL: mustURL(t, "ws://127.0.0.1:25/"), Initiator: mustURL(t, srv.URL)}); !errors.Is(err, ErrBadPort) {
		t.Errorf("ws bad port: err = %v", err)
	}
}

// okServer counts requests.
func okServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// lookupTo returns a LookupIP that resolves every name in names to ip.
func lookupTo(names map[string]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		if ip, ok := names[strings.ToLower(host)]; ok {
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		}
		return nil, errors.New("no such host (test resolver)")
	}
}

func TestLocalNetworkAccess(t *testing.T) {
	srv, hits := okServer(t)
	su := mustURL(t, srv.URL)
	port := su.Port()
	l := NewLoader()
	l.LookupIP = lookupTo(map[string]string{"intranet.test": "127.0.0.1", "lan.test": "127.0.0.1"})
	l.spaces.record("lan.test", AddressPrivate) // its documents came from a private address

	type tc struct {
		name      string
		url       string
		initiator string // "" = browser-initiated
		dest      Destination
		method    string
		want      error
	}
	cases := []tc{
		{"typed navigation", srv.URL + "/", "", DestDocument, "GET", nil},
		{"loopback page to loopback", srv.URL + "/", srv.URL + "/page", DestImage, "GET", nil},
		{"localhost page to loopback", srv.URL + "/", "http://localhost/page", DestEmpty, "GET", nil},
		{"file page to loopback", srv.URL + "/", "file:///tmp/a.html", DestImage, "GET", nil},
		{"public page image", srv.URL + "/", "http://public.example/", DestImage, "GET", ErrLocalNetworkAccess},
		{"public page fetch", srv.URL + "/", "https://public.example/", DestEmpty, "POST", ErrLocalNetworkAccess},
		{"public page iframe", srv.URL + "/", "http://public.example/", DestIframe, "GET", ErrLocalNetworkAccess},
		{"public page form POST navigation", srv.URL + "/", "http://public.example/", DestDocument, "POST", ErrLocalNetworkAccess},
		{"public page link (top-level GET)", srv.URL + "/", "http://public.example/", DestDocument, "GET", nil},
		{"public page to a name resolving to loopback", "http://intranet.test:" + port + "/", "http://public.example/", DestScript, "GET", ErrLocalNetworkAccess},
		{"public IP literal page", srv.URL + "/", "http://8.8.8.8/", DestImage, "GET", ErrLocalNetworkAccess},
		{"private page to loopback", srv.URL + "/", "http://192.168.1.10/", DestImage, "GET", ErrLocalNetworkAccess},
		// no same-origin exemption: lan.test may have been rebound to
		// 127.0.0.1 since its page was loaded (Neon MEDIUM-5)
		{"private page to loopback, same origin", "http://lan.test:" + port + "/x", "http://lan.test:" + port + "/page", DestEmpty, "GET", ErrLocalNetworkAccess},
		{"private page to loopback, other origin", "http://intranet.test:" + port + "/", "http://lan.test:" + port + "/page", DestEmpty, "GET", ErrLocalNetworkAccess},
	}
	for _, c := range cases {
		before := hits.Load()
		_, err := get(t, l, c.url, func(r *Request) {
			if c.initiator != "" {
				r.Initiator = mustURL(t, c.initiator)
			}
			r.Dest, r.Method = c.dest, c.method
		})
		switch {
		case c.want == nil && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		case c.want != nil && hits.Load() != before:
			t.Errorf("%s: blocked request reached the server", c.name)
		}
	}
	// The option for harnesses turns the rule off (not bad ports).
	l2 := NewLoader()
	l2.AllowPrivateNetwork = true
	if _, err := get(t, l2, srv.URL+"/", func(r *Request) { r.Initiator = mustURL(t, "http://public.example/"); r.Dest = DestImage }); err != nil {
		t.Errorf("AllowPrivateNetwork: %v", err)
	}
	if _, err := get(t, l2, "http://127.0.0.1:25/", func(r *Request) { r.Initiator = mustURL(t, srv.URL) }); !errors.Is(err, ErrBadPort) {
		t.Errorf("AllowPrivateNetwork lets bad ports through: %v", err)
	}
	// An explicit initiator address space wins over the URL.
	if _, err := get(t, l, srv.URL+"/", func(r *Request) {
		r.Initiator = mustURL(t, srv.URL)
		r.InitiatorAddressSpace = AddressPublic
		r.Dest = DestImage
	}); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("InitiatorAddressSpace ignored: %v", err)
	}
}

// DNS rebinding: a page loaded from a public address whose name later
// resolves to a private one cannot reach it, because the check is made
// on the address connected to, and the page's address space is the one
// its host was first seen at.
func TestLocalNetworkDNSRebinding(t *testing.T) {
	srv, hits := okServer(t)
	port := mustURL(t, srv.URL).Port()
	var answer atomic.Value
	answer.Store("127.0.0.1")
	l := NewLoader()
	l.LookupIP = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "rebind.test" {
			return []netip.Addr{netip.MustParseAddr(answer.Load().(string))}, nil
		}
		return nil, errors.New("no such host")
	}
	// The attacker's page was loaded from a public address.
	l.spaces.record("rebind.test", AddressPublic)
	page := mustURL(t, "http://rebind.test:"+port+"/page")
	for _, dest := range []Destination{DestEmpty, DestImage, DestIframe} {
		if _, err := get(t, l, "http://rebind.test:"+port+"/data", func(r *Request) { r.Initiator = page; r.Dest = dest }); !errors.Is(err, ErrLocalNetworkAccess) {
			t.Errorf("rebound same-host request (%v): err = %v", dest, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("rebinding reached the private server %d times", hits.Load())
	}
	// A later connection at a private address (a typed navigation) does
	// not make the host's documents private: public is sticky.
	if _, err := get(t, l, "http://rebind.test:"+port+"/"); err != nil {
		t.Fatalf("typed navigation: %v", err)
	}
	if s := l.HostAddressSpace("rebind.test"); s != AddressPublic {
		t.Errorf("rebind.test became %v", s)
	}
	if _, err := get(t, l, "http://rebind.test:"+port+"/data", func(r *Request) { r.Initiator = page; r.Dest = DestEmpty }); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("after typed navigation: err = %v", err)
	}
}

// A connection opened for a browser-initiated load is never reused for a
// page request that may not reach that address (separate pools).
func TestLocalNetworkNoPooledBypass(t *testing.T) {
	srv, hits := okServer(t)
	port := mustURL(t, srv.URL).Port()
	l := NewLoader()
	l.LookupIP = lookupTo(map[string]string{"router.test": "127.0.0.1"})
	for i := 0; i < 2; i++ { // typed navigations: keep-alive connection
		if _, err := get(t, l, "http://router.test:"+port+"/"); err != nil {
			t.Fatal(err)
		}
	}
	before := hits.Load()
	_, err := get(t, l, "http://router.test:"+port+"/cgi", func(r *Request) {
		r.Initiator = mustURL(t, "https://evil.example/")
		r.Method = "POST"
	})
	if !errors.Is(err, ErrLocalNetworkAccess) || hits.Load() != before {
		t.Errorf("pooled connection reused: err = %v, hits %d -> %d", err, before, hits.Load())
	}
}

func TestCloudMetadataBlocked(t *testing.T) {
	srv, _ := okServer(t)
	for _, allow := range []bool{false, true} {
		l := NewLoader()
		l.AllowPrivateNetwork = allow
		l.LookupIP = lookupTo(map[string]string{"metadata.test": "169.254.169.254", "metadata6.test": "fd00:ec2::254"})
		for _, u := range []string{"http://169.254.169.254/latest/meta-data/", "http://metadata.test/computeMetadata/v1/",
			"http://metadata6.test/", "http://[fd00:ec2::254]/", "http://[::ffff:169.254.169.254]/"} {
			// page-initiated from a loopback page, which may otherwise
			// reach every address
			_, err := get(t, l, u, func(r *Request) { r.Initiator = mustURL(t, srv.URL); r.Dest = DestEmpty })
			if !errors.Is(err, ErrCloudMetadata) {
				t.Errorf("allow=%v %s: err = %v", allow, u, err)
			}
			_, err = get(t, l, u, func(r *Request) { r.Initiator = mustURL(t, srv.URL); r.Dest = DestDocument })
			if !errors.Is(err, ErrCloudMetadata) {
				t.Errorf("allow=%v %s top-level navigation: err = %v", allow, u, err)
			}
		}
	}
}

// Through a proxy the dialer connects to the proxy (often on loopback),
// not to the target: that must not count as a local-network request,
// while IP-literal targets are still checked.
func TestLocalNetworkProxy(t *testing.T) {
	var seen atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.URL.String())
		io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	pu := mustURL(t, proxy.URL)
	var spaces hostSpaces
	g := newGuardDialer(classPublic, &spaces, nil)
	tr := NewTransport()
	tr.DialContext = g.DialContext
	tr.Proxy = g.proxyFunc(func(*http.Request) (*url.URL, error) { return pu, nil })
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	do := func(target string) (*http.Response, error) {
		ctx, _ := withDialInfo(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "GET", target, nil)
		return c.Do(req)
	}
	resp, err := do("http://public.example/x")
	if err != nil {
		t.Fatalf("proxied public request: %v", err)
	}
	resp.Body.Close()
	if s, _ := seen.Load().(string); s != "http://public.example/x" {
		t.Errorf("proxy saw %q", s)
	}
	for _, target := range []string{"http://127.0.0.1:8080/", "http://localhost/", "http://192.168.0.1/", "http://169.254.169.254/"} {
		if _, err := do(target); !errors.Is(err, ErrLocalNetworkAccess) && !errors.Is(err, ErrCloudMetadata) {
			t.Errorf("proxied %s: err = %v", target, err)
		}
	}
	// Without the proxy mark the same dial to loopback is refused.
	g2 := newGuardDialer(classPublic, &spaces, nil)
	if _, err := g2.DialContext(context.Background(), "tcp", pu.Host); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("unmarked dial to loopback: %v", err)
	}
}

func TestHostSpacesBounded(t *testing.T) {
	var h hostSpaces
	h.record("a.test", AddressPublic)
	h.record("a.test", AddressPrivate)
	if s, _ := h.get("a.test"); s != AddressPublic {
		t.Errorf("public not sticky: %v", s)
	}
	h.record("b.test", AddressPrivate)
	h.record("b.test", AddressLoopback)
	if s, _ := h.get("b.test"); s != AddressPrivate {
		t.Errorf("private host became %v", s)
	}
	h.record("c.test", AddressLoopback)
	h.record("c.test", AddressPrivate)
	if s, _ := h.get("c.test"); s != AddressPrivate {
		t.Errorf("c.test = %v", s)
	}
	for i := 0; i < maxHostSpaces+100; i++ {
		h.record("h"+strconv.Itoa(i)+".test", AddressPrivate)
	}
	if len(h.m) > maxHostSpaces {
		t.Errorf("hostSpaces grew to %d", len(h.m))
	}
	// A forgotten name is public as an initiator.
	l := &Loader{}
	if s := l.HostAddressSpace("unknown.test"); s != AddressPublic {
		t.Errorf("unknown host = %v", s)
	}
}
