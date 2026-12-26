package netload

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func isoLoader(t *testing.T, addr string) *Loader {
	t.Helper()
	tr := NewTransport()
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &Loader{Client: &http.Client{Transport: tr}, Jar: NewCookieJar(), Cache: NewCache(0), HSTS: NewHSTS()}
}

func isoURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func isoFetch(t *testing.T, l *Loader, req Request) *Response {
	t.Helper()
	r, err := l.Fetch(context.Background(), req)
	if err != nil {
		t.Fatalf("%s: %v", req.URL, err)
	}
	return r
}

// A document of a cross-site frame (its about:srcdoc child, or the
// top-level site's page nested in another site: A>B>A) is cross-site for
// SameSite cookies, HTTP auth and the cache partition, although its URL
// says nothing (Request.CrossSiteAncestor).
func TestCrossSiteAncestorRequests(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/probe":
			mu.Lock()
			got[r.URL.Query().Get("from")] = r.Header.Get("Cookie") + "|" + r.Header.Get("Authorization")
			mu.Unlock()
		case "/cached":
			hits.Add(1)
			w.Header().Set("Cache-Control", "max-age=3600")
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := isoLoader(t, srv.Listener.Addr().String())
	top := isoURL(t, "http://victim.test/page")
	l.Jar.(*CookieJar).SetCookiesFromResponse(top, []*http.Cookie{
		{Name: "strict", Value: "S", Path: "/", SameSite: http.SameSiteStrictMode},
		{Name: "lax", Value: "L", Path: "/", SameSite: http.SameSiteLaxMode},
	}, CookieContext{TopLevelNav: true, TopLevelSite: top})
	isoFetch(t, l, Request{URL: isoURL(t, "http://victim.test/cached"), Dest: DestImage, Initiator: top, TopLevel: top})

	srcdoc := isoURL(t, "about:srcdoc")
	for _, c := range []struct {
		from string
		ini  *url.URL
		xs   bool
		want bool // Strict/Lax cookies sent
	}{
		{"first", top, false, true},
		{"srcdoc-own", srcdoc, false, true}, // the top-level document's own srcdoc frame
		{"srcdoc-xs", srcdoc, true, false},  // the srcdoc frame of a cross-site frame
		{"aba", isoURL(t, "http://victim.test/inner"), true, false},
	} {
		isoFetch(t, l, Request{URL: isoURL(t, "http://victim.test/probe?from="+c.from), Dest: DestImage,
			Initiator: c.ini, TopLevel: top, CrossSiteAncestor: c.xs})
		mu.Lock()
		v := got[c.from]
		mu.Unlock()
		if has := strings.Contains(v, "strict=S") || strings.Contains(v, "lax=L"); has != c.want {
			t.Errorf("%s: cookies %q, want Strict/Lax %v", c.from, v, c.want)
		}
		cr := Request{URL: isoURL(t, "http://victim.test/cached"), Dest: DestImage, Initiator: c.ini, TopLevel: top, CrossSiteAncestor: c.xs}
		if fp := cachePartition(&cr, cr.URL) == "http://victim.test http://victim.test"; fp != c.want {
			t.Errorf("%s: first-party cache partition = %v, want %v", c.from, fp, c.want)
		}
		if c.from == "srcdoc-xs" || c.want {
			if r := isoFetch(t, l, cr); r.FromCache != c.want {
				t.Errorf("%s: served from the first-party cache = %v, want %v", c.from, r.FromCache, c.want)
			}
		}
	}
	if !initiatorInTopLevelSite(&Request{Initiator: srcdoc, TopLevel: top}) || initiatorInTopLevelSite(&Request{Initiator: srcdoc, TopLevel: top, CrossSiteAncestor: true}) {
		t.Error("initiatorInTopLevelSite ignores CrossSiteAncestor")
	}
	// HTTP auth: never preemptively for a cross-site ancestor
	if l.authUseAllowed(&Request{Dest: DestImage, Initiator: srcdoc, TopLevel: top, CrossSiteAncestor: true, Credentials: CredentialsInclude}, isoURL(t, "http://victim.test/x")) {
		t.Error("credentials used for a request with a cross-site ancestor")
	}
	// network partition: cross-site
	if p := netPartition(&Request{Dest: DestImage, Initiator: srcdoc, TopLevel: top, CrossSiteAncestor: true}, isoURL(t, "http://victim.test/x")); p != "http://victim.test cross-site" {
		t.Errorf("network partition %q", p)
	}
}

// A subresource redirected through another site comes back cross-site
// (no Strict/Lax cookies on the later hops); a same-site chain keeps them.
func TestRedirectChainSameSiteTaint(t *testing.T) {
	var mu sync.Mutex
	end := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "http://b.test/mid?"+r.URL.RawQuery, http.StatusFound)
		case "/same":
			http.Redirect(w, r, "http://www.a.test/end?same", http.StatusFound)
		case "/mid":
			http.Redirect(w, r, "http://a.test/end?"+r.URL.RawQuery, http.StatusFound)
		case "/end":
			mu.Lock()
			end[r.URL.RawQuery] = r.Header.Get("Cookie")
			mu.Unlock()
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := isoLoader(t, srv.Listener.Addr().String())
	a := isoURL(t, "http://a.test/page")
	l.Jar.(*CookieJar).SetCookiesFromResponse(a, []*http.Cookie{
		{Name: "strict", Value: "S", Path: "/", Domain: "a.test", SameSite: http.SameSiteStrictMode},
		{Name: "lax", Value: "L", Path: "/", Domain: "a.test", SameSite: http.SameSiteLaxMode},
	}, CookieContext{TopLevelNav: true, TopLevelSite: a})
	isoFetch(t, l, Request{URL: isoURL(t, "http://a.test/start?xs"), Dest: DestImage, Initiator: a, TopLevel: a})
	isoFetch(t, l, Request{URL: isoURL(t, "http://a.test/same"), Dest: DestImage, Initiator: a, TopLevel: a})
	mu.Lock()
	defer mu.Unlock()
	if v := end["xs"]; strings.Contains(v, "strict=") || strings.Contains(v, "lax=") {
		t.Errorf("a.test -> b.test -> a.test: Strict/Lax cookies sent on the last hop: %q", v)
	}
	if v := end["same"]; !strings.Contains(v, "strict=S") {
		t.Errorf("same-site redirect lost the Strict cookie: %q", v)
	}
	if !redirectChainCrossSite(&Request{Dest: DestImage, TopLevel: a}, []*url.URL{isoURL(t, "http://b.test/")}) ||
		redirectChainCrossSite(&Request{Dest: DestDocument, TopLevel: a}, []*url.URL{isoURL(t, "http://b.test/")}) {
		t.Error("redirectChainCrossSite")
	}
}

// An unsafe request invalidates the URL in its own cache partition only.
func TestUnsafeMethodInvalidatesOwnPartition(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			gets.Add(1)
			w.Header().Set("Cache-Control", "max-age=3600")
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := isoLoader(t, srv.Listener.Addr().String())
	a, b := isoURL(t, "http://site-a.test/"), isoURL(t, "http://site-b.test/")
	target := isoURL(t, "http://victim.test/res")
	get := func(top *url.URL) bool {
		return isoFetch(t, l, Request{URL: target, Dest: DestImage, Initiator: top, TopLevel: top}).FromCache
	}
	get(a)
	get(b)
	if !get(a) || !get(b) {
		t.Fatal("setup: not cached")
	}
	isoFetch(t, l, Request{URL: target, Method: "POST", Dest: DestEmpty, Initiator: b, TopLevel: b})
	if !get(a) {
		t.Error("site-b's POST evicted site-a's cached copy")
	}
	if get(b) {
		t.Error("site-b's POST did not invalidate its own cached copy")
	}
}

// RFC 9111 §4.4: a non-error response to an unsafe method invalidates
// same-origin Location and Content-Location URIs within the request's
// own cache partition, never across origins or partitions, and safe
// methods (OPTIONS) do not invalidate.
func TestUnsafeMethodInvalidatesLocationAndContentLocation(t *testing.T) {
	var cartVer, itemVer, otherVer atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cart":
			v := cartVer.Add(1)
			w.Header().Set("Cache-Control", "max-age=3600")
			w.Write([]byte("cart-v" + itoaIso(int(v))))
		case "/cart/add":
			w.Header().Set("Location", "/cart")
			w.WriteHeader(http.StatusSeeOther)
		case "/item/1":
			v := itemVer.Add(1)
			w.Header().Set("Cache-Control", "max-age=3600")
			w.Write([]byte("item-v" + itoaIso(int(v))))
		case "/edit":
			w.Header().Set("Content-Location", "/item/1")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("edited"))
		case "/other":
			v := otherVer.Add(1)
			w.Header().Set("Cache-Control", "max-age=3600")
			w.Write([]byte("other-v" + itoaIso(int(v))))
		case "/cross-loc":
			w.Header().Set("Location", "http://other.test/other")
			w.Header().Set("Content-Location", "http://other.test/other")
			w.WriteHeader(http.StatusCreated)
		case "/opt":
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	l := isoLoader(t, srv.Listener.Addr().String())
	siteA := isoURL(t, "http://shop.test/")
	siteB := isoURL(t, "http://other-top.test/")

	// Prime cache in siteA (document + subresource partitions) and siteB.
	rCart := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cart"), Dest: DestDocument, Initiator: siteA})
	if string(rCart.Body) != "cart-v1" {
		t.Fatalf("prime cart: %q", rCart.Body)
	}
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cart"), Dest: DestDocument, Initiator: siteA}); !r.FromCache {
		t.Fatal("cart not cached")
	}
	isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cart"), Dest: DestEmpty, Initiator: siteB, TopLevel: siteB})
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cart"), Dest: DestEmpty, Initiator: siteB, TopLevel: siteB}); !r.FromCache {
		t.Fatal("siteB cart not cached")
	}

	// POST /cart/add -> 303 Location: /cart must invalidate /cart in siteA
	// before following the redirect, so the final response is fresh.
	rPost := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cart/add"), Method: "POST", Dest: DestDocument, Initiator: siteA})
	if rPost.FromCache || string(rPost.Body) != "cart-v3" {
		t.Errorf("POST->303 Location /cart: fromCache=%v body=%q, want fresh cart-v3", rPost.FromCache, rPost.Body)
	}
	// Partition B's cached /cart must stay intact.
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cart"), Dest: DestEmpty, Initiator: siteB, TopLevel: siteB}); !r.FromCache {
		t.Error("POST in siteA invalidated siteB's cached /cart")
	}

	// PUT /edit with Content-Location: /item/1 invalidates /item/1 in siteA.
	isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/item/1"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA})
	isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/other"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA})
	isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/edit"), Method: "PUT", Dest: DestEmpty, Initiator: siteA, TopLevel: siteA})
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/item/1"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA}); r.FromCache {
		t.Error("PUT with Content-Location: /item/1 did not invalidate /item/1")
	}
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/other"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA}); !r.FromCache {
		t.Error("PUT invalidated unrelated /other")
	}

	// Safe method OPTIONS must not invalidate /item/1.
	isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/item/1"), Method: "OPTIONS", Dest: DestEmpty, Initiator: siteA, TopLevel: siteA})
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/item/1"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA}); !r.FromCache {
		t.Error("safe OPTIONS request invalidated /item/1")
	}

	// Cross-origin Location / Content-Location must not invalidate another origin.
	isoFetch(t, l, Request{URL: isoURL(t, "http://other.test/other"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA})
	isoFetch(t, l, Request{URL: isoURL(t, "http://shop.test/cross-loc"), Method: "POST", Dest: DestEmpty, Initiator: siteA, TopLevel: siteA})
	if r := isoFetch(t, l, Request{URL: isoURL(t, "http://other.test/other"), Dest: DestEmpty, Initiator: siteA, TopLevel: siteA}); !r.FromCache {
		t.Error("cross-origin Location/Content-Location invalidated other.test")
	}
}

type isoStore struct {
	mu      sync.Mutex
	deleted []string
	urls    []string
}

func (s *isoStore) Load(string) (*CachedResponse, bool) { return nil, false }
func (s *isoStore) Save(*CachedResponse)                {}
func (s *isoStore) Clear()                              {}
func (s *isoStore) Delete(k string) {
	s.mu.Lock()
	s.deleted = append(s.deleted, k)
	s.mu.Unlock()
}
func (s *isoStore) DeleteURL(u string) {
	s.mu.Lock()
	s.urls = append(s.urls, u)
	s.mu.Unlock()
}

func TestInvalidateInStore(t *testing.T) {
	st := &isoStore{}
	c := NewCache(0)
	c.Store = st
	u := isoURL(t, "http://victim.test/res")
	c.invalidateIn("http://site-b.test http://site-b.test", u)
	if len(st.urls) != 0 {
		t.Fatal("DeleteURL (every partition) called")
	}
	if len(st.deleted) != 8 {
		t.Fatalf("deleted %v", st.deleted)
	}
	for _, k := range st.deleted {
		if !strings.HasPrefix(k, "http://site-b.test http://site-b.test #") {
			t.Errorf("deleted key of another partition: %q", k)
		}
	}
}

// Responses for unrelated opaque top-level documents (data:, file:)
// are not cached: they would share one partition.
func TestOpaqueTopLevelNoSharedCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Write([]byte("tracked"))
	}))
	defer srv.Close()
	l := isoLoader(t, srv.Listener.Addr().String())
	target := isoURL(t, "http://tracker.test/pixel")
	for _, pair := range [][2]string{{"data:text/html,doc1", "data:text/html,doc2"}, {"file:///tmp/doc1.html", "file:///tmp/doc2.html"}} {
		d1, d2 := isoURL(t, pair[0]), isoURL(t, pair[1])
		isoFetch(t, l, Request{URL: target, Dest: DestImage, Initiator: d1, TopLevel: d1})
		if r := isoFetch(t, l, Request{URL: target, Dest: DestImage, Initiator: d2, TopLevel: d2}); r.FromCache {
			t.Errorf("%s and %s share a cache partition", pair[0], pair[1])
		}
	}
	// http(s) top-level documents are still cached
	top := isoURL(t, "http://site.test/")
	isoFetch(t, l, Request{URL: target, Dest: DestImage, Initiator: top, TopLevel: top})
	if r := isoFetch(t, l, Request{URL: target, Dest: DestImage, Initiator: top, TopLevel: top}); !r.FromCache {
		t.Error("an http top-level document's subresource is no longer cached")
	}
}

// Strict-Transport-Security from a third-party subresource is ignored
// (an "HSTS supercookie" readable on any site); top-level navigations and
// the top-level site's own subresources still set it.
func TestHSTSThirdPartyIgnored(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		w.Write([]byte("tls-ok"))
	}))
	defer tlsSrv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(tlsSrv.Certificate())
	tr := NewTransport()
	tr.Proxy = nil
	tr.TLSClientConfig.RootCAs = pool
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, tlsSrv.Listener.Addr().String())
	}
	defer tr.CloseIdleConnections()
	jar := NewCookieJar()
	jar.SetThirdPartyPolicy(func(top, site string) ThirdPartyCookieMode { return ThirdPartyCookiesBlock })
	l := &Loader{Client: &http.Client{Transport: tr}, Jar: jar, HSTS: NewHSTS(), Cache: NewCache(0)}
	siteA := isoURL(t, "https://site-a.test/")
	// the httptest certificate covers example.com
	isoFetch(t, l, Request{URL: isoURL(t, "https://example.com/set"), Dest: DestImage, Initiator: siteA, TopLevel: siteA})
	if l.HSTS.ShouldUpgrade("example.com") {
		t.Fatal("a third-party image set HSTS")
	}
	// the site's own subresource
	own := isoURL(t, "https://www.example.com/")
	isoFetch(t, l, Request{URL: isoURL(t, "https://example.com/own"), Dest: DestImage, Initiator: own, TopLevel: own})
	if !l.HSTS.ShouldUpgrade("example.com") {
		t.Fatal("a first-party subresource did not set HSTS")
	}
	l.HSTS.Clear()
	// a top-level navigation
	isoFetch(t, l, Request{URL: isoURL(t, "https://example.com/"), Dest: DestDocument})
	if !l.HSTS.ShouldUpgrade("example.com") {
		t.Fatal("a top-level navigation did not set HSTS")
	}
	// a cross-site ancestor's document of the same site does not
	l.HSTS.Clear()
	top := isoURL(t, "https://example.com/top")
	isoFetch(t, l, Request{URL: isoURL(t, "https://example.com/x"), Dest: DestImage, Initiator: isoURL(t, "about:srcdoc"), TopLevel: top, CrossSiteAncestor: true})
	if l.HSTS.ShouldUpgrade("example.com") {
		t.Fatal("a request with a cross-site ancestor set HSTS")
	}
}

func TestHSTSRemoveSite(t *testing.T) {
	h := NewHSTS()
	exp := time.Now().Add(time.Hour)
	h.Import([]HSTSEntry{{Host: "sso.example", Expires: exp}, {Host: "a.sso.example", Expires: exp}, {Host: "b.c.sso.example", Expires: exp}, {Host: "other.example", Expires: exp}})
	changed := 0
	h.OnChange = func() { changed++ }
	if n := h.RemoveSite("www.sso.example"); n != 3 {
		t.Fatalf("removed %d, want 3", n)
	}
	if changed != 1 || h.ShouldUpgrade("a.sso.example") || !h.ShouldUpgrade("other.example") {
		t.Fatalf("after RemoveSite: changed %d entries %v", changed, h.Entries())
	}
	if h.RemoveSite("sso.example") != 0 || h.RemoveSite("") != 0 || h.RemoveSite("[::1]") != 0 {
		t.Fatal("second RemoveSite removed entries")
	}
}

// The CORS-preflight store lives on the profile's NetworkState: loaders
// of one profile share it, another profile (container, private window)
// has its own, and Clear empties it.
func TestPreflightCacheScope(t *testing.T) {
	ns := NewNetworkState(true)
	l1, l2 := &Loader{Net: ns}, &Loader{Net: ns}
	other := &Loader{Net: NewNetworkState(false)}
	now := time.Now()
	l1.Preflights().Put("k", PreflightEntry{Methods: []string{"PUT"}, Expires: now.Add(time.Minute)}, now)
	if _, ok := l2.Preflights().Get("k", now); !ok {
		t.Fatal("loaders of one profile do not share preflights")
	}
	if _, ok := other.Preflights().Get("k", now); ok {
		t.Fatal("another profile sees the preflight")
	}
	if _, ok := l1.Preflights().Get("k", now.Add(2*time.Minute)); ok {
		t.Fatal("expired entry returned")
	}
	l1.Preflights().Put("k", PreflightEntry{Expires: now.Add(time.Minute)}, now)
	ns.Clear()
	if l1.Preflights().Len() != 0 {
		t.Fatal("NetworkState.Clear kept preflights")
	}
	for i := 0; i < MaxPreflightEntries+10; i++ {
		l1.Preflights().Put(strings.Repeat("x", i%7)+string(rune('a'+i%26))+itoaIso(i), PreflightEntry{Expires: now.Add(time.Minute)}, now)
	}
	if n := l1.Preflights().Len(); n > MaxPreflightEntries {
		t.Fatalf("%d entries", n)
	}
	// partitions: cross-site embed vs first party, opaque top-level
	u := isoURL(t, "https://api.test/x")
	a, b := isoURL(t, "https://site-a.test/"), isoURL(t, "https://site-b.test/")
	emb := isoURL(t, "https://embed.test/")
	if NetworkPartition(&Request{Dest: DestEmpty, Initiator: emb, TopLevel: a}, u) == NetworkPartition(&Request{Dest: DestEmpty, Initiator: emb, TopLevel: b}, u) {
		t.Error("an embed on two sites shares a network partition")
	}
	if p := NetworkPartition(&Request{Dest: DestEmpty, Initiator: isoURL(t, "data:,x"), TopLevel: isoURL(t, "data:,x")}, u); p != "" {
		t.Errorf("opaque top-level partition %q", p)
	}
}

func itoaIso(i int) string {
	var b []byte
	for {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
		if i == 0 {
			return string(b)
		}
	}
}
