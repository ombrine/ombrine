package netload

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/brotli"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := ParseURL(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func get(t *testing.T, l *Loader, u string, mod ...func(*Request)) (*Response, error) {
	t.Helper()
	req := Request{URL: mustURL(t, u), Dest: DestDocument}
	for _, m := range mod {
		m(&req)
	}
	return l.Fetch(context.Background(), req)
}

func TestRedirects(t *testing.T) {
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/r1", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/r2#frag2", 301) })
	mux.HandleFunc("/r2", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, srv.URL+"/r3", 302) })
	mux.HandleFunc("/r3", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "r4", 307) })
	mux.HandleFunc("/r4", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s", r.Method, b, r.Header.Get("Content-Type"))
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", 302) })
	mux.HandleFunc("/post303", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/r4", 303) })
	mux.HandleFunc("/post307", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/r4", 307) })
	mux.HandleFunc("/tofile", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "file:///etc/passwd", 302) })
	mux.HandleFunc("/todata", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "data:text/html,hi", 302) })
	mux.HandleFunc("/nolocation", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(302); io.WriteString(w, "no loc") })
	srv = httptest.NewServer(mux)
	defer srv.Close()
	l := NewLoader()

	resp, err := get(t, l, srv.URL+"/r1#orig")
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "GET  " || !resp.Redirected || len(resp.URLList) != 4 ||
		resp.URL.Path != "/r4" || resp.URL.Fragment != "frag2" {
		t.Errorf("chain: body %q redirected %v list %d url %v", resp.Body, resp.Redirected, len(resp.URLList), resp.URL)
	}
	if _, err := get(t, l, srv.URL+"/loop"); !errors.Is(err, ErrTooManyRedirects) {
		t.Errorf("loop: %v", err)
	}
	post := func(r *Request) {
		r.Method = "post"
		r.Body = []byte("payload")
		r.Header = http.Header{"Content-Type": {"text/plain"}}
	}
	resp, err = get(t, l, srv.URL+"/post303", post)
	if err != nil || string(resp.Body) != "GET  " {
		t.Errorf("303: %q %v", resp.Body, err)
	}
	resp, err = get(t, l, srv.URL+"/post307", post)
	if err != nil || string(resp.Body) != "POST payload text/plain" {
		t.Errorf("307: %q %v", resp.Body, err)
	}
	for _, p := range []string{"/tofile", "/todata"} {
		if _, err := get(t, l, srv.URL+p); !errors.Is(err, ErrBadRedirect) {
			t.Errorf("%s: %v", p, err)
		}
	}
	resp, err = get(t, l, srv.URL+"/nolocation")
	if err != nil || resp.Status != 302 || string(resp.Body) != "no loc" {
		t.Errorf("no location: %v %v", resp, err)
	}
	if _, err := get(t, l, srv.URL+"/r1", func(r *Request) { r.Redirect = RedirectError }); !errors.Is(err, ErrRedirect) {
		t.Errorf("redirect error mode: %v", err)
	}
	resp, err = get(t, l, srv.URL+"/r1", func(r *Request) { r.Redirect = RedirectManual })
	if err != nil || resp.Status != 301 {
		t.Errorf("manual: %v %v", resp, err)
	}
	l.MaxRedirects = 2
	if _, err := (&Loader{MaxRedirects: 2}).Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/r1")}); !errors.Is(err, ErrTooManyRedirects) {
		t.Errorf("max 2: %v", err)
	}
}

func TestCookies(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/set", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "a", Value: "1", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "h", Value: "2", Path: "/", HttpOnly: true})
		http.SetCookie(w, &http.Cookie{Name: "strict", Value: "3", Path: "/", SameSite: http.SameSiteStrictMode})
		http.SetCookie(w, &http.Cookie{Name: "none", Value: "4", Path: "/", SameSite: http.SameSiteNoneMode}) // not Secure: rejected
		http.SetCookie(w, &http.Cookie{Name: "big", Value: strings.Repeat("x", 5000), Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "dom", Value: "5", Domain: "com"})
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Header.Get("Cookie")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true // public-looking initiators, loopback server
	if _, err := get(t, l, srv.URL+"/set"); err != nil {
		t.Fatal(err)
	}
	resp, _ := get(t, l, srv.URL+"/echo")
	if got := string(resp.Body); got != "a=1; h=2; strict=3" {
		t.Errorf("same-site cookies: %q", got)
	}
	jar := l.Jar.(*CookieJar)
	u := mustURL(t, srv.URL+"/")
	if dc := jar.DocumentCookie(u, u); dc != "a=1; strict=3" {
		t.Errorf("document.cookie: %q", dc)
	}
	var httpOnly bool
	for _, c := range jar.All() {
		if c.Name == "h" {
			httpOnly = c.HttpOnly
		}
	}
	if !httpOnly {
		t.Error("HttpOnly not recorded")
	}
	// Cross-site subresource: Lax-by-default and Strict cookies withheld.
	resp, _ = get(t, l, srv.URL+"/echo", func(r *Request) {
		r.Dest = DestImage
		r.Initiator = mustURL(t, "http://other-site.example/page")
	})
	if len(resp.Body) != 0 {
		t.Errorf("cross-site subresource got cookies %q", resp.Body)
	}
	// Cross-site top-level navigation: Lax cookies sent, Strict not.
	resp, _ = get(t, l, srv.URL+"/echo", func(r *Request) { r.Initiator = mustURL(t, "http://other-site.example/") })
	if string(resp.Body) != "a=1; h=2" {
		t.Errorf("cross-site navigation cookies %q", resp.Body)
	}
	resp, _ = get(t, l, srv.URL+"/echo", func(r *Request) { r.Credentials = CredentialsOmit })
	if len(resp.Body) != 0 {
		t.Errorf("credentials omit: %q", resp.Body)
	}
	resp, _ = get(t, l, srv.URL+"/echo", func(r *Request) {
		r.Credentials = CredentialsSameOrigin
		r.Dest = DestEmpty
		r.Initiator = mustURL(t, "http://127.0.0.1:1/")
	})
	if len(resp.Body) != 0 {
		t.Errorf("credentials same-origin cross-origin: %q", resp.Body)
	}
	// document.cookie cannot set HttpOnly nor overwrite one.
	if jar.SetDocumentCookie(u, u, "x=1; HttpOnly") || jar.SetDocumentCookie(u, u, "h=evil") {
		t.Error("script set HttpOnly cookie")
	}
	if !jar.SetDocumentCookie(u, u, "js=ok") {
		t.Error("script cookie rejected")
	}
}

func TestCookieJarRules(t *testing.T) {
	j := NewCookieJar()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j.now = func() time.Time { return now }
	set := func(rawurl, line string) bool {
		c, err := http.ParseSetCookie(line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		return j.setOne(mustURL(t, rawurl), c, CookieContext{})
	}
	hdr := func(rawurl string) string { return j.CookieHeader(mustURL(t, rawurl), CookieContext{}) }
	cases := []struct {
		url, line string
		ok        bool
	}{
		{"https://www.example.co.uk/", "a=1; Domain=co.uk", false},        // public suffix
		{"https://www.example.co.uk/", "b=2; Domain=example.co.uk", true}, // registrable domain
		{"https://www.example.co.uk/", "c=3; Domain=other.co.uk", false},  // not domain-matching
		{"http://www.example.co.uk/", "d=4; Secure", false},               // Secure from http
		{"https://www.example.co.uk/", "__Secure-e=5", false},             // prefix needs Secure
		{"https://www.example.co.uk/", "__Secure-e=5; Secure", true},      //
		{"https://www.example.co.uk/", "__Host-f=6; Secure; Domain=example.co.uk", false},
		{"https://www.example.co.uk/", "__Host-f=6; Secure; Path=/", true},
		{"https://www.example.co.uk/dir/page", "g=7", true}, // default path /dir
		{"https://www.example.co.uk/", "s=8; Secure", true},
		{"http://www.example.co.uk/", "s=evil", false}, // can't shadow Secure
		{"http://192.168.1.1/", "ip=1; Domain=192.168.1.1", true},
		{"http://192.168.1.1/", "ip2=1; Domain=168.1.1", false},
		{"http://localhost/", "lh=1; Domain=localhost", true},
	}
	for _, tc := range cases {
		if got := set(tc.url, tc.line); got != tc.ok {
			t.Errorf("set(%s, %q) = %v want %v", tc.url, tc.line, got, tc.ok)
		}
	}
	if h := hdr("https://sub.example.co.uk/"); h != "b=2" {
		t.Errorf("subdomain: %q", h)
	}
	if h := hdr("https://www.example.co.uk/dir/x"); h != "g=7; b=2; __Secure-e=5; __Host-f=6; s=8" {
		t.Errorf("path order: %q", h)
	}
	if h := hdr("http://www.example.co.uk/"); h != "b=2" {
		t.Errorf("insecure: %q", h)
	}
	// Expiry.
	set("https://exp.example/", "t=1; Max-Age=60")
	set("https://exp.example/", "u=1; Expires=Wed, 01 Jan 2020 00:00:00 GMT")
	if h := hdr("https://exp.example/"); h != "t=1" {
		t.Errorf("expiry: %q", h)
	}
	now = now.Add(2 * time.Minute)
	if h := hdr("https://exp.example/"); h != "" {
		t.Errorf("expired: %q", h)
	}
	set("https://exp.example/", "v=1")
	set("https://exp.example/", "v=1; Max-Age=0")
	if h := hdr("https://exp.example/"); h != "" {
		t.Errorf("deleted: %q", h)
	}
	// Per-domain cap.
	j.MaxPerDomain = 10
	for i := 0; i < 25; i++ {
		now = now.Add(time.Second)
		set("https://cap.example/", fmt.Sprintf("k%d=v", i))
	}
	// over the cap the domain is purged to 5/6 of it (Chromium: 180 -> 150)
	if n := strings.Count(hdr("https://cap.example/"), "="); n != 9 {
		t.Errorf("per-domain cap: %d cookies", n)
	}
	if !strings.Contains(hdr("https://cap.example/"), "k24=v") || strings.Contains(hdr("https://cap.example/"), "k0=v") {
		t.Error("LRU eviction kept the wrong cookies")
	}
	// Total cap.
	j.MaxTotal = 30
	for i := 0; i < 40; i++ {
		set(fmt.Sprintf("https://d%d.example/", i), "x=1")
	}
	if j.Len() > 30 {
		t.Errorf("total cap: %d", j.Len())
	}
	// http.CookieJar interface.
	var _ http.CookieJar = j
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

func TestContentEncoding(t *testing.T) {
	payload := []byte(strings.Repeat("hello gzip world ", 100))
	mux := http.NewServeMux()
	serve := func(path, enc string, body []byte) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if enc != "" {
				w.Header().Set("Content-Encoding", enc)
			}
			w.Header().Set("Content-Type", "text/plain")
			w.Write(body)
		})
	}
	serve("/gzip", "gzip", gz(payload))
	var zl bytes.Buffer
	zw := zlib.NewWriter(&zl)
	zw.Write(payload)
	zw.Close()
	serve("/zlib", "deflate", zl.Bytes())
	var raw bytes.Buffer
	fw, _ := flate.NewWriter(&raw, 5)
	fw.Write(payload)
	fw.Close()
	serve("/rawdeflate", "deflate", raw.Bytes())
	serve("/double", "gzip, gzip", gz(gz(payload)))
	serve("/triple", "gzip, gzip, gzip", gz(gz(gz(payload))))
	serve("/br", "br", []byte("xx"))
	serve("/compress", "compress", []byte("xx"))
	serve("/badgzip", "gzip", []byte("not gzip at all"))
	serve("/bomb", "gzip", gz(make([]byte, 30<<20)))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	l := NewLoader()
	for _, p := range []string{"/gzip", "/zlib", "/rawdeflate", "/double"} {
		resp, err := get(t, l, srv.URL+p)
		if err != nil || !bytes.Equal(resp.Body, payload) {
			t.Errorf("%s: %v (%d bytes)", p, err, len(resp.Body))
			continue
		}
		if resp.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s: Content-Encoding not removed", p)
		}
	}
	for p, want := range map[string]error{"/triple": ErrTooManyEncodings, "/compress": ErrUnsupportedEncoding, "/br": brotli.ErrFormat, "/bomb": ErrDecompressionBomb} {
		if _, err := get(t, l, srv.URL+p); !errors.Is(err, want) {
			t.Errorf("%s: got %v want %v", p, err, want)
		}
	}
	if _, err := get(t, l, srv.URL+"/badgzip"); err == nil {
		t.Error("bad gzip accepted")
	}
	// Decompressed size limit applies too.
	if _, err := get(t, l, srv.URL+"/gzip", func(r *Request) { r.MaxBodySize = 100 }); !errors.Is(err, ErrTooLarge) {
		t.Errorf("decompressed limit: %v", err)
	}
}

func TestSizeLimits(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 2<<20)
	mux := http.NewServeMux()
	mux.HandleFunc("/cl", func(w http.ResponseWriter, r *http.Request) { w.Write(big) })
	mux.HandleFunc("/chunked", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 4; i++ {
			w.Write(big[:1<<20])
			w.(http.Flusher).Flush()
		}
	})
	mux.HandleFunc("/hugeheader", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 40; i++ {
			w.Header().Add(fmt.Sprintf("X-Big-%d", i), strings.Repeat("h", 8000))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	l := &Loader{MaxBodySize: 1 << 20}
	if _, err := get(t, l, srv.URL+"/cl"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("content-length: %v", err)
	}
	if _, err := get(t, l, srv.URL+"/chunked"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("chunked: %v", err)
	}
	if resp, err := get(t, l, srv.URL+"/cl", func(r *Request) { r.MaxBodySize = 4 << 20 }); err != nil || len(resp.Body) != len(big) {
		t.Errorf("override: %v", err)
	}
	if _, err := get(t, l, srv.URL+"/hugeheader"); err == nil {
		t.Error("320 KiB of headers accepted")
	}
	l2 := &Loader{}
	if got := l2.bodyLimit(&Request{Dest: DestImage}); got != DefaultMaxImageSize {
		t.Errorf("image limit %d", got)
	}
	if got := l2.bodyLimit(&Request{Dest: DestScript}); got != DefaultMaxScriptSize {
		t.Errorf("script limit %d", got)
	}
	if got := l2.bodyLimit(&Request{Dest: DestDocument}); got != DefaultMaxBodySize {
		t.Errorf("document limit %d", got)
	}
}

func TestCaching(t *testing.T) {
	var hits sync.Map
	count := func(p string) int {
		v, _ := hits.Load(p)
		if v == nil {
			return 0
		}
		return int(v.(*atomic.Int32).Load())
	}
	mux := http.NewServeMux()
	handle := func(p string, f func(w http.ResponseWriter, r *http.Request)) {
		var n atomic.Int32
		hits.Store(p, &n)
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) { n.Add(1); f(w, r) })
	}
	handle("/maxage", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		io.WriteString(w, "fresh")
	})
	handle("/nostore", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, max-age=60")
		io.WriteString(w, "x")
	})
	handle("/etag", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Cache-Control", "no-cache")
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(304)
			return
		}
		io.WriteString(w, "etag body")
	})
	lm := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	handle("/lastmod", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", lm)
		w.Header().Set("Cache-Control", "max-age=0")
		if r.Header.Get("If-Modified-Since") == lm {
			w.WriteHeader(304)
			return
		}
		io.WriteString(w, "lm body")
	})
	handle("/vary", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=3000")
		w.Header().Set("Vary", "X-Lang")
		io.WriteString(w, "lang="+r.Header.Get("X-Lang"))
	})
	handle("/varystar", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		w.Header().Set("Vary", "*")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	l := NewLoader()
	clock := time.Now()
	l.Cache.now = func() time.Time { return clock }

	for i := 0; i < 3; i++ {
		resp, err := get(t, l, srv.URL+"/maxage")
		if err != nil || string(resp.Body) != "fresh" || resp.FromCache != (i > 0) {
			t.Errorf("maxage #%d: %v fromCache=%v", i, err, resp.FromCache)
		}
	}
	if count("/maxage") != 1 {
		t.Errorf("maxage hits %d", count("/maxage"))
	}
	clock = clock.Add(2 * time.Minute)
	get(t, l, srv.URL+"/maxage")
	if count("/maxage") != 2 {
		t.Errorf("stale maxage hits %d", count("/maxage"))
	}
	get(t, l, srv.URL+"/maxage", func(r *Request) { r.Cache = CacheReload })
	if count("/maxage") != 3 {
		t.Errorf("reload hits %d", count("/maxage"))
	}
	get(t, l, srv.URL+"/nostore")
	get(t, l, srv.URL+"/nostore")
	if count("/nostore") != 2 {
		t.Errorf("no-store hits %d", count("/nostore"))
	}
	for _, p := range []string{"/etag", "/lastmod"} {
		r1, _ := get(t, l, srv.URL+p)
		r2, err := get(t, l, srv.URL+p)
		if err != nil || r2.Status != 200 || !r2.FromCache || !bytes.Equal(r1.Body, r2.Body) || len(r2.Body) == 0 {
			t.Errorf("%s revalidation: %v status %d fromCache %v body %q", p, err, r2.Status, r2.FromCache, r2.Body)
		}
		if count(p) != 2 {
			t.Errorf("%s hits %d", p, count(p))
		}
	}
	lang := func(v string) func(*Request) {
		return func(r *Request) { r.Header = http.Header{"X-Lang": {v}} }
	}
	a, _ := get(t, l, srv.URL+"/vary", lang("en"))
	b, _ := get(t, l, srv.URL+"/vary", lang("fr"))
	c, _ := get(t, l, srv.URL+"/vary", lang("fr"))
	if string(a.Body) != "lang=en" || string(b.Body) != "lang=fr" || !c.FromCache || string(c.Body) != "lang=fr" {
		t.Errorf("vary: %q %q %q", a.Body, b.Body, c.Body)
	}
	get(t, l, srv.URL+"/varystar")
	get(t, l, srv.URL+"/varystar")
	if count("/varystar") != 2 {
		t.Error("Vary: * cached")
	}
	// only-if-cached / force-cache.
	if _, err := get(t, l, srv.URL+"/never", func(r *Request) { r.Cache = CacheOnlyIfCached }); !errors.Is(err, ErrNotCached) {
		t.Errorf("only-if-cached: %v", err)
	}
	clock = clock.Add(time.Hour)
	if r, err := get(t, l, srv.URL+"/maxage", func(r *Request) { r.Cache = CacheForceCache }); err != nil || !r.FromCache {
		t.Errorf("force-cache: %v", err)
	}
	// POST invalidates.
	get(t, l, srv.URL+"/maxage", func(r *Request) { r.Method = "POST" })
	if _, err := get(t, l, srv.URL+"/maxage", func(r *Request) { r.Cache = CacheOnlyIfCached }); !errors.Is(err, ErrNotCached) {
		t.Errorf("POST did not invalidate: %v", err)
	}
	// Mutating a returned body doesn't corrupt the cache.
	r1, _ := get(t, l, srv.URL+"/vary", lang("fr"))
	r1.Body[0] = 'X'
	r2, _ := get(t, l, srv.URL+"/vary", lang("fr"))
	if r2.Body[0] != 'l' {
		t.Error("cache body aliased")
	}
}

func TestCacheEviction(t *testing.T) {
	c := NewCache(10000)
	h := http.Header{"Cache-Control": {"max-age=60"}}
	now := time.Now()
	for i := 0; i < 10; i++ {
		u, _ := url.Parse(fmt.Sprintf("http://x/%d", i))
		c.store(u, http.Header{}, 200, h, make([]byte, 3000), now, now)
	}
	if c.Size() > 10000 || c.Len() > 3 {
		t.Errorf("size %d len %d", c.Size(), c.Len())
	}
	u, _ := url.Parse("http://x/9")
	if c.lookup(u, http.Header{}) == nil {
		t.Error("most recent entry evicted")
	}
	c.MaxEntryBytes = 100
	u2, _ := url.Parse("http://x/big")
	c.store(u2, http.Header{}, 200, h, make([]byte, 200), now, now)
	if c.lookup(u2, http.Header{}) != nil {
		t.Error("oversized entry stored")
	}
}

func TestReferrerAndHeaders(t *testing.T) {
	var got http.Header
	var mu sync.Mutex
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
	})
	plain := httptest.NewServer(h)
	defer plain.Close()
	tlsSrv := httptest.NewTLSServer(h)
	defer tlsSrv.Close()
	l := &Loader{Client: tlsSrv.Client()}
	hdr := func() http.Header { mu.Lock(); defer mu.Unlock(); return got }

	// https page -> http subresource: no Referer.
	_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, plain.URL+"/img"), Dest: DestImage,
		Initiator: mustURL(t, tlsSrv.URL+"/page?secret=1")})
	if err != nil {
		t.Fatal(err)
	}
	if r := hdr().Get("Referer"); r != "" {
		t.Errorf("downgrade referer %q", r)
	}
	if a := hdr().Get("Accept"); !strings.HasPrefix(a, "image/") {
		t.Errorf("image accept %q", a)
	}
	// https same-origin: full URL.
	_, err = l.Fetch(context.Background(), Request{URL: mustURL(t, tlsSrv.URL+"/style.css"), Dest: DestStyle,
		Initiator: mustURL(t, tlsSrv.URL+"/page?q=1#frag")})
	if err != nil {
		t.Fatal(err)
	}
	if r := hdr().Get("Referer"); r != tlsSrv.URL+"/page?q=1" {
		t.Errorf("same-origin referer %q", r)
	}
	if a := hdr().Get("Accept"); !strings.HasPrefix(a, "text/css") {
		t.Errorf("css accept %q", a)
	}
	if ua := hdr().Get("User-Agent"); ua != DefaultUserAgent {
		t.Errorf("UA %q", ua)
	}
	if ae := hdr().Get("Accept-Encoding"); ae != "gzip, deflate, br, zstd" {
		t.Errorf("Accept-Encoding %q", ae)
	}
	// Caller headers can't override loader-controlled ones.
	l.Fetch(context.Background(), Request{URL: mustURL(t, plain.URL+"/x"),
		Header: http.Header{"Cookie": {"evil=1"}, "Host": {"evil"}, "X-Custom": {"ok"}, "Accept-Encoding": {"br"}}})
	if hdr().Get("Cookie") != "" || hdr().Get("X-Custom") != "ok" || hdr().Get("Accept-Encoding") != "gzip, deflate, br, zstd" {
		t.Errorf("header filtering: %v", hdr())
	}
	// Embedded credentials.
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, strings.Replace(plain.URL, "http://", "http://u:p@", 1)), Dest: DestScript}); !errors.Is(err, ErrCredentialsInURL) {
		t.Errorf("credentials: %v", err)
	}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, strings.Replace(plain.URL, "http://", "http://u:p@", 1)), Dest: DestDocument}); err != nil {
		t.Errorf("navigation with credentials: %v", err)
	}
	if hdr().Get("Authorization") != "" {
		t.Error("credentials sent")
	}
	if !IsForbiddenRequestHeader("Sec-Fetch-Mode") || !IsForbiddenRequestHeader("cookie") || IsForbiddenRequestHeader("X-Foo") {
		t.Error("IsForbiddenRequestHeader")
	}
}

func TestTLSVerification(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	// The default client must reject the self-signed test certificate.
	if _, err := (&Loader{}).Fetch(context.Background(), Request{URL: mustURL(t, srv.URL)}); err == nil {
		t.Error("self-signed certificate accepted")
	}
	tr := NewTransport()
	if tr.TLSClientConfig.MinVersion < 0x0303 || tr.TLSClientConfig.InsecureSkipVerify || tr.MaxResponseHeaderBytes != 256<<10 {
		t.Error("transport not hardened")
	}
}

func TestDataAboutFileSchemes(t *testing.T) {
	l := NewLoader()
	resp, err := get(t, l, "data:text/html;charset=utf-8,%3Cp%3Ehi")
	if err != nil || resp.ContentType != "text/html" || resp.Charset != "utf-8" || string(resp.Body) != "<p>hi" {
		t.Errorf("data: %v %+v", err, resp)
	}
	resp, err = get(t, l, "about:blank")
	if err != nil || resp.ContentType != "text/html" || len(resp.Body) != 0 {
		t.Errorf("about:blank: %v", err)
	}
	if _, err := get(t, l, "about:config"); !errors.Is(err, ErrUnsupportedScheme) {
		t.Errorf("about:config: %v", err)
	}
	if _, err := get(t, l, "gopher://x/"); !errors.Is(err, ErrUnsupportedScheme) {
		t.Errorf("gopher: %v", err)
	}

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "page.html"), []byte("<meta charset=koi8-r><p>\xf0\xd2\xc9\xd7\xc5\xd4"), 0o644)
	os.WriteFile(filepath.Join(dir, "noext"), []byte("\x89PNG\r\n\x1a\n...."), 0o644)
	os.Mkdir(filepath.Join(dir, "sub dir"), 0o755)
	fileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir) + "/page.html"}).String()
	resp, err = get(t, l, fileURL)
	if err != nil || resp.ContentType != "text/html" {
		t.Fatalf("file: %v", err)
	}
	if s, _ := resp.Text(); !strings.Contains(s, "Привет") {
		t.Errorf("file text: %q", s)
	}
	resp, err = get(t, l, (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir) + "/noext"}).String())
	if err != nil || resp.ContentType != "image/png" {
		t.Errorf("sniffed file type: %v %v", err, resp)
	}
	resp, err = get(t, l, (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir) + "/"}).String())
	if err != nil || !strings.Contains(string(resp.Body), `href="sub%20dir/"`) {
		t.Errorf("dir listing: %v %s", err, resp.Body)
	}
	// Policy: http documents may not load file: URLs; file: documents may.
	if _, err := get(t, l, fileURL, func(r *Request) { r.Initiator = mustURL(t, "http://evil.example/") }); !errors.Is(err, ErrFileNotAllowed) {
		t.Errorf("file from http: %v", err)
	}
	if _, err := get(t, l, fileURL, func(r *Request) { r.Initiator = mustURL(t, "file:///tmp/x.html") }); err != nil {
		t.Errorf("file from file: %v", err)
	}
	l2 := &Loader{FilePolicy: func(*Request) bool { return false }}
	if _, err := get(t, l2, fileURL); !errors.Is(err, ErrFileNotAllowed) {
		t.Errorf("custom policy: %v", err)
	}
	if _, err := get(t, l, "file:///dev/null"); !errors.Is(err, ErrNotRegularFile) {
		t.Errorf("/dev/null: %v", err)
	}
	if _, err := get(t, l, "file://remotehost/etc/passwd"); err == nil {
		t.Error("remote file host accepted")
	}
	if _, err := get(t, l, fileURL, func(r *Request) { r.MaxBodySize = 4 }); !errors.Is(err, ErrTooLarge) {
		t.Errorf("file size limit: %v", err)
	}
}

func TestRegisterScheme(t *testing.T) {
	l := NewLoader()
	l.RegisterScheme("blob", func(ctx context.Context, req *Request) (*Response, error) {
		return &Response{URL: req.URL, Status: 200, Body: []byte("blob!"), ContentType: "text/plain"}, nil
	})
	resp, err := get(t, l, "blob:http://x/1234")
	if err != nil || string(resp.Body) != "blob!" {
		t.Errorf("blob: %v", err)
	}
	RegisterScheme("x-test", func(ctx context.Context, req *Request) (*Response, error) {
		return &Response{Status: 204}, nil
	})
	if resp, err := get(t, &Loader{}, "x-test:abc"); err != nil || resp.Status != 204 {
		t.Errorf("global scheme: %v", err)
	}
}

func TestAsyncCancelTimeoutConcurrency(t *testing.T) {
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	var n atomic.Int32
	mux.HandleFunc("/n", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, n.Add(1)) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(release)
	l := NewLoader()

	ctx, cancel := context.WithCancel(context.Background())
	ch := l.FetchAsync(ctx, Request{URL: mustURL(t, srv.URL+"/slow")})
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case r := <-ch:
		if r.Err == nil || !errors.Is(r.Err, context.Canceled) {
			t.Errorf("cancel: %v", r.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not abort")
	}
	lt := &Loader{Timeout: 100 * time.Millisecond}
	start := time.Now()
	if _, err := lt.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/slow")}); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("timeout: %v after %v", err, time.Since(start))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := <-l.FetchAsync(context.Background(), Request{URL: mustURL(t, srv.URL+"/n"), Cache: CacheNoStore})
			if r.Err != nil {
				errs <- r.Err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n.Load() != 50 {
		t.Errorf("concurrent fetches: %d", n.Load())
	}
}

func TestResponseTextAndSniff(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/notype", func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil // suppress net/http's own sniffing
		io.WriteString(w, "<!DOCTYPE html><title>x</title>")
	})
	mux.HandleFunc("/nosniff", func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil
		w.Header().Set("X-Content-Type-Options", "nosniff")
		io.WriteString(w, "<!DOCTYPE html>")
	})
	mux.HandleFunc("/latin1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=iso-8859-1")
		w.Write([]byte("caf\xe9"))
	})
	mux.HandleFunc("/css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Write([]byte("@charset \"windows-1252\"; p{content:'\x80'}"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	l := NewLoader()
	r, _ := get(t, l, srv.URL+"/notype")
	if r.ContentType != "text/html" {
		t.Errorf("sniffed: %q", r.ContentType)
	}
	r, _ = get(t, l, srv.URL+"/nosniff")
	if r.ContentType != "text/plain" || !r.NoSniff {
		t.Errorf("nosniff: %q", r.ContentType)
	}
	r, _ = get(t, l, srv.URL+"/latin1")
	if s, err := r.Text(); err != nil || s != "café" || r.Charset != "iso-8859-1" {
		t.Errorf("latin1: %q %v", s, err)
	}
	r, _ = get(t, l, srv.URL+"/css")
	if s, _ := r.Text(); !strings.Contains(s, "€") {
		t.Errorf("css: %q", s)
	}
	if _, err := l.Fetch(context.Background(), Request{}); !errors.Is(err, ErrNilURL) {
		t.Error("nil URL")
	}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL), Method: "GE T"}); !errors.Is(err, ErrBadMethod) {
		t.Error("bad method")
	}
}
