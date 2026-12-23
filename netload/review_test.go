package netload

// Adversarial tests written during the security review of netload. Each
// test demonstrates a bug that existed before the accompanying fix.

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// reviewLoader returns a loader whose connections all go to one test
// server whatever the URL's host, so tests can use several site names.
func reviewLoader(t *testing.T, h http.Handler) *Loader {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	tr := NewTransport()
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(tr.CloseIdleConnections)
	l := NewLoader()
	l.Client = &http.Client{Transport: tr}
	l.Timeout = 10 * time.Second
	return l
}

func reviewURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := ParseURL(s)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return u
}

// A cross-site frame embedded in a.test must not get a.test's SameSite
// cookies attached to its requests just because the top-level document is
// a.test (CSRF from an embedded third-party frame).
func TestReviewSameSiteCrossSiteFrame(t *testing.T) {
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			w.Header().Add("Set-Cookie", "strict=1; SameSite=Strict")
			w.Header().Add("Set-Cookie", "lax=1")
			w.Header().Add("Set-Cookie", "frame=1; SameSite=Lax")
			return
		}
		io.WriteString(w, r.Header.Get("Cookie"))
	}))
	ctx := context.Background()
	if _, err := l.Fetch(ctx, Request{URL: reviewURL(t, "http://a.test/set"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	top := reviewURL(t, "http://a.test/")
	evil := reviewURL(t, "http://evil.test/frame")
	for _, tc := range []struct {
		name      string
		req       Request
		wantEmpty bool
	}{
		{"same-site subresource", Request{URL: reviewURL(t, "http://a.test/x"), Dest: DestEmpty, Initiator: top, TopLevel: top}, false},
		{"cross-site frame fetch", Request{URL: reviewURL(t, "http://a.test/x"), Dest: DestEmpty, Initiator: evil, TopLevel: top}, true},
		{"cross-site frame POST", Request{URL: reviewURL(t, "http://a.test/x"), Method: "POST", Body: []byte("x"), Dest: DestEmpty, Initiator: evil, TopLevel: top}, true},
		{"cross-site frame navigates itself", Request{URL: reviewURL(t, "http://a.test/x"), Dest: DestIframe, Initiator: evil, TopLevel: top}, true},
		{"data: document in a.test", Request{URL: reviewURL(t, "http://a.test/x"), Dest: DestEmpty, Initiator: reviewURL(t, "data:text/html,x"), TopLevel: top}, true},
	} {
		tc.req.Cache = CacheNoStore
		resp, err := l.Fetch(ctx, tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := string(resp.Body); (got == "") != tc.wantEmpty {
			t.Errorf("%s: Cookie header %q (want empty: %v)", tc.name, got, tc.wantEmpty)
		}
	}
	// The cross-site frame's response must not be able to set SameSite
	// cookies for a.test either.
	before := l.Jar.(*CookieJar).Len()
	if _, err := l.Fetch(ctx, Request{URL: reviewURL(t, "http://a.test/set"), Dest: DestEmpty, Initiator: evil, TopLevel: top, Cache: CacheNoStore}); err != nil {
		t.Fatal(err)
	}
	if after := l.Jar.(*CookieJar).Len(); after != before {
		t.Errorf("jar grew from %d to %d", before, after)
	}
}

// A response fetched with the user's cookies in a first-party context must
// not be handed from the HTTP cache to a cross-site context that would not
// have been allowed to send those cookies.
func TestReviewCachePartitionedBySite(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		if r.URL.Path == "/login" {
			w.Header().Set("Set-Cookie", "sid=secret")
			return
		}
		w.Header().Set("Cache-Control", "max-age=600")
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprintf(w, "var account = %q;", r.Header.Get("Cookie"))
	}))
	ctx := context.Background()
	bank := reviewURL(t, "http://bank.test/")
	if _, err := l.Fetch(ctx, Request{URL: reviewURL(t, "http://bank.test/login"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	first, err := l.Fetch(ctx, Request{URL: reviewURL(t, "http://bank.test/account.js"), Dest: DestScript, Initiator: bank, TopLevel: bank})
	if err != nil || !strings.Contains(string(first.Body), "sid=secret") {
		t.Fatalf("first-party load: %q %v", first.Body, err)
	}
	// Same context again: served from cache.
	again, err := l.Fetch(ctx, Request{URL: reviewURL(t, "http://bank.test/account.js"), Dest: DestScript, Initiator: bank, TopLevel: bank})
	if err != nil || !again.FromCache {
		t.Errorf("same-context reload not cached: %v %v", again, err)
	}
	evil := reviewURL(t, "http://evil.test/")
	for _, req := range []Request{
		{URL: reviewURL(t, "http://bank.test/account.js"), Dest: DestScript, Initiator: evil, TopLevel: evil},
		{URL: reviewURL(t, "http://bank.test/account.js"), Dest: DestScript, Initiator: evil, TopLevel: bank},
		{URL: reviewURL(t, "http://bank.test/account.js"), Dest: DestIframe, Initiator: evil, TopLevel: evil},
	} {
		resp, err := l.Fetch(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(resp.Body), "secret") {
			t.Errorf("cross-site context (initiator %v, top %v, dest %v) received the credentialed cached response %q",
				req.Initiator, req.TopLevel, req.Dest, resp.Body)
		}
	}
	// Invalidate still removes every partition's copy.
	l.Cache.Invalidate(reviewURL(t, "http://bank.test/account.js"))
	if n := l.Cache.Len(); n != 0 {
		t.Errorf("Invalidate left %d entries", n)
	}
}

// Vary must select on the request headers actually sent.
func TestReviewVaryCookie(t *testing.T) {
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=600")
		w.Header().Set("Vary", "Cookie, X-Variant")
		fmt.Fprintf(w, "%s|%s", r.Header.Get("Cookie"), r.Header.Get("X-Variant"))
	}))
	ctx := context.Background()
	u := reviewURL(t, "http://v.test/r")
	fetch := func(variant string) *Response {
		resp, err := l.Fetch(ctx, Request{URL: u, Dest: DestDocument, Header: http.Header{"X-Variant": {variant}}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if r := fetch("a"); string(r.Body) != "|a" || r.FromCache {
		t.Errorf("first: %q cache=%v", r.Body, r.FromCache)
	}
	if r := fetch("a"); string(r.Body) != "|a" || !r.FromCache {
		t.Errorf("second: %q cache=%v", r.Body, r.FromCache)
	}
	if r := fetch("b"); string(r.Body) != "|b" || r.FromCache {
		t.Errorf("other variant: %q cache=%v", r.Body, r.FromCache)
	}
	l.Jar.SetCookies(u, []*http.Cookie{{Name: "k", Value: "v"}})
	if r := fetch("b"); string(r.Body) != "k=v|b" || r.FromCache {
		t.Errorf("after cookie change: %q cache=%v", r.Body, r.FromCache)
	}
}

// Referrer policy values that are not already canonical (case, spaces,
// header lists) must not silently fall back to the default policy, and a
// Referrer-Policy sent with a redirect must apply to the following hops.
func TestReviewReferrerPolicy(t *testing.T) {
	ref := reviewURL(t, "https://a.test/secret/path?token=1")
	target := reviewURL(t, "https://b.test/")
	for _, p := range []string{"No-Referrer", " no-referrer ", "NO-REFERRER", "origin, no-referrer", "same-origin\t"} {
		if got := ReferrerFor(p, ref, target); got != "" {
			t.Errorf("policy %q leaked referrer %q", p, got)
		}
	}
	if got := ReferrerFor("bogus", ref, target); got != "https://a.test/" {
		t.Errorf("unknown policy: %q", got)
	}

	var got []string
	var mu sync.Mutex
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Host+r.URL.Path+" "+r.Header.Get("Referer"))
		mu.Unlock()
		if r.URL.Path == "/hop" {
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Redirect(w, r, "http://other.test/final", 302)
		}
	}))
	_, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://site.test/hop"), Dest: DestDocument,
		Initiator: reviewURL(t, "http://site.test/private?q=1"), ReferrerPolicy: PolicyUnsafeURL})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"site.test/hop http://site.test/private?q=1", "other.test/final "}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("referrers: %q want %q", got, want)
	}
}

// Hosts with forbidden host code points must be rejected by the URL
// parser, not carried around as origins/cookie hosts.
func TestReviewForbiddenHostCodePoints(t *testing.T) {
	for _, s := range []string{
		"http://ex%250dample.test/", "http://ex%250aample.test/", "http://a%2500b.test/",
		"http://a%2509b.test/", "http://a%257fb.test/", "http://a%2520b.test/",
		"http://[fe80::1%25%0d%0aX]/", "http://[fe80::1%25a%20b]/",
	} {
		if u, err := ParseURL(s); err == nil {
			t.Errorf("%q accepted with host %q", s, u.Host)
		}
	}
	for _, s := range []string{"http://ex_ample.test/", "http://xn--bcher-kva.test/", "http://bücher.test/"} {
		if _, err := ParseURL(s); err != nil {
			t.Errorf("%q rejected: %v", s, err)
		}
	}
}

// Redirects may only go to http(s), however the scheme is disguised.
func TestReviewRedirectSchemeEscapes(t *testing.T) {
	passwd := "/etc/passwd"
	locs := []string{
		"file://" + passwd, "FILE://" + passwd, " file://" + passwd, "fi\tle://" + passwd, "\x01file://" + passwd,
		"file:" + passwd, "data:text/html,<script>1</script>", "DaTa:,x", "about:blank", "javascript:alert(1)",
		"blob:http://x/y", "ftp://example.test/", "view-source:http://x/", "custom:abc", "ws://x/", "file:\\\\etc\\passwd",
	}
	RegisterScheme("custom", func(ctx context.Context, req *Request) (*Response, error) {
		return &Response{Status: 200, Body: []byte("custom handler reached")}, nil
	})
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i int
		if _, err := fmt.Sscanf(r.URL.Path, "/r/%d", &i); err == nil && i < len(locs) {
			w.Header()["Location"] = []string{locs[i]}
			w.WriteHeader(302)
			return
		}
		io.WriteString(w, "landed")
	}))
	for i, loc := range locs {
		for _, initiator := range []*url.URL{nil, {Scheme: "file", Path: "/home/user/page.html"}} {
			resp, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, fmt.Sprintf("http://r.test/r/%d", i)),
				Dest: DestDocument, Initiator: initiator})
			// Either netload (ErrBadRedirect) or net/http (unparsable
			// Location) must refuse; nothing may be loaded.
			if err == nil {
				t.Errorf("redirect to %q followed: %v %q", loc, resp.URL, resp.Body)
			}
		}
	}
}

// Request fields must not be able to smuggle extra header lines or use
// methods a browser never issues.
func TestReviewRequestInjection(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" inj="+r.Header.Get("X-Injected")+" cookie="+r.Header.Get("Cookie")+" host="+r.Host)
		mu.Unlock()
	}))
	u := reviewURL(t, "http://h.test/")
	bad := []Request{
		{URL: u, Method: "GET / HTTP/1.1\r\nX-Injected: 1\r\n\r\nGET"},
		{URL: u, Method: "GET\r\nX-Injected: 1"},
		{URL: u, Method: "CONNECT"},
		{URL: u, Method: "connect"},
		{URL: u, Method: "TRACE"},
		{URL: u, Method: "Track"},
		{URL: u, Header: http.Header{"X-A": {"1\r\nX-Injected: 1"}}},
		{URL: u, Header: http.Header{"X-A": {"1\nX-Injected: 1"}}},
		{URL: u, Header: http.Header{"X-A\r\nX-Injected": {"1"}}},
		{URL: u, Header: http.Header{"X-A: 1\r\nX-Injected": {"1"}}},
		{URL: &url.URL{Scheme: "http", Host: "h.test", Path: "/", RawQuery: "a\r\nX-Injected: 1"}},
		{URL: &url.URL{Scheme: "http", Host: "h.test\r\nX-Injected: 1", Path: "/"}},
		{URL: u, Initiator: &url.URL{Scheme: "http", Host: "h.test", Path: "/", RawQuery: "a\r\nX-Injected: 1"}},
	}
	for i, req := range bad {
		req.Cache = CacheNoStore
		if _, err := l.Fetch(context.Background(), req); err == nil {
			t.Errorf("bad request %d accepted", i)
		}
	}
	// Loader-controlled headers supplied by the caller are dropped.
	_, err := l.Fetch(context.Background(), Request{URL: u, Cache: CacheNoStore, Header: http.Header{
		"cookie": {"stolen=1"}, "HOST": {"evil.test"}, "Proxy-Authorization": {"x"}, "Content-Length": {"99"},
		"Transfer-Encoding": {"chunked"}}})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "GET / inj= cookie= host=h.test" {
		t.Errorf("server saw %q", seen)
	}
}

// A Content-Length header alone must not make the client reserve tens of
// megabytes before any body byte has arrived.
func TestReviewContentLengthPrealloc(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < 8; i++ {
		b, err := readLimited(strings.NewReader("tiny"), 50<<20, 50<<20)
		if err != nil || string(b) != "tiny" {
			t.Fatalf("%q %v", b, err)
		}
	}
	runtime.ReadMemStats(&after)
	if d := after.TotalAlloc - before.TotalAlloc; d > 32<<20 {
		t.Errorf("readLimited allocated %d MiB for 8 four-byte bodies", d>>20)
	}
	// Honest large bodies still work.
	big := bytes.Repeat([]byte("x"), 3<<20)
	b, err := readLimited(bytes.NewReader(big), 50<<20, int64(len(big)))
	if err != nil || !bytes.Equal(b, big) {
		t.Fatalf("large body: %d bytes, %v", len(b), err)
	}
}

// Decompression limits hold for nested and lying encodings.
func TestReviewDecompressionBombs(t *testing.T) {
	gz := func(b []byte) []byte {
		var buf bytes.Buffer
		w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		w.Write(b)
		w.Close()
		return buf.Bytes()
	}
	zeros := make([]byte, 40<<20)
	one := gz(zeros)
	two := gz(one)
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/one":
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(one)
		case "/two":
			w.Header().Set("Content-Encoding", "gzip, gzip")
			w.Write(two)
		case "/split":
			w.Header().Add("Content-Encoding", "gzip")
			w.Header().Add("Content-Encoding", "gzip")
			w.Write(two)
		case "/three":
			w.Header().Set("Content-Encoding", "gzip, gzip, gzip")
			w.Write(gz(two))
		case "/identity-padding":
			w.Header().Set("Content-Encoding", "identity, gzip, identity, identity, gzip, identity")
			w.Write(two)
		case "/small-limit":
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(gz(make([]byte, 2<<20)))
		case "/lying-length":
			w.Header().Set("Content-Length", "1000000")
			w.Header().Set("Content-Encoding", "gzip")
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}
	}))
	for _, tc := range []struct {
		path  string
		limit int64
		want  error
	}{
		{"/one", 0, ErrDecompressionBomb},
		{"/two", 0, ErrDecompressionBomb},
		{"/split", 0, ErrDecompressionBomb},
		{"/identity-padding", 0, ErrDecompressionBomb},
		{"/three", 0, ErrTooManyEncodings},
		{"/small-limit", 1 << 20, ErrTooLarge},
	} {
		resp, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://z.test"+tc.path), MaxBodySize: tc.limit})
		if !errors.Is(err, tc.want) {
			n := -1
			if resp != nil {
				n = len(resp.Body)
			}
			t.Errorf("%s: err %v (body %d bytes), want %v", tc.path, err, n, tc.want)
		}
	}
	if _, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://z.test/lying-length")}); err == nil {
		t.Error("truncated body with lying Content-Length accepted")
	}
}

// An insecure origin must not be able to push a site's Secure cookies out
// of the jar by flooding it with cookies of its own (after which it could
// plant a non-Secure cookie of the same name).
func TestReviewSecureCookiesSurviveFlood(t *testing.T) {
	j := NewCookieJar()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j.now = func() time.Time { now = now.Add(time.Second); return now }
	secure := reviewURL(t, "https://www.shop.test/")
	j.SetCookies(secure, []*http.Cookie{{Name: "session", Value: "good", Secure: true, HttpOnly: true, Domain: "shop.test", Path: "/"}})
	insecure := reviewURL(t, "http://evil.shop.test/")
	for i := 0; i < 3*DefaultMaxCookiesPerDomain; i++ {
		j.SetCookies(insecure, []*http.Cookie{{Name: fmt.Sprintf("junk%d", i), Value: "x", Domain: "shop.test", Path: "/"}})
	}
	if n := j.Len(); n > DefaultMaxCookiesPerDomain {
		t.Errorf("jar holds %d cookies for one domain", n)
	}
	j.SetCookies(insecure, []*http.Cookie{{Name: "session", Value: "fixated", Domain: "shop.test", Path: "/"}})
	if h := j.CookieHeader(secure, CookieContext{}); !strings.Contains(h, "session=good") || strings.Contains(h, "fixated") {
		t.Errorf("secure session cookie lost or shadowed: %q", h[:min(len(h), 80)])
	}
}

// Assorted cookie scoping rules.
func TestReviewCookieScoping(t *testing.T) {
	j := NewCookieJar()
	set := func(rawurl, line string, ctx CookieContext) bool {
		c, err := http.ParseSetCookie(line)
		if err != nil {
			return false
		}
		return j.setOne(reviewURL(t, rawurl), c, ctx)
	}
	for _, tc := range []struct {
		url, line string
		ok        bool
	}{
		{"https://a.github.io/", "x=1; Domain=github.io", false},         // private public suffix
		{"https://a.b.example.com/", "x=1; Domain=com", false},           //
		{"https://a.b.example.com/", "x=1; Domain=.COM.", false},         //
		{"https://a.b.example.com/", "x=1; Domain=b.example.com", true},  //
		{"https://a.b.example.com/", "x=1; Domain=c.example.com", false}, // sibling
		{"https://a.b.example.com/", "x=1; Domain=a.b.example.com.evil.test", false},
		{"https://example.com/", "x=1; Domain=xample.com", false},         // suffix but not label-aligned
		{"https://192.168.1.10/", "x=1; Domain=168.1.10", false},          // IP suffix
		{"https://192.168.1.10/", "x=1; Domain=1.10", false},              //
		{"https://192.168.1.10/", "x=1; Domain=192.168.1.10", true},       //
		{"https://[::1]/", "x=1", true},                                   //
		{"https://example.com/", "x=1; SameSite=None", false},             // None needs Secure
		{"https://example.com/", "__Host-x=1; Secure; Path=/sub", false},  //
		{"https://example.com/", "__HOST-x=1; Path=/", false},             // case-insensitive prefix
		{"http://example.com/", "__Secure-x=1; Secure", false},            //
		{"file:///etc/passwd", "x=1", false},                              //
		{"https://example.com/", "x=" + strings.Repeat("v", 5000), false}, // oversize
	} {
		if got := set(tc.url, tc.line, CookieContext{}); got != tc.ok {
			t.Errorf("%s %q: stored=%v want %v", tc.url, tc.line[:min(len(tc.line), 60)], got, tc.ok)
		}
	}
	// Host-only cookies do not reach subdomains; Secure cookies do not go
	// over http; IP cookies do not reach other IPs sharing a suffix.
	j = NewCookieJar()
	set("https://example.com/", "host=1", CookieContext{})
	set("https://example.com/", "sec=1; Secure; Domain=example.com", CookieContext{})
	set("https://example.com/", "ho=1; HttpOnly", CookieContext{})
	set("https://10.0.0.1/", "ip=1", CookieContext{})
	if h := j.CookieHeader(reviewURL(t, "https://sub.example.com/"), CookieContext{}); h != "sec=1" {
		t.Errorf("subdomain got %q", h)
	}
	if h := j.CookieHeader(reviewURL(t, "http://example.com/"), CookieContext{}); h != "host=1; ho=1" {
		t.Errorf("http got %q", h)
	}
	if h := j.CookieHeader(reviewURL(t, "https://evilexample.com/"), CookieContext{}); h != "" {
		t.Errorf("lookalike domain got %q", h)
	}
	// (a WHATWG URL parser refuses this host, which ends in a number but
	// is no IPv4 address; the jar must not match it either)
	if h := j.CookieHeader(&url.URL{Scheme: "https", Host: "1.10.0.0.1", Path: "/"}, CookieContext{}); h != "" {
		t.Errorf("other host got %q", h)
	}
	ex := reviewURL(t, "https://example.com/")
	if h := j.DocumentCookie(ex, ex); strings.Contains(h, "ho=") {
		t.Errorf("document.cookie exposes HttpOnly: %q", h)
	}
	// Script in a cross-site frame sees and sets nothing that is SameSite.
	if h := j.DocumentCookie(ex, reviewURL(t, "https://evil.test/")); h != "" {
		t.Errorf("cross-site document.cookie: %q", h)
	}
	if j.SetDocumentCookie(ex, reviewURL(t, "https://evil.test/"), "planted=1") {
		t.Error("cross-site frame set a Lax cookie")
	}
}

// The jar, cache and loader are shared by every tab: hammer them.
func TestReviewConcurrentSharedState(t *testing.T) {
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=1")
		w.Header().Set("ETag", `"e"`)
		w.Header().Add("Set-Cookie", "c"+r.URL.Query().Get("i")+"=1")
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(304)
			return
		}
		io.WriteString(w, "body")
	}))
	l.Cache.MaxBytes = 4 << 10
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				u := reviewURL(t, fmt.Sprintf("http://s%d.test/p%d?i=%d", i%3, i%5, i))
				mode := []CacheMode{CacheDefault, CacheNoCache, CacheReload, CacheForceCache}[(g+i)%4]
				resp, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestDocument, Cache: mode})
				if err != nil {
					t.Error(err)
					return
				}
				resp.Header.Set("X-Mutated", "1") // callers own the response
				if len(resp.Body) > 0 {
					resp.Body[0] = 'X'
				}
				l.Jar.(*CookieJar).DocumentCookie(u, u)
				l.Jar.(*CookieJar).SetDocumentCookie(u, u, fmt.Sprintf("d%d=%d", g, i))
				if i%7 == 0 {
					l.Cache.Invalidate(u)
				}
				if i%13 == 0 {
					l.Cache.Clear()
					l.Jar.(*CookieJar).All()
				}
			}
		}(g)
	}
	wg.Wait()
	resp, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://s0.test/p0?i=0"), Dest: DestDocument, Cache: CacheForceCache})
	if err == nil && resp.FromCache && (string(resp.Body) != "body" || resp.Header.Get("X-Mutated") != "") {
		t.Errorf("cache entry corrupted by a caller: %q %v", resp.Body, resp.Header)
	}
}

// Slow servers (slowloris) are cut off by the whole-fetch timeout, both
// while withholding headers and while dripping the body.
func TestReviewSlowServerTimesOut(t *testing.T) {
	release := make(chan struct{})
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/drip" {
			w.Header().Set("Content-Type", "text/plain")
			for i := 0; i < 2000; i++ {
				if _, err := io.WriteString(w, "x"); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-release:
					return
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
			return
		}
		select { // never answer
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)
	l.Timeout = 300 * time.Millisecond
	for _, path := range []string{"/stall", "/drip"} {
		start := time.Now()
		_, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://slow.test"+path)})
		if err == nil || time.Since(start) > 5*time.Second {
			t.Errorf("%s: err=%v after %v", path, err, time.Since(start))
		}
	}
}

// An over-long Content-Type (e.g. one that reflects a user-chosen file
// name in a parameter) must keep its declared type instead of being
// treated as absent, which would let the body be sniffed as HTML.
func TestReviewLongContentTypeNotSniffed(t *testing.T) {
	html := []byte("<!DOCTYPE html><script>alert(document.domain)</script>")
	long := strings.Repeat("a", 5000)
	for _, ct := range []string{
		`application/octet-stream; name="` + long + `"`,
		`text/plain; charset=utf-8; filename=` + long,
		`image/png;` + strings.Repeat(" ", 5000) + `x=y`,
	} {
		want := ct[:strings.IndexByte(ct, ';')]
		if got := SniffMIME(ct, false, html); !strings.HasPrefix(got, want) {
			t.Errorf("Content-Type %.40q...: sniffed as %q", ct, got)
		}
		r := &Response{Header: http.Header{"Content-Type": {ct}}, Body: html}
		r.finishType()
		if r.ContentType != want {
			t.Errorf("Content-Type %.40q...: computed type %q", ct, r.ContentType)
		}
	}
	// A charset placed before the junk still counts.
	if cs := CharsetFromContentType("text/html; charset=shift_jis; x=" + long); cs != "shift_jis" {
		t.Errorf("charset = %q", cs)
	}
}

// data: URLs are size-checked before they are copied or decoded.
func TestReviewDataURLSize(t *testing.T) {
	huge := &url.URL{Scheme: "data", Opaque: "text/plain," + strings.Repeat("a", maxDataURLLen)}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := decodeDataURL(huge, 0); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized data: URL: %v", err)
	}
	runtime.ReadMemStats(&after)
	if d := after.TotalAlloc - before.TotalAlloc; d > 1<<20 {
		t.Errorf("rejecting an oversized data: URL allocated %d MiB", d>>20)
	}
	l := &Loader{}
	body := strings.Repeat("a", 2<<20)
	for _, raw := range []string{
		"data:text/plain," + body,
		"data:text/plain;base64," + body,
		"data:text/plain," + strings.Repeat("%41", 2<<20),
	} {
		u, err := ParseURL(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Fetch(context.Background(), Request{URL: u, MaxBodySize: 1 << 20}); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%.30s...: %v", raw, err)
		}
		if resp, err := l.Fetch(context.Background(), Request{URL: u, MaxBodySize: 4 << 20}); err != nil || len(resp.Body) < 1<<20 {
			t.Errorf("%.30s... within limit: %v", raw, err)
		}
	}
}
