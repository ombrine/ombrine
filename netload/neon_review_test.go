package netload

// Regression tests for the independent (Neon) review of netload and
// internal/origin; each test names the finding it covers (TODO.md,
// "Independent review (Neon) findings").

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func secretServer(t *testing.T, cacheable bool) (*httptest.Server, *atomic.Int64) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if cacheable {
			w.Header().Set("Cache-Control", "max-age=3600")
		}
		io.WriteString(w, "LOOPBACK-SECRET")
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// HIGH-1: a document without a host (about:srcdoc, about:blank, data:)
// took the top-level document's address space, so a public frame's
// srcdoc child inside a loopback (or file:) page could reach loopback
// services. Without an explicit InitiatorAddressSpace such a document is
// now public; the engine passes the space it inherited from its creator.
func TestNeonNestedFrameAddressSpace(t *testing.T) {
	srv, hits := secretServer(t, false)
	l := NewLoader()
	target := srv.URL + "/secret"
	for _, c := range []struct{ ini, top string }{
		{"about:srcdoc", srv.URL + "/top.html"},
		{"about:blank", srv.URL + "/top.html"},
		{"data:text/html,x", srv.URL + "/top.html"},
		{"about:srcdoc", "file:///tmp/local.html"},
		{"data:text/html,x", "file:///tmp/local.html"},
	} {
		for _, dest := range []Destination{DestEmpty, DestImage, DestIframe} {
			before := hits.Load()
			_, err := get(t, l, target, func(r *Request) {
				r.Initiator, r.TopLevel, r.Dest = mustURL(t, c.ini), mustURL(t, c.top), dest
			})
			if !errors.Is(err, ErrLocalNetworkAccess) || hits.Load() != before {
				t.Errorf("%s under %s (%v): err = %v, hits %d->%d", c.ini, c.top, dest, err, before, hits.Load())
			}
		}
		// WebSocket from the same document.
		if _, err := l.DialWebSocket(context.Background(), WebSocketRequest{URL: mustURL(t, strings.Replace(target, "http:", "ws:", 1)),
			Initiator: mustURL(t, c.ini), TopLevel: mustURL(t, c.top)}); !errors.Is(err, ErrLocalNetworkAccess) {
			t.Errorf("ws from %s under %s: err = %v", c.ini, c.top, err)
		}
	}
	// The space the document inherited, passed by the caller, is used.
	if _, err := get(t, l, target, func(r *Request) {
		r.Initiator, r.TopLevel, r.Dest = mustURL(t, "about:srcdoc"), mustURL(t, srv.URL+"/top.html"), DestEmpty
		r.InitiatorAddressSpace = AddressLoopback
	}); err != nil {
		t.Errorf("srcdoc of a loopback page with its space: %v", err)
	}
}

// HIGH-2: the hops after a redirect of a browser-initiated navigation
// were browser-initiated too, so a typed (or command-line) public URL
// could redirect into a cloud metadata endpoint.
func TestNeonRedirectToMetadata(t *testing.T) {
	var dialed atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meta-ip":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/meta-v6":
			http.Redirect(w, r, "http://[fd00:ec2::254]/latest/meta-data/", http.StatusFound)
		case "/meta-name":
			http.Redirect(w, r, "http://metadata.test/latest/", http.StatusFound)
		case "/self":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			io.WriteString(w, "ok")
		}
	}))
	defer srv.Close()
	l := NewLoader()
	l.LookupIP = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "metadata.test" {
			dialed.Add(1)
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
		return nil, errors.New("no such host")
	}
	for _, p := range []string{"/meta-ip", "/meta-v6", "/meta-name"} {
		for _, dest := range []Destination{DestDocument, DestIframe} {
			if _, err := get(t, l, srv.URL+p, func(r *Request) { r.Dest = dest }); !errors.Is(err, ErrCloudMetadata) {
				t.Errorf("browser navigation %s (%v) redirected into metadata: err = %v", p, dest, err)
			}
		}
	}
	// Other redirects of typed navigations still work, also to loopback.
	if resp, err := get(t, l, srv.URL+"/self"); err != nil || string(resp.Body) != "ok" {
		t.Errorf("redirect to loopback: %v", err)
	}
}

// HIGH-3: non-canonical IPv4 hosts (hex, octal, decimal, shorthand) were
// not normalized by ParseURL and not recognized by the proxy-path host
// check, so they went to the proxy unchecked.
func TestNeonNumericIPv4Hosts(t *testing.T) {
	for in, want := range map[string]string{
		"http://0x7f000001/":          "http://127.0.0.1/",
		"http://2130706433/":          "http://127.0.0.1/",
		"http://0177.0.0.1/":          "http://127.0.0.1/",
		"http://127.1/":               "http://127.0.0.1/",
		"http://0/":                   "http://0.0.0.0/",
		"http://0xa9fea9fe/":          "http://169.254.169.254/",
		"http://2852039166/":          "http://169.254.169.254/",
		"http://169.254.43518/":       "http://169.254.169.254/",
		"http://0251.0376.0251.0376/": "http://169.254.169.254/",
		"http://0xc0a80101:8080/x":    "http://192.168.1.1:8080/x",
		"http://127.0.0.1./":          "http://127.0.0.1/",
		"ws://0x7f.1:81/":             "ws://127.0.0.1:81/",
		"http://０x7f000001/":          "http://127.0.0.1/", // fullwidth: IDNA first, as WHATWG
		"http://1.2.3.4/":             "http://1.2.3.4/",
		"http://example.com/":         "http://example.com/",
		"http://0x.example/":          "http://0x.example/",
	} {
		u, err := ParseURL(in)
		if err != nil {
			t.Errorf("ParseURL(%q): %v", in, err)
			continue
		}
		if u.String() != want {
			t.Errorf("ParseURL(%q) = %q, want %q", in, u, want)
		}
	}
	for _, in := range []string{"http://1.2.3.4.5/", "http://256.0.0.1/", "http://4294967296/", "http://08/",
		"http://0x100000000/", "http://1..2/", "http://example.123/", "http://1.2.3.09/", "http://99999999999999999999999/"} {
		if u, err := ParseURL(in); err == nil {
			t.Errorf("ParseURL(%q) = %q, want an error", in, u)
		}
	}

	// The proxy path: a public page's request to any spelling of a
	// loopback/private/metadata address is refused before the proxy is
	// used; ordinary names still go to the proxy.
	proxyURL := mustURL(t, "http://proxy.test:3128")
	g := newGuardDialer(classPublic, &hostSpaces{}, nil)
	pf := g.proxyFunc(func(*http.Request) (*url.URL, error) { return proxyURL, nil })
	for _, h := range []string{"0x7f000001", "2130706433", "0177.0.0.1", "127.1", "0", "0xa9fea9fe", "2852039166",
		"169.254.43518", "0251.0376.0251.0376", "0xc0a80101", "1.2.3.4.5", "localhost"} {
		r := &http.Request{URL: &url.URL{Scheme: "http", Host: h, Path: "/"}}
		r = r.WithContext(context.Background())
		if pu, err := pf(r); err == nil {
			t.Errorf("proxy path let %q through (proxy %v)", h, pu)
		}
	}
	for _, h := range []string{"example.com", "8.8.8.8", "134744072"} {
		r := (&http.Request{URL: &url.URL{Scheme: "http", Host: h, Path: "/"}}).WithContext(context.Background())
		if pu, err := pf(r); err != nil || pu != proxyURL {
			t.Errorf("proxy path refused %q: %v", h, err)
		}
	}
	if err := classPage.hostAllowed("0xa9fea9fe"); !errors.Is(err, ErrCloudMetadata) {
		t.Errorf("classPage hostAllowed(hex metadata) = %v", err)
	}
}

// HIGH-4: the post-open check stat'ed the checked path again, which
// followed a symlink swapped in between to the same protected file. The
// race must never deliver the protected file now.
func TestNeonFileTOCTOURace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlinks only")
	}
	dir := t.TempDir()
	prof := filepath.Join(dir, "profile")
	os.MkdirAll(prof, 0o700)
	secret := filepath.Join(prof, "cookies.json")
	os.WriteFile(secret, []byte("SECRET-PROFILE-COOKIES"), 0o600)
	safe := filepath.Join(dir, "safe_src")
	os.WriteFile(safe, []byte("SAFE"), 0o600)
	target := filepath.Join(dir, "target")
	os.WriteFile(target, []byte("SAFE"), 0o600)
	doc := fileReq(t, filepath.Join(dir, "a.html"))
	l := &Loader{ProtectedPaths: []string{prof}}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tmpReg, tmpSym := filepath.Join(dir, ".tmp_reg"), filepath.Join(dir, ".tmp_sym")
		for {
			select {
			case <-stop:
				return
			default:
			}
			os.Link(safe, tmpReg)
			os.Rename(tmpReg, target)
			os.Symlink(secret, tmpSym)
			os.Rename(tmpSym, target)
		}
	}()
	deadline := time.Now().Add(1500 * time.Millisecond)
	var safeLoads int
	for i := 0; i < 20000 && time.Now().Before(deadline); i++ {
		resp, err := get(t, l, FilePathToURL(target), func(r *Request) { r.Initiator = doc; r.Dest = DestImage })
		if err == nil && strings.Contains(string(resp.Body), "SECRET") {
			t.Errorf("protected file delivered on attempt %d", i+1)
			break
		}
		if err == nil {
			safeLoads++
		}
	}
	close(stop)
	wg.Wait()
	if safeLoads == 0 {
		t.Log("no load succeeded during the race (all refused)")
	}
}

// HIGH-5: the HTTP cache was shared by all network classes: a response
// fetched by a top-level navigation (classPage) from a host rebound to
// 127.0.0.1 was served to the public page's fetch() from the cache.
func TestNeonCacheAcrossNetClasses(t *testing.T) {
	srv, hits := secretServer(t, true)
	port := mustURL(t, srv.URL).Port()
	l := NewLoader()
	l.LookupIP = lookupTo(map[string]string{"rebind.test": "127.0.0.1"})
	page := mustURL(t, "http://rebind.test:"+port+"/attack.html")
	secretURL := "http://rebind.test:" + port + "/secret"
	pub := func(r *Request) {
		r.Dest, r.Initiator, r.TopLevel, r.InitiatorAddressSpace = DestEmpty, page, page, AddressPublic
	}
	if _, err := get(t, l, secretURL, pub); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Fatalf("control: %v", err)
	}
	if _, err := get(t, l, secretURL, func(r *Request) {
		r.Dest, r.Initiator, r.InitiatorAddressSpace = DestDocument, page, AddressPublic
	}); err != nil {
		t.Fatalf("top-level navigation: %v", err)
	}
	before := hits.Load()
	resp, err := get(t, l, secretURL, pub)
	if !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("public fetch after the navigation: err = %v, cached = %v", err, resp != nil && resp.FromCache)
	}
	if hits.Load() != before {
		t.Error("blocked request reached the server")
	}
	// Same class: still cached.
	l2 := NewLoader()
	if _, err := get(t, l2, srv.URL+"/c"); err != nil {
		t.Fatal(err)
	}
	if resp, err := get(t, l2, srv.URL+"/c"); err != nil || !resp.FromCache {
		t.Errorf("same-class reload not cached: %v", err)
	}
}

// HIGH-2 (cache half): a browser navigation's redirect target is cached
// under the page class, a typed navigation's under the browser class;
// neither is visible to a public page.
func TestNeonCacheClassTags(t *testing.T) {
	seen := map[string]bool{}
	for c := classBrowser; c < numClasses; c++ {
		tag := c.cacheTag()
		if seen[tag] || !strings.HasPrefix(tag, " #") {
			t.Errorf("class %d tag %q", c, tag)
		}
		seen[tag] = true
	}
}

// MEDIUM-1 (netload half): the address space of the server a response
// came from is reported, so the engine can record it per document
// instead of asking the (evictable, mutable) host records later.
func TestNeonResponseAddressSpace(t *testing.T) {
	srv, _ := secretServer(t, true)
	l := NewLoader()
	resp, err := get(t, l, srv.URL+"/a")
	if err != nil || resp.AddressSpace != AddressLoopback {
		t.Fatalf("network response space = %v (%v)", resp.AddressSpace, err)
	}
	resp, err = get(t, l, srv.URL+"/a")
	if err != nil || !resp.FromCache || resp.AddressSpace != AddressLoopback {
		t.Errorf("cached response space = %v cached=%v (%v)", resp.AddressSpace, resp != nil && resp.FromCache, err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "a.html")
	os.WriteFile(p, []byte("x"), 0o600)
	if resp, err := get(t, l, FilePathToURL(p)); err != nil || resp.AddressSpace != AddressLoopback {
		t.Errorf("file: space = %v (%v)", resp.AddressSpace, err)
	}
	if resp, err := get(t, l, "data:,x"); err != nil || resp.AddressSpace != AddressUnknown {
		t.Errorf("data: space = %v (%v)", resp.AddressSpace, err)
	}
	// After the host records forgot a public host and it was recorded
	// again at a loopback address, a request carrying the document's own
	// (public) space is still refused.
	port := mustURL(t, srv.URL).Port()
	l2 := NewLoader()
	l2.LookupIP = lookupTo(map[string]string{"rebind.test": "127.0.0.1"})
	l2.spaces.record("rebind.test", AddressPublic)
	for i := 0; i < maxHostSpaces; i++ {
		l2.spaces.record(fmt.Sprintf("%d.flood.test", i), AddressPublic)
	}
	if _, err := get(t, l2, "http://rebind.test:"+port+"/", func(r *Request) {
		r.Initiator = mustURL(t, "http://rebind.test:"+port+"/x")
	}); err != nil {
		t.Fatal(err)
	}
	if s := l2.HostAddressSpace("rebind.test"); s != AddressLoopback {
		t.Logf("host record after eviction: %v", s)
	}
	if _, err := get(t, l2, "http://rebind.test:"+port+"/secret", func(r *Request) {
		r.Dest = DestEmpty
		r.Initiator = mustURL(t, "http://rebind.test:"+port+"/x")
		r.InitiatorAddressSpace = AddressPublic
	}); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("document space not honored after eviction: %v", err)
	}
}

// MEDIUM-3: 304 responses could grow a cached entry's headers without
// bound, and the Vary request header values were not charged at all.
func TestNeonCacheSizeAccounting(t *testing.T) {
	var n304 atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/freshen" {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", `"v1"`)
			if r.Header.Get("If-None-Match") == `"v1"` {
				k := n304.Add(1)
				w.Header().Set(fmt.Sprintf("X-Pad-%d", k), strings.Repeat("A", 20<<10))
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Write([]byte("hi"))
			return
		}
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Header().Set("Vary", "X-Big")
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := NewLoader()
	l.Cache = NewCache(32 << 10)
	l.Cache.MaxEntryBytes = 16 << 10
	for i := 0; i < 11; i++ {
		resp, err := get(t, l, srv.URL+"/freshen")
		if err != nil || string(resp.Body) != "hi" {
			t.Fatalf("fetch %d: %v", i, err)
		}
		if l.Cache.Size() > l.Cache.MaxBytes {
			t.Fatalf("after %d 304s: Size %d > MaxBytes %d", i, l.Cache.Size(), l.Cache.MaxBytes)
		}
	}
	l2 := NewLoader()
	l2.Cache = NewCache(32 << 10)
	l2.Cache.MaxEntryBytes = 16 << 10
	big := strings.Repeat("V", 8<<10)
	for i := 0; i < 40; i++ {
		if _, err := get(t, l2, fmt.Sprintf("%s/vary/%d", srv.URL, i), func(r *Request) { r.Header = http.Header{"X-Big": {big}} }); err != nil {
			t.Fatal(err)
		}
	}
	var vary int
	l2.Cache.mu.Lock()
	for _, e := range l2.Cache.entries {
		for k, v := range e.vary {
			vary += len(k) + len(v)
		}
	}
	l2.Cache.mu.Unlock()
	if int64(vary) > l2.Cache.MaxBytes || l2.Cache.Size() > l2.Cache.MaxBytes {
		t.Errorf("Vary bytes %d, Size %d, MaxBytes %d", vary, l2.Cache.Size(), l2.Cache.MaxBytes)
	}
	// An entry whose Vary values alone exceed the entry cap is not stored.
	huge := strings.Repeat("V", 20<<10)
	if _, err := get(t, l2, srv.URL+"/vary/huge", func(r *Request) { r.Header = http.Header{"X-Big": {huge}} }); err != nil {
		t.Fatal(err)
	}
	if l2.Cache.lookupIn("", mustURL(t, srv.URL+"/vary/huge"), http.Header{"X-Big": {huge}}) != nil {
		t.Error("oversized entry stored")
	}
}

// MEDIUM-4: a URL that http.NewRequest rejects made wsConnect call the
// proxy function with a nil request (panic); spaces in the path or query
// of a net/url-parsed URL went into the raw request line.
func TestNeonWebSocketURLValidation(t *testing.T) {
	l := NewLoader()
	ini := mustURL(t, "http://127.0.0.1:8080/")
	for _, u := range []*url.URL{
		{Scheme: "ws", Host: "127.0.0.1:8080", Path: "/ok", RawQuery: "a\nb"},
		{Scheme: "ws", Host: "127.0.0.1:8080", Path: "/ok", RawQuery: "x HTTP/1.1"},
		{Scheme: "ws", Host: "127.0.0.1:8080\r\nX: y", Path: "/"},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%q: panic %v", u.String(), r)
				}
			}()
			if _, err := l.DialWebSocket(context.Background(), WebSocketRequest{URL: u, Initiator: ini}); !errors.Is(err, ErrInvalidURL) {
				t.Errorf("%q: err = %v, want ErrInvalidURL", u.String(), err)
			}
		}()
	}
	// wsConnect itself never calls the proxy function with a nil request.
	l.init()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("wsConnect panic: %v", r)
			}
		}()
		bad := &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/", RawQuery: "a\nb"}
		if _, err := l.wsConnect(context.Background(), classPage, "", bad, "127.0.0.1:8080"); err == nil {
			t.Error("wsConnect accepted an invalid URL")
		}
	}()
}

// Suspected item 1: DialWebSocket without a context deadline was
// unbounded against a peer that accepts and never answers.
func TestNeonWebSocketDefaultTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(io.Discard, c); c.Close() }()
		}
	}()
	l := NewLoader()
	l.Timeout = 300 * time.Millisecond
	start := time.Now()
	_, err = l.DialWebSocket(context.Background(), WebSocketRequest{URL: mustURL(t, "ws://"+ln.Addr().String()+"/"),
		Initiator: mustURL(t, "http://"+ln.Addr().String()+"/")})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("stalled handshake: err = %v after %v", err, time.Since(start))
	}
}

// MEDIUM-2: the context.AfterFunc closures read the conn variables that
// the TLS upgrade reassigned. Cancelling during wss: handshakes must be
// race-free (run with -race) and never leak or panic.
func TestNeonWebSocketCancelDuringTLS(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(400)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	l := &Loader{Client: srv.Client()}
	u := mustURL(t, strings.Replace(srv.URL, "https:", "wss:", 1)+"/")
	for i := 0; i < 40; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(time.Duration(i) * 250 * time.Microsecond)
			cancel()
		}()
		l.DialWebSocket(ctx, WebSocketRequest{URL: u, Initiator: mustURL(t, srv.URL)})
		cancel()
	}
}

// LOW-1: a symlink to a kernel magic link (/proc/self/exe, /proc/self/cwd)
// resolved to a path outside /proc and was served.
func TestNeonProcMagicSymlinks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	dir := t.TempDir()
	doc := fileReq(t, filepath.Join(dir, "a.html"))
	l := &Loader{}
	for _, target := range []string{"/proc/self/exe", "/proc/self/cwd", "/proc/self/fd/0", "/dev/fd/0", "/proc/self/root/etc/hostname"} {
		link := filepath.Join(dir, strings.ReplaceAll(strings.Trim(target, "/"), "/", "_"))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := get(t, l, FilePathToURL(link), func(r *Request) { r.Initiator = doc; r.Dest = DestImage }); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("link to %s: err = %v", target, err)
		}
		// also through a relative link to the link and a directory link
		rel := link + ".rel"
		os.Symlink(filepath.Base(link), rel)
		if _, err := get(t, l, FilePathToURL(rel), func(r *Request) { r.Initiator = doc; r.Dest = DestImage }); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("relative link chain to %s: err = %v", target, err)
		}
	}
	// ordinary symlinks still work
	real := filepath.Join(dir, "real.txt")
	os.WriteFile(real, []byte("ok"), 0o600)
	os.Symlink("real.txt", filepath.Join(dir, "ok.txt"))
	os.MkdirAll(filepath.Join(dir, "d", "e"), 0o700)
	os.WriteFile(filepath.Join(dir, "d", "e", "f.txt"), []byte("ok"), 0o600)
	os.Symlink("d/e", filepath.Join(dir, "de"))
	for _, p := range []string{filepath.Join(dir, "ok.txt"), filepath.Join(dir, "de", "f.txt")} {
		if resp, err := get(t, l, FilePathToURL(p), func(r *Request) { r.Initiator = doc; r.Dest = DestImage }); err != nil || string(resp.Body) != "ok" {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// LOW-2: translated and special-purpose addresses classified as public.
func TestNeonSpecialPurposeAddresses(t *testing.T) {
	for s, want := range map[string]AddressSpace{
		"64:ff9b:1::127.0.0.1":       AddressLoopback,
		"64:ff9b:1::10.0.0.1":        AddressPrivate,
		"64:ff9b:1::8.8.8.8":         AddressPrivate, // local-use prefix
		"::ffff:0:127.0.0.1":         AddressLoopback,
		"::ffff:0:192.168.0.1":       AddressPrivate,
		"2002:7f00:0001::1":          AddressLoopback,
		"2002:c0a8:0101::1":          AddressPrivate,
		"2002:0808:0808::1":          AddressPublic,
		"255.255.255.255":            AddressPrivate,
		"198.18.0.1":                 AddressPrivate,
		"198.19.255.254":             AddressPrivate,
		"198.20.0.1":                 AddressPublic,
		"64:ff9b::808:808":           AddressPublic,
		"2001:4860:4860::8888":       AddressPublic,
		"::ffff:8.8.8.8":             AddressPublic,
		"64:ff9b:1::169.254.169.254": AddressPrivate,
	} {
		if got := ClassifyIP(netip.MustParseAddr(s)); got != want {
			t.Errorf("ClassifyIP(%s) = %v, want %v", s, got, want)
		}
	}
	for _, s := range []string{"64:ff9b:1::169.254.169.254", "::ffff:0:169.254.169.254", "2002:a9fe:a9fe::1"} {
		if !IsCloudMetadataIP(netip.MustParseAddr(s)) {
			t.Errorf("%s not a metadata address", s)
		}
	}
}
