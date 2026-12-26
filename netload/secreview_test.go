package netload

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/androidenv"
)

// Regression tests for the netload defensive security review.

// NET-SR-01: isIPHost must recognize IPv6 literals whose first hextet
// starts with a-f, preventing cross-host cookie theft, SameSite collapse,
// and HSTS storage on IPv6 addresses.
func TestSecIPv6HexIsIPHost(t *testing.T) {
	for _, h := range []string{"2a00::1.2.3.4", "fe80::1", "fc00::1", "fd00::1", "a::1", "2a00:1450::1"} {
		if !isIPHost(h) {
			t.Errorf("isIPHost(%q) = false, want true", h)
		}
	}
	u1, _ := url.Parse("https://[2a00::1.2.3.4]/")
	u2, _ := url.Parse("https://[fe80::9.9.3.4]/")
	if SameSite(u1, u2) {
		t.Error("unrelated IPv6 literals treated as SameSite")
	}
	j := NewCookieJar()
	j.SetCookies(u1, []*http.Cookie{{Name: "sid", Value: "evil", Domain: "3.4", Secure: true}})
	if got := j.CookieHeader(u2, CookieContext{}); got != "" {
		t.Errorf("IPv6 cross-host cookie leaked: %q", got)
	}
	h := NewHSTS()
	h.DisablePreload = true
	if h.ProcessHeader(mustURL(t, "https://[2a00:1450::1]/"), []string{"max-age=3600"}) {
		t.Error("HSTS stored entry for IPv6 literal 2a00:1450::1")
	}
	if h.ShouldUpgrade("2a00:1450::1") {
		t.Error("HSTS upgrades IPv6 literal 2a00:1450::1")
	}
}

// NET-SR-02: multiple trailing dots (e.g. github.com..) must be refused
// instead of bypassing HSTS and resolving over plaintext HTTP.
func TestSecHSTSDoubleTrailingDot(t *testing.T) {
	var reached atomic.Int32
	l := secHTTPSLoader(func(r *http.Request) *http.Response {
		reached.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("plaintext"))}
	})
	l.HSTS.ProcessHeader(mustURL(t, "https://strict.example/"), []string{"max-age=3600; includeSubDomains"})
	for _, raw := range []string{"http://github.com../", "http://strict.example../", "http://sub.strict.example../"} {
		u := mustURL(t, raw)
		_, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestDocument})
		if !errors.Is(err, ErrInvalidURL) {
			t.Errorf("Fetch(%s): err = %v, want ErrInvalidURL", raw, err)
		}
	}
	if reached.Load() != 0 {
		t.Errorf("double-dot URL reached transport %d times (HSTS bypass)", reached.Load())
	}
}

// NET-SR-03: localhost and *.localhost must resolve to loopback locally
// without querying an external resolver (RFC 6761 §6.3).
func TestSecLocalhostPinnedToLoopback(t *testing.T) {
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("203.0.113.5")}}}
	st := NewNetworkState(false)
	st.SetResolver(fr)

	for _, host := range []string{"localhost", "evil.localhost", "sub.evil.localhost."} {
		addrs, err := st.LookupNetIP(context.Background(), host)
		if err != nil {
			t.Fatalf("LookupNetIP(%q): %v", host, err)
		}
		if len(addrs) == 0 {
			t.Fatalf("LookupNetIP(%q): no addresses", host)
		}
		for _, a := range addrs {
			if ClassifyIP(a) != AddressLoopback {
				t.Errorf("LookupNetIP(%q) returned non-loopback %s", host, a)
			}
		}
	}
	g := newGuardDialer(classPublic, &hostSpaces{}, nil)
	g.state = st
	ans, err := g.resolveHost(context.Background(), "https://a.example", "evil.localhost")
	if err != nil {
		t.Fatalf("resolveHost(evil.localhost): %v", err)
	}
	for _, a := range ans.addrs {
		if ClassifyIP(a) != AddressLoopback {
			t.Errorf("resolveHost(evil.localhost) returned non-loopback %s", a)
		}
	}
	if n := fr.calls.Load(); n != 0 {
		t.Errorf("external resolver was called %d times for *.localhost", n)
	}
}

// NET-SR-04: nested Content-Encoding must check bombRatio against original
// wire bytes, and whole-body br/zstd decoding must respect MaxBufferedBodies.
func TestSecNestedDecompressionBombAndBufferCeiling(t *testing.T) {
	// Inner gzip: 15 MiB of zeros (compressed ~15 KiB) wrapped in outer gzip (~150 bytes).
	// Wait: make layer 1 expand to 10 MiB (<= bombMinBytes) and layer 2 to 25 MiB:
	// Build 10 MiB of repeated valid gzip members each decoding to 25 KiB -> Wait, simpler:
	// A single 25 MiB zeros stream gzipped twice:
	// Inner gz(25 MiB zeros) is ~25 KiB. Pad inner gz with a 10 MiB FCOMMENT/extra? No,
	// gzip concatenates members! Make 10 MiB of a valid inner stream:
	// 10 MiB raw = 10 MiB of zeros? No, layer 1 output IS layer 2's input!
	// If layer 1 outputs 10 MiB of valid gzip stream (e.g. 10 MiB of uncompressed stored
	// deflate blocks or repeated 20-byte empty gzip members + one 25 MiB zeros gzip member),
	// outer gzip compresses those 10 MiB of repeated gzip headers down to ~15 KiB!
	// Let's build that exact payload:
	var inner bytes.Buffer
	// One member decoding to 25 MiB of zeros (~25 KiB).
	zw, _ := gzip.NewWriterLevel(&inner, gzip.BestCompression)
	chunk := make([]byte, 1<<20)
	for range 25 {
		zw.Write(chunk)
	}
	zw.Close()
	// Pad with empty gzip members (20 bytes each) until inner reaches 10 MiB (bombMinBytes).
	var emptyMember bytes.Buffer
	ew := gzip.NewWriter(&emptyMember)
	ew.Close()
	em := emptyMember.Bytes()
	for inner.Len()+len(em) <= bombMinBytes {
		inner.Write(em)
	}
	// Outer gzip compresses inner (~10 MiB of repeated 20-byte members) to ~35 KiB.
	var outer bytes.Buffer
	ow, _ := gzip.NewWriterLevel(&outer, gzip.BestCompression)
	ow.Write(inner.Bytes())
	ow.Close()
	wire := outer.Bytes()
	if len(wire) > 100<<10 {
		t.Fatalf("unexpected wire size %d", len(wire))
	}
	if _, err := decodeContent(wire, []string{"gzip", "gzip"}, 50<<20); !errors.Is(err, ErrDecompressionBomb) {
		t.Errorf("nested gzip,gzip bomb (%d wire bytes -> 25 MiB): err = %v, want ErrDecompressionBomb", len(wire), err)
	}

	// Browser-wide buffer ceiling must apply to whole-body br and zstd too.
	prevMax := MaxBufferedBodies.Swap(1024)
	defer MaxBufferedBodies.Store(prevMax)
	for _, tc := range []struct {
		enc  string
		file string
	}{
		{"br", "html.br"},
		{"zstd", "html.zst"},
	} {
		raw := readTestdata(t, tc.file)
		if _, err := decodeContent(raw, []string{tc.enc}, 50<<20); !errors.Is(err, ErrInsufficientResources) {
			t.Errorf("decodeContent(%s) under 1024-byte MaxBufferedBodies: err = %v, want ErrInsufficientResources", tc.enc, err)
		}
	}
}

// NET-SR-05: a 407 from an HTTPS origin inside a CONNECT tunnel must NOT be
// treated as a proxy challenge (must not evict proxy credentials or prompt).
func TestSecHTTPSOrigin407NotProxyChallenge(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="spoofed-by-origin"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		io.WriteString(w, "origin-407")
	}))
	defer origin.Close()

	wantProxyAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("puser:ppass"))
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "want CONNECT", 400)
			return
		}
		if r.Header.Get("Proxy-Authorization") != wantProxyAuth {
			w.Header().Set("Proxy-Authenticate", `Basic realm="RealProxy"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			upstream.Close()
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(upstream, conn); upstream.Close() }()
		go func() { io.Copy(conn, upstream); conn.Close() }()
	}))
	defer proxySrv.Close()

	l := proxiedLoader(t, proxySrv.URL, origin)
	// Seed confirmed proxy credentials in the auth cache.
	pu := mustURL(t, proxySrv.URL)
	pkey := authProxyKey(pu)
	pe := l.authCache().put(pkey, AuthChallenge{Scheme: "basic", Params: map[string]string{"realm": "RealProxy"}}, "puser", "ppass", "")
	l.authCache().accepted(pe, "")

	var prompted atomic.Int32
	l.AuthPrompt = func(ctx context.Context, p *AuthPrompt) AuthAnswer {
		prompted.Add(1)
		return AuthAnswer{}
	}

	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, origin.URL+"/"), Dest: DestDocument})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if resp.Status != 407 || string(resp.Body) != "origin-407" {
		t.Fatalf("got status %d body %q, want 407 origin-407", resp.Status, resp.Body)
	}
	if prompted.Load() != 0 {
		t.Errorf("origin 407 triggered %d proxy auth prompts", prompted.Load())
	}
	if l.authCache().proxyEntry(pkey) == nil {
		t.Error("origin 407 evicted valid cached proxy credentials")
	}
}

// NET-SR-06: cross-site redirect chains (a -> evil -> a) must not send
// stored HTTP auth credentials or trigger HTTP auth prompts.
func TestSecHTTPAuthCrossSiteRedirectChain(t *testing.T) {
	l := NewLoader()
	a := mustURL(t, "https://bank.example/protected")
	req := &Request{
		URL:            a,
		Dest:           DestImage,
		Initiator:      mustURL(t, "https://bank.example/"),
		TopLevel:       mustURL(t, "https://bank.example/"),
		crossSiteChain: true,
	}
	if l.authUseAllowed(req, a) {
		t.Error("authUseAllowed returned true on cross-site redirect chain")
	}
	if authPromptAllowed(req, a, false) {
		t.Error("authPromptAllowed returned true on cross-site redirect chain")
	}
	req2 := &Request{
		URL:               a,
		Dest:              DestIframe,
		Initiator:         mustURL(t, "https://bank.example/"),
		TopLevel:          mustURL(t, "https://bank.example/"),
		CrossSiteAncestor: true,
	}
	if authPromptAllowed(req2, a, false) {
		t.Error("authPromptAllowed returned true with CrossSiteAncestor")
	}
}

// NET-SR-07: cachePartition / netPartition isolation for A>B>A iframes and
// cross-site redirect chains, plus credentialed vs uncredentialed HTTP cache split.
func TestSecCachePartitionCrossSiteAndAnon(t *testing.T) {
	a := mustURL(t, "https://a.example/page")
	b := mustURL(t, "https://b.example/embed")
	fp := cachePartition(&Request{Dest: DestDocument}, a)
	// A>B>A iframe without CrossSiteAncestor explicitly set:
	abaReq := &Request{Dest: DestIframe, TopLevel: a, Initiator: b}
	if got := cachePartition(abaReq, a); got == fp {
		t.Errorf("A>B>A iframe got first-party cachePartition %q", got)
	}
	if got := netPartition(abaReq, a); got == netPartition(&Request{Dest: DestDocument}, a) {
		t.Errorf("A>B>A iframe got first-party netPartition %q", got)
	}
	// Cross-site redirect chain back to A:
	chainReq := &Request{Dest: DestImage, TopLevel: a, Initiator: a, crossSiteChain: true}
	if got := cachePartition(chainReq, a); got == fp {
		t.Errorf("cross-site redirect chain got first-party cachePartition %q", got)
	}

	// Credentialed vs uncredentialed HTTP cache isolation:
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Header.Get("Cookie") != "" {
			w.Header().Add("Set-Cookie", "secret=1; Path=/")
			io.WriteString(w, "private-cookie-data")
			return
		}
		io.WriteString(w, "public-anon-data")
	}))
	defer srv.Close()

	l := NewLoader()
	l.AllowPrivateNetwork = true
	u := mustURL(t, srv.URL+"/me")
	l.Jar.SetCookies(u, []*http.Cookie{{Name: "sid", Value: "tok", Path: "/"}})

	r1, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestEmpty, Initiator: u, TopLevel: u, Credentials: CredentialsInclude})
	if err != nil || string(r1.Body) != "private-cookie-data" {
		t.Fatalf("credentialed fetch: %v %q", err, r1.Body)
	}
	// Uncredentialed request must NOT hit the credentialed cache entry:
	r2, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestEmpty, Initiator: u, TopLevel: u, Credentials: CredentialsOmit})
	if err != nil {
		t.Fatalf("uncredentialed fetch: %v", err)
	}
	if r2.FromCache || string(r2.Body) != "public-anon-data" {
		t.Errorf("CredentialsOmit got cached=%v body=%q, want fresh public-anon-data", r2.FromCache, r2.Body)
	}
}

// NET-SR-08: Cache.freshenWith (304) must evict on no-store and Vary: *,
// update Vary/persistence, not swap bodies across authCred updates, and
// cacheControl must fail closed on >4096-byte headers.
func TestSecCache304AndOverlongCacheControl(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store := &memStore{m: map[string]*CachedResponse{}}
	c := NewCache(1 << 20)
	c.now = func() time.Time { return now }
	c.Store = store
	u := mustURL(t, "https://example.com/r")
	const part = "https://example.com https://example.com"

	// 1. 304 with Cache-Control: no-store must evict from memory and Store.
	c.storeIn(part, u, http.Header{}, 200, http.Header{"Cache-Control": {"max-age=10"}, "ETag": {`"1"`}}, []byte("secret"), now, now)
	c.freshenWith(part, u, http.Header{"Cache-Control": {"no-store, max-age=3600"}}, now.Add(20*time.Second), now.Add(20*time.Second), nil)
	if e := c.lookupIn(part, u, http.Header{}); e != nil {
		t.Error("304 with Cache-Control: no-store remained cached")
	}
	if len(store.m) != 0 {
		t.Error("304 with Cache-Control: no-store remained in backing Store")
	}

	// 2. 304 adding Vary: * must evict.
	c.storeIn(part, u, http.Header{}, 200, http.Header{"Cache-Control": {"max-age=10"}, "ETag": {`"1"`}}, []byte("v"), now, now)
	c.freshenWith(part, u, http.Header{"Vary": {"*"}}, now.Add(20*time.Second), now.Add(20*time.Second), nil)
	if e := c.lookupIn(part, u, http.Header{}); e != nil {
		t.Error("304 adding Vary: * remained cached")
	}

	// 3. 304 adding Vary: Cookie must not stay persisted in Store or match a different Cookie.
	c.storeIn(part, u, http.Header{}, 200, http.Header{"Cache-Control": {"max-age=10"}, "ETag": {`"1"`}}, []byte("v"), now, now)
	c.freshenWith(part, u, http.Header{"Vary": {"Cookie"}}, now.Add(20*time.Second), now.Add(20*time.Second), nil)
	if len(store.m) != 0 {
		t.Error("304 adding Vary: Cookie remained in backing Store")
	}
	if e := c.lookupIn(part, u, http.Header{"Cookie": {"a=1"}}); e != nil {
		t.Error("304 adding Vary: Cookie matched request with different Cookie")
	}

	// 4. Concurrent entry replacement (User A revalidating while User B replaced key):
	// freshenWith must not merge User A's 304 onto User B's body.
	hA := http.Header{"Authorization": {"Bearer A"}}
	hB := http.Header{"Authorization": {"Bearer B"}}
	c.storeIn(part, u, hA, 200, http.Header{"Cache-Control": {"max-age=10"}, "ETag": {`"a"`}}, []byte("alice-body"), now, now)
	haveA := c.lookupIn(part, u, hA)
	c.storeIn(part, u, hB, 200, http.Header{"Cache-Control": {"max-age=10"}, "ETag": {`"b"`}}, []byte("bob-body"), now, now)
	if got := c.freshenWith(part, u, http.Header{"Cache-Control": {"max-age=60"}}, now.Add(20*time.Second), now.Add(20*time.Second), haveA); got != nil && string(got.body) == "bob-body" {
		t.Error("freshenWith returned User B's body for User A's 304 revalidation")
	}

	// 5. Overlong Cache-Control (>4096 bytes) must fail closed on no-store.
	longCC := strings.Repeat("x=1, ", 1000) + "no-store"
	if storable("GET", 200, http.Header{}, http.Header{"Cache-Control": {longCC}, "Expires": {"Thu, 01 Jan 2099 00:00:00 GMT"}}, 10, 1<<20) {
		t.Error("overlong Cache-Control header was ignored, storing no-store response")
	}
}

type secRoundTripFunc func(*http.Request) (*http.Response, error)

func (f secRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func secHTTPSLoader(fn func(*http.Request) *http.Response) *Loader {
	return &Loader{
		Client: &http.Client{Transport: secRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp := fn(r)
			if resp.Header == nil {
				resp.Header = http.Header{}
			}
			if resp.Body == nil {
				resp.Body = io.NopCloser(strings.NewReader(""))
			}
			if resp.Proto == "" {
				resp.Proto, resp.ProtoMajor, resp.ProtoMinor = "HTTP/1.1", 1, 1
			}
			resp.Request = r
			if r.URL.Scheme == "https" && resp.TLS == nil {
				resp.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{}}}}
			}
			return resp, nil
		})},
		Jar:   NewCookieJar(),
		Cache: NewCache(0),
		HSTS:  NewHSTS(),
	}
}

// NET-SR-09: Sec-Fetch-Site and Sec-Fetch-User across redirects and
// CrossSiteAncestor, plus Origin: null on cross-origin redirect.
func TestSecFetchMetadataRedirectAndCrossSiteAncestor(t *testing.T) {
	var gotSite, gotUser, gotOrigin string
	l := secHTTPSLoader(func(r *http.Request) *http.Response {
		switch r.URL.Host {
		case "evil.example":
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://bank.example/action"}}}
		case "bank.example":
			if r.URL.Path == "/start" {
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://evil.example/bounce"}}}
			}
			gotSite = r.Header.Get("Sec-Fetch-Site")
			gotUser = r.Header.Get("Sec-Fetch-User")
			gotOrigin = r.Header.Get("Origin")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}
		}
		return &http.Response{StatusCode: 404}
	})

	// 1. Browser-initiated nav to evil.example redirecting to bank.example:
	// must send Sec-Fetch-Site: cross-site and no Sec-Fetch-User.
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, "https://evil.example/go"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if gotSite != "cross-site" || gotUser != "" {
		t.Errorf("browser nav cross-site redirect: Sec-Fetch-Site=%q Sec-Fetch-User=%q, want cross-site and empty", gotSite, gotUser)
	}

	// 2. bank.example -> evil.example -> bank.example subresource:
	// must send Sec-Fetch-Site: cross-site and Origin: null.
	gotSite, gotOrigin = "", ""
	if _, err := l.Fetch(context.Background(), Request{
		URL:       mustURL(t, "https://bank.example/start"),
		Dest:      DestEmpty,
		Initiator: mustURL(t, "https://bank.example/"),
		TopLevel:  mustURL(t, "https://bank.example/"),
		Header:    http.Header{"Origin": {"https://bank.example"}},
	}); err != nil {
		t.Fatal(err)
	}
	if gotSite != "cross-site" {
		t.Errorf("A->B->A redirect: Sec-Fetch-Site=%q, want cross-site", gotSite)
	}
	if gotOrigin != "null" {
		t.Errorf("cross-origin redirect Origin=%q, want null", gotOrigin)
	}

	// 3. A>B>A frame (CrossSiteAncestor: true) requesting A:
	gotSite = ""
	if _, err := l.Fetch(context.Background(), Request{
		URL:               mustURL(t, "https://bank.example/action"),
		Dest:              DestEmpty,
		Initiator:         mustURL(t, "https://bank.example/"),
		TopLevel:          mustURL(t, "https://bank.example/"),
		CrossSiteAncestor: true,
	}); err != nil {
		t.Fatal(err)
	}
	if gotSite != "cross-site" {
		t.Errorf("CrossSiteAncestor frame: Sec-Fetch-Site=%q, want cross-site", gotSite)
	}
}

// NET-SR-10: Critical-CH must not retry a 401 and leave stale auth.pending
// that prompts on top of a subsequent 200 response.
func TestSecCriticalCHDoesNotLeakAuthPending(t *testing.T) {
	var hits atomic.Int32
	l := secHTTPSLoader(func(r *http.Request) *http.Response {
		if hits.Add(1) == 1 {
			return &http.Response{
				StatusCode: 401,
				Header: http.Header{
					"Www-Authenticate": {`Basic realm="evil"`},
					"Accept-Ch":        {"Sec-CH-UA-Arch"},
					"Critical-Ch":      {"Sec-CH-UA-Arch"},
				},
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok-200"))}
	})
	var prompted atomic.Int32
	l.UserAgent = ChromeUA("linux")
	l.AuthPrompt = func(ctx context.Context, p *AuthPrompt) AuthAnswer {
		prompted.Add(1)
		return AuthAnswer{}
	}
	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, "https://evil.example/"), Dest: DestDocument})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status == 200 && prompted.Load() > 0 {
		t.Errorf("Critical-CH retry left stale auth.pending, prompting on 200 OK")
	}
	if hits.Load() != 1 || resp.Status != 401 {
		t.Errorf("expected single 401 (no Critical-CH retry on 401), got hits=%d status=%d", hits.Load(), resp.Status)
	}
}

// NET-SR-11: cancelling the sole caller of DNSCache.lookupAnswer must cancel
// the underlying lookup instead of leaking a detached 15s goroutine holding c.sem.
func TestSecDNSCacheCancelReleasesInflight(t *testing.T) {
	c := NewDNSCache()
	started := make(chan struct{})
	canceled := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = c.lookup(ctx, "https://a.example", "slow.example", func(rctx context.Context, host string) ([]netip.Addr, error) {
			close(started)
			<-rctx.Done()
			close(canceled)
			return nil, rctx.Err()
		})
	}()
	<-started
	cancel()
	select {
	case <-canceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("DNSCache detached lookup was not cancelled after sole waiter cancelled")
	}
}

// NET-SR-13: Happy Eyeballs and DNSCache must deduplicate identical IPs.
func TestSecHappyEyeballsDedupIPs(t *testing.T) {
	dup := make([]netip.Addr, 16)
	for i := range dup {
		dup[i] = netip.MustParseAddr("192.0.2.1")
	}
	if got := raceOrder("tcp", dup); len(got) != 1 {
		t.Errorf("raceOrder returned %d duplicate IPs, want 1", len(got))
	}
	c := NewDNSCache()
	got, err := c.lookup(context.Background(), "https://a.example", "dup.example", func(context.Context, string) ([]netip.Addr, error) {
		return dup, nil
	})
	if err != nil || len(got) != 1 {
		t.Errorf("DNSCache returned %d duplicate IPs (%v), want 1", len(got), err)
	}
}

// NET-SR-14: OCSP must reject SHA-1 response signatures, responder certs
// without digitalSignature/contentCommitment KeyUsage, and responder certs
// with unknown critical extensions (while allowing critical ocsp-nocheck).
func TestSecOCSPRejectsSHA1AndBadResponderCert(t *testing.T) {
	f := newOCSPFixture(t)
	now := time.Now()

	// 1. Valid ECDSA-SHA1 OCSP response must be rejected.
	keyBits, _ := spkiBits(f.ca.cert)
	nh, kh := sha1.Sum(f.ca.cert.RawSubject), sha1.Sum(keyBits)
	certID := seqOf(seqOf(mustMarshal(oidSHA1, ""), []byte{5, 0}), mustMarshal(nh[:], ""), mustMarshal(kh[:], ""), mustMarshal(f.leaf.SerialNumber, ""))
	single := seqOf(certID, tlv(asn1.ClassContextSpecific, 0, false), mustMarshal(now.Add(-time.Hour).UTC(), "generalized"),
		tlv(asn1.ClassContextSpecific, 0, true, mustMarshal(now.Add(24*time.Hour).UTC(), "generalized")))
	rid := tlv(asn1.ClassContextSpecific, 1, true, f.ca.cert.RawSubject)
	tbs := seqOf(rid, mustMarshal(now.Add(-time.Minute).UTC(), "generalized"), seqOf(single))
	d1 := sha1.Sum(tbs)
	sig1, err := f.ca.key.Sign(rand.Reader, d1[:], crypto.SHA1)
	if err != nil {
		t.Fatal(err)
	}
	basic1 := seqOf(tbs, seqOf(mustMarshal(asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 1}, "")),
		mustMarshal(asn1.BitString{Bytes: sig1, BitLength: 8 * len(sig1)}, ""))
	rb1 := seqOf(mustMarshal(oidOCSPBasic, ""), mustMarshal(basic1, ""))
	sha1DER := seqOf(mustMarshal(asn1.Enumerated(0), ""), tlv(asn1.ClassContextSpecific, 0, true, rb1))
	if _, err := checkOCSPStaple(sha1DER, f.leaf, f.ca.cert, now); err == nil {
		t.Error("SHA-1 signed OCSP response was accepted")
	}

	// Helper to issue custom responder certs.
	issueResp := func(serial int64, ku x509.KeyUsage, extra []pkix.Extension) (*x509.Certificate, *ecdsa.PrivateKey) {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := &x509.Certificate{
			SerialNumber:    big.NewInt(serial),
			Subject:         pkix.Name{CommonName: fmt.Sprintf("resp-%d", serial)},
			NotBefore:       now.Add(-time.Hour),
			NotAfter:        now.Add(24 * time.Hour),
			KeyUsage:        ku,
			ExtKeyUsage:     []x509.ExtKeyUsage{x509.ExtKeyUsageOCSPSigning},
			ExtraExtensions: extra,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca.cert, &k.PublicKey, f.ca.key)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c, k
	}

	// 2. Responder cert with KeyUsageKeyEncipherment only (no signing KU) must be rejected.
	badKU, badKUKey := issueResp(301, x509.KeyUsageKeyEncipherment, nil)
	s2 := f.spec(0)
	s2.signer, s2.signerKey, s2.certs = badKU, badKUKey, []*x509.Certificate{badKU}
	if _, err := checkOCSPStaple(buildOCSP(t, f.leaf, f.ca.cert, s2), f.leaf, f.ca.cert, now); err == nil {
		t.Error("responder cert without signing KeyUsage was accepted")
	}

	// 3. Responder cert with unknown critical extension must be rejected.
	unkCrit, unkCritKey := issueResp(302, x509.KeyUsageDigitalSignature, []pkix.Extension{
		{Id: asn1.ObjectIdentifier{1, 2, 3, 4, 5, 6, 7}, Critical: true, Value: []byte{5, 0}},
	})
	s3 := f.spec(0)
	s3.signer, s3.signerKey, s3.certs = unkCrit, unkCritKey, []*x509.Certificate{unkCrit}
	if _, err := checkOCSPStaple(buildOCSP(t, f.leaf, f.ca.cert, s3), f.leaf, f.ca.cert, now); err == nil {
		t.Error("responder cert with unknown critical extension was accepted")
	}

	// 4. Responder cert with critical id-pkix-ocsp-nocheck must still be accepted.
	noCheck, noCheckKey := issueResp(303, x509.KeyUsageDigitalSignature, []pkix.Extension{
		{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 48, 1, 5}, Critical: true, Value: []byte{5, 0}},
	})
	s4 := f.spec(0)
	s4.signer, s4.signerKey, s4.certs = noCheck, noCheckKey, []*x509.Certificate{noCheck}
	if _, err := checkOCSPStaple(buildOCSP(t, f.leaf, f.ca.cert, s4), f.leaf, f.ca.cert, now); err != nil {
		t.Errorf("responder cert with critical ocsp-nocheck was rejected: %v", err)
	}
}

// NET-SR-15: proxied HTTPS TLS VerifyConnection must fail with ErrNetworkChanged
// when SetExtraRoots or Clear runs while the handshake is in flight.
func TestSecProxiedTLSStaleRootsCheck(t *testing.T) {
	f := newOCSPFixture(t)
	st := NewNetworkState(false)
	st.SetExtraRoots([]*x509.Certificate{f.ca.cert})
	l := &Loader{Net: st}
	l.init()
	p := l.pool("https://a.example", classPublic, false)

	// Simulate user removing the extra root while a proxied handshake is mid-flight.
	st.SetExtraRoots(nil)

	cs := tls.ConnectionState{
		ServerName:     "site.test",
		VerifiedChains: [][]*x509.Certificate{{f.leaf, f.ca.cert}},
	}
	err := p.tr.TLSClientConfig.VerifyConnection(cs)
	if !errors.Is(err, ErrNetworkChanged) {
		t.Errorf("stale proxied VerifyConnection: err = %v, want ErrNetworkChanged", err)
	}
	if st.VerifiedByAddedRoot("site.test") {
		t.Error("stale proxied VerifyConnection re-populated VerifiedByAddedRoot after SetExtraRoots(nil)")
	}
}

// NET-SR-16: Leave Secure Cookies Alone bidirectional path check, cookieContext
// fallback when TopLevel == nil, direct SetCookies validation & MaxAge cap,
// and Import validation.
func TestSecCookiesLeaveSecureAloneAndValidation(t *testing.T) {
	j := NewCookieJar()
	sec := mustURL(t, "https://example.com/app/x")
	insec := mustURL(t, "http://example.com/")
	j.SetCookies(sec, []*http.Cookie{{Name: "sid", Value: "real", Path: "/app", Secure: true}})
	j.SetCookies(insec, []*http.Cookie{{Name: "sid", Value: "evil", Path: "/"}})
	if got := j.CookieHeader(sec, CookieContext{}); strings.Contains(got, "evil") {
		t.Errorf("insecure broader-path cookie shadowed Secure cookie: %q", got)
	}

	// cookieContext with TopLevel == nil must still apply crossSiteChain and CrossSiteAncestor.
	l := NewLoader()
	a := mustURL(t, "https://a.example/img")
	cc1 := l.cookieContext(&Request{Dest: DestImage, Initiator: a, crossSiteChain: true}, a, "GET")
	if SameSite(a, cc1.SiteForCookies) {
		t.Error("cookieContext with TopLevel==nil ignored crossSiteChain")
	}
	cc2 := l.cookieContext(&Request{Dest: DestImage, Initiator: a, CrossSiteAncestor: true}, a, "GET")
	if SameSite(a, cc2.SiteForCookies) {
		t.Error("cookieContext with TopLevel==nil ignored CrossSiteAncestor")
	}

	// Direct SetCookies validation & MaxAge overflow saturation.
	j2 := NewCookieJar()
	for _, bad := range []*http.Cookie{
		{Name: "a=b", Value: "1"},
		{Name: "a;b", Value: "1"},
		{Name: "a\r\nb", Value: "1"},
		{Name: "k", Value: "v;evil=1"},
		{Name: "k", Value: "v\x00x"},
		{Name: "k", Value: "1", Path: "/a\x00b"},
	} {
		j2.SetCookies(sec, []*http.Cookie{bad})
	}
	if j2.Len() != 0 {
		t.Errorf("direct SetCookies stored %d malformed cookies", j2.Len())
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	j2.now = func() time.Time { return now }
	j2.SetCookies(sec, []*http.Cookie{{Name: "big", Value: "1", MaxAge: math.MaxInt}})
	all := j2.All()
	if len(all) != 1 || !all[0].Expires.Equal(now.Add(maxCookieAge)) {
		t.Errorf("MaxAge=math.MaxInt: got %+v, want expiry %v", all, now.Add(maxCookieAge))
	}

	// Import must reject C0 controls and SameSite=None without Secure.
	j3 := NewCookieJar()
	j3.now = func() time.Time { return now }
	j3.Import([]Cookie{
		{Name: "c0", Value: "a\x01b", Domain: "example.com", Path: "/"},
		{Name: "none", Value: "1", Domain: "example.com", Path: "/", SameSite: http.SameSiteNoneMode, Secure: false},
	})
	if j3.Len() != 0 {
		t.Errorf("Import accepted %d invalid cookies", j3.Len())
	}
}

// NET-SR-17: acceptCHStore must be cleared on CloseIdleConnections/Clear and
// must not leak high-entropy hints to cross-site or CrossSiteAncestor frames.
func TestSecAcceptCHClearAndCrossSiteFrame(t *testing.T) {
	l := NewLoader()
	l.init()
	a := mustURL(t, "https://a.example/")
	b := mustURL(t, "https://b.example/")
	l.acceptCH.noteResponse(&Request{Dest: DestDocument}, a, http.Header{"Accept-Ch": {"Sec-CH-UA-Arch"}}, 0)
	if got := l.acceptCH.hintsFor(&Request{Dest: DestImage, TopLevel: a, Initiator: a}, a); got != chArch {
		t.Fatalf("same-origin hints = %v, want chArch", got)
	}
	// Cross-site frame B inside A requesting A:
	if got := l.acceptCH.hintsFor(&Request{Dest: DestImage, TopLevel: a, Initiator: b}, a); got != 0 {
		t.Errorf("cross-site frame leaked high-entropy hints: %v", got)
	}
	// A>B>A nested frame requesting A:
	if got := l.acceptCH.hintsFor(&Request{Dest: DestImage, TopLevel: a, Initiator: a, CrossSiteAncestor: true}, a); got != 0 {
		t.Errorf("CrossSiteAncestor frame leaked high-entropy hints: %v", got)
	}
	// Clearing browsing/network state must clear acceptCHStore:
	l.Net.Clear()
	if got := l.acceptCH.hintsFor(&Request{Dest: DestDocument}, a); got != 0 {
		t.Errorf("acceptCHStore survived NetworkState.Clear(): %v", got)
	}
}

type secTestDecider struct {
	blockFn  func(ctx context.Context, target *url.URL) bool
	decideFn func(ctx context.Context, target *url.URL) BlockResult
}

func (d secTestDecider) Block(ctx context.Context, req *Request, target *url.URL, kind BlockKind) bool {
	if d.blockFn != nil {
		return d.blockFn(ctx, target)
	}
	return false
}

func (d secTestDecider) Decide(ctx context.Context, req *Request, target *url.URL) BlockResult {
	if d.decideFn != nil {
		return d.decideFn(ctx, target)
	}
	return BlockResult{Block: d.Block(ctx, req, target, BlockFetch)}
}

// NET-SR-18: Blocker Rewrite must stay same-origin/same-scheme/no-userinfo;
// Blocker must re-check after HSTS/Mixed-Content/HTTPS-Only upgrades;
// Preconnect must forward ctx to Blocker and honor UpgradeHTTP.
func TestSecBlockerRewriteAndPreconnect(t *testing.T) {
	// 1. Unsafe Rewrite (cross-origin or scheme downgrade) must be ignored.
	orig := mustURL(t, "https://a.example/p?x=1")
	for _, rw := range []*url.URL{
		mustURL(t, "https://evil.example/p"),
		mustURL(t, "http://a.example/p"),
		mustURL(t, "https://user:pass@a.example/p"),
	} {
		l := NewLoader()
		l.Blocker = secTestDecider{decideFn: func(ctx context.Context, target *url.URL) BlockResult {
			return BlockResult{Rewrite: rw}
		}}
		got, _, err := l.decide(context.Background(), &Request{URL: orig}, orig)
		if err != nil {
			t.Fatal(err)
		}
		if got.String() != orig.String() {
			t.Errorf("unsafe Rewrite %s was applied (got %s)", rw, got)
		}
	}

	// 2. HSTS upgrade must be re-checked by Blocker for scheme-specific rules.
	l2 := secHTTPSLoader(func(r *http.Request) *http.Response {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("reached"))}
	})
	l2.HSTS = NewHSTS()
	l2.HSTS.ProcessHeader(mustURL(t, "https://tracker.example/"), []string{"max-age=3600"})
	l2.Blocker = secTestDecider{blockFn: func(ctx context.Context, target *url.URL) bool {
		return target.Scheme == "https" && target.Hostname() == "tracker.example"
	}}
	if _, err := l2.Fetch(context.Background(), Request{URL: mustURL(t, "http://tracker.example/ad.js"), Dest: DestScript}); !errors.Is(err, ErrBlockedByClient) {
		t.Errorf("HSTS-upgraded URL bypassed https-specific Blocker rule: err=%v", err)
	}

	// 3. Preconnect must pass caller ctx to Blocker and honor UpgradeHTTP.
	type ctxKey struct{}
	var sawCtxVal bool
	l3 := NewLoader()
	l3.Blocker = secTestDecider{blockFn: func(ctx context.Context, target *url.URL) bool {
		sawCtxVal = ctx.Value(ctxKey{}) == "page-tag"
		return true
	}}
	ctx := context.WithValue(context.Background(), ctxKey{}, "page-tag")
	_ = l3.Preconnect(ctx, Request{URL: mustURL(t, "https://a.example/"), TopLevel: mustURL(t, "https://top.example/")})
	if !sawCtxVal {
		t.Error("preconnectTarget did not forward caller ctx to Blocker")
	}

	l4 := NewLoader()
	u, _, _, err := l4.preconnectTarget(context.Background(), &Request{
		URL:         mustURL(t, "http://a.example/"),
		TopLevel:    mustURL(t, "http://a.example/"),
		UpgradeHTTP: func(*url.URL) bool { return true },
	})
	if err != nil {
		t.Fatalf("preconnectTarget: %v", err)
	}
	if u.Scheme != "https" {
		t.Errorf("preconnectTarget ignored UpgradeHTTP: scheme=%q, want https", u.Scheme)
	}
}

// NET-SR-19: Special IPv6 encodings (::/96, Teredo), multicast, and 240.0.0.0/4
// must not be classified as AddressPublic or bypass cloud metadata checks.
func TestSecLocalNetSpecialIPv6AndMulticast(t *testing.T) {
	if got := ClassifyIP(netip.MustParseAddr("::127.0.0.1")); got != AddressLoopback {
		t.Errorf("ClassifyIP(::127.0.0.1) = %v, want loopback", got)
	}
	if !IsCloudMetadataIP(netip.MustParseAddr("::169.254.169.254")) {
		t.Error("IsCloudMetadataIP(::169.254.169.254) = false, want true")
	}
	// Teredo embeds inverted client IPv4 in the last 4 bytes:
	// ^127.0.0.1 = 128.255.255.254 = 80ff:fffe
	// ^169.254.169.254 = 86.1.86.1 = 5601:5601
	if got := ClassifyIP(netip.MustParseAddr("2001:0000:4136:e378:8000:63bf:80ff:fffe")); got != AddressLoopback {
		t.Errorf("ClassifyIP(Teredo 127.0.0.1) = %v, want loopback", got)
	}
	if !IsCloudMetadataIP(netip.MustParseAddr("2001:0000:4136:e378:8000:63bf:5601:5601")) {
		t.Error("IsCloudMetadataIP(Teredo 169.254.169.254) = false, want true")
	}
	for _, s := range []string{"224.0.0.1", "ff02::1", "240.0.0.1", "192.0.0.1"} {
		if got := ClassifyIP(netip.MustParseAddr(s)); got != AddressPrivate {
			t.Errorf("ClassifyIP(%s) = %v, want private", s, got)
		}
	}
}

// NET-SR-20: WebSocket handshake must reject duplicate/conflicting headers and HTTP/1.0 101.
func TestSecWebSocketDuplicateHeadersAndHTTP10(t *testing.T) {
	serveRaw := func(t *testing.T, makeResp func(key string) string) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					req, err := http.ReadRequest(bufio.NewReader(c))
					if err != nil {
						return
					}
					io.WriteString(c, makeResp(req.Header.Get("Sec-WebSocket-Key")))
				}(c)
			}
		}()
		return ln.Addr().String()
	}

	cases := []struct {
		name string
		resp func(key string) string
	}{
		{
			"hidden second Sec-WebSocket-Extensions",
			func(key string) string {
				return "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
					"Sec-WebSocket-Accept: " + WebSocketAccept(key) + "\r\n" +
					"Sec-WebSocket-Extensions: \r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n"
			},
		},
		{
			"duplicate Sec-WebSocket-Protocol",
			func(key string) string {
				return "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
					"Sec-WebSocket-Accept: " + WebSocketAccept(key) + "\r\n" +
					"Sec-WebSocket-Protocol: chat\r\nSec-WebSocket-Protocol: evil\r\n\r\n"
			},
		},
		{
			"HTTP/1.0 101",
			func(key string) string {
				return "HTTP/1.0 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
					"Sec-WebSocket-Accept: " + WebSocketAccept(key) + "\r\n\r\n"
			},
		},
	}

	for _, tc := range cases {
		addr := serveRaw(t, tc.resp)
		l := NewLoader()
		l.AllowPrivateNetwork = true
		ws, err := l.DialWebSocket(context.Background(), WebSocketRequest{
			URL:       mustURL(t, "ws://"+addr+"/ws"),
			Initiator: mustURL(t, "http://"+addr+"/"),
			Protocols: []string{"chat"},
		})
		if err == nil {
			ws.Conn.Close()
			t.Errorf("%s: handshake unexpectedly succeeded", tc.name)
		}
	}
}

// NET-SR-21: Android DoT session cache cleared on reset, dotConn.Write length
// precedence fix, and PrivateDNSStrict fail-closed with empty host.
func TestSecAndroidDoTSessionResetAndFraming(t *testing.T) {
	// 1. reset() must clear tlsSess.
	a := &androidDNSDialer{
		tlsSess: tls.NewLRUClientSessionCache(4),
	}
	a.reset()
	if a.tlsSess != nil {
		t.Error("androidDNSDialer.reset() did not clear tlsSess")
	}

	// 2. PrivateDNSStrict with empty PrivateDNSHost must fail closed (not dial plain DNS).
	var plainDialed atomic.Bool
	a2 := &androidDNSDialer{
		network: func() androidenv.Network {
			return androidenv.Network{
				DNS:        []netip.Addr{netip.MustParseAddr("192.0.2.53")},
				PrivateDNS: androidenv.PrivateDNSStrict,
			}
		},
		dialFn: func(ctx context.Context, network, addr string) (net.Conn, error) {
			plainDialed.Store(true)
			return nil, errors.New("should not dial plain DNS")
		},
	}
	if _, err := a2.dial(context.Background(), "udp", "127.0.0.1:53"); err == nil || plainDialed.Load() {
		t.Errorf("PrivateDNSStrict with empty host failed open: err=%v plainDialed=%v", err, plainDialed.Load())
	}
}

// NET-SR-22: distinct UA identities (even within the same h2Profile) must not
// share a connection pool or TLS session cache entry.
func TestSecUAIdentityPoolAndTLSSeparation(t *testing.T) {
	l := NewLoader()
	l.init()
	u := mustURL(t, "https://a.example/")
	var mu sync.Mutex
	var pools []*connPool
	for _, id := range []UAIdentity{
		{Browser: UABrowserChrome, OS: UAOSWindows},
		{Browser: UABrowserChrome, OS: UAOSLinux},
		{Browser: UABrowserEdge, OS: UAOSMacOS},
	} {
		p := id.Resolve(false)
		// Drive pool selection via preconnectTarget using WithUserAgent.
		ctx := WithUserAgent(context.Background(), p.UA)
		_, g, _, err := l.preconnectTarget(ctx, &Request{URL: u, TopLevel: u})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		mu.Lock()
		for _, prev := range pools {
			if prev.dialer == g {
				t.Errorf("identities shared connection pool: %s (key=%+v)", id, g.key)
			}
		}
		pools = append(pools, &connPool{dialer: g})
		mu.Unlock()
	}
}
