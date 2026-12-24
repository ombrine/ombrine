package secfetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/origin"
	"browser/netload"
)

// site is a loopback server that records the Origin and Cookie headers
// of every request.
type site struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string // "METHOD /path origin=<Origin> cookie=<Cookie>"
}

func newSite(t *testing.T, h func(s *site, w http.ResponseWriter, r *http.Request)) *site {
	s := &site{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Method+" "+r.URL.Path+" origin="+r.Header.Get("Origin")+" cookie="+r.Header.Get("Cookie"))
		s.mu.Unlock()
		h(s, w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *site) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

func (s *site) has(prefix string) bool {
	for _, r := range s.log() {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

func mustURL(t *testing.T, s string) *url.URL {
	u, err := netload.ParseURL(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func originOf(t *testing.T, s string) origin.Origin { return origin.FromURL(mustURL(t, s)) }

func fetch(t *testing.T, l *netload.Loader, req Request) (*Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return Fetch(ctx, l, req)
}

func TestSameOriginAndNoCORS(t *testing.T) {
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) { w.Write([]byte("B")) })
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/to-b" {
			http.Redirect(w, r, b.URL+"/x", http.StatusFound)
			return
		}
		w.Write([]byte("A"))
	})
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	r, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/x"), Mode: CORS, Origin: ao})
	if err != nil || r.Tainting != Basic {
		t.Fatalf("same-origin cors: %v %v", r, err)
	}
	r, err = fetch(t, l, Request{URL: mustURL(t, b.URL+"/x"), Mode: NoCORS, Origin: ao})
	if err != nil || r.Tainting != Opaque {
		t.Fatalf("cross-origin no-cors: tainting %v err %v", r.Tainting, err)
	}
	// a same-origin URL that redirects cross-origin is opaque in no-cors mode
	r, err = fetch(t, l, Request{URL: mustURL(t, a.URL+"/to-b"), Mode: NoCORS, Origin: ao})
	if err != nil || r.Tainting != Opaque || !r.Redirected {
		t.Fatalf("redirected no-cors: %+v err %v", r, err)
	}
	// ... and fails the CORS check in CORS mode (no ACAO on B)
	if _, err = fetch(t, l, Request{URL: mustURL(t, a.URL+"/to-b"), Mode: CORS, Origin: ao}); !IsPolicyError(err) {
		t.Fatalf("redirected cors without ACAO: %v", err)
	}
	// same-origin mode refuses cross-origin URLs and redirects
	if _, err = fetch(t, l, Request{URL: mustURL(t, a.URL+"/to-b"), Mode: SameOrigin, Origin: ao}); !IsPolicyError(err) {
		t.Fatalf("same-origin mode redirect: %v", err)
	}
	// no-cors requests must follow redirects
	if _, err = fetch(t, l, Request{URL: mustURL(t, b.URL+"/x"), Mode: NoCORS, Redirect: netload.RedirectManual, Origin: ao}); err == nil {
		t.Fatalf("cross-origin no-cors with redirect mode manual succeeded")
	}
}

func TestOpaqueOriginIsCrossOriginWithItsURL(t *testing.T) {
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			http.SetCookie(w, &http.Cookie{Name: "c", Value: "1", Path: "/"})
		}
		if r.URL.Path == "/null-ok" {
			w.Header().Set("Access-Control-Allow-Origin", "null")
		}
		w.Write([]byte("ok"))
	})
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	if _, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/set"), Mode: CORS, Origin: ao}); err != nil {
		t.Fatal(err)
	}
	opaque := origin.NewOpaque()
	ini := mustURL(t, a.URL+"/sandboxed")
	// an opaque document fetching its own URL's origin: CORS, "Origin:
	// null", no credentials in same-origin mode, and the CORS check fails
	if _, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/private"), Mode: CORS, Origin: opaque, Initiator: ini}); !IsPolicyError(err) {
		t.Fatalf("opaque fetch of its URL origin passed: %v", err)
	}
	if !a.has("GET /private origin=null cookie= ") && !a.has("GET /private origin=null cookie=") {
		t.Errorf("request not sent with Origin: null and without cookies: %v", a.log())
	}
	for _, r := range a.log() {
		if strings.HasPrefix(r, "GET /private") && strings.Contains(r, "cookie=c=1") {
			t.Errorf("credentials sent for an opaque origin in same-origin mode: %s", r)
		}
	}
	// "Access-Control-Allow-Origin: null" admits it
	r, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/null-ok"), Mode: CORS, Origin: opaque, Initiator: ini})
	if err != nil || r.Tainting != CORSOK {
		t.Fatalf("ACAO null: %v %v", r, err)
	}
}

func TestCredentialsInclude(t *testing.T) {
	var aURL string
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/star":
			w.Header().Set("Access-Control-Allow-Origin", "*")
		case "/exact":
			w.Header().Set("Access-Control-Allow-Origin", aURL)
		case "/exact-cred":
			w.Header().Set("Access-Control-Allow-Origin", aURL)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		w.Write([]byte("ok"))
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {})
	aURL = a.URL
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	cases := []struct {
		path string
		cred Credentials
		ok   bool
	}{
		{"/star", CredSameOrigin, true},
		{"/star", CredOmit, true},
		{"/star", CredInclude, false},      // wildcard not allowed with credentials
		{"/exact", CredInclude, false},     // needs Access-Control-Allow-Credentials
		{"/exact-cred", CredInclude, true}, // exact origin + ACAC: true
		{"/exact", CredSameOrigin, true},   // exact origin without credentials
		{"/none", CredSameOrigin, false},   // no ACAO
		{"/exact-cred", CredSameOrigin, true},
	}
	for _, c := range cases {
		_, err := fetch(t, l, Request{URL: mustURL(t, b.URL+c.path), Mode: CORS, Credentials: c.cred, Origin: ao})
		if (err == nil) != c.ok {
			t.Errorf("%s cred=%d: err=%v, want ok=%v", c.path, c.cred, err, c.ok)
		}
	}
}

func TestCrossOriginRedirectTaintsOrigin(t *testing.T) {
	var cURL string
	c := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Write([]byte("C"))
	})
	cURL = c.URL
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.Redirect(w, r, cURL+"/final", http.StatusFound)
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, b.URL+"/hop", http.StatusFound)
	})
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	// A (same-origin) -> B: not tainted (A is the request origin);
	// B -> C: B is cross-origin to A, so the origin becomes "null"
	r, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/start"), Mode: CORS, Origin: ao})
	if err != nil {
		t.Fatal(err)
	}
	if !r.TaintedOrigin || r.Tainting != CORSOK {
		t.Errorf("tainted=%v tainting=%v", r.TaintedOrigin, r.Tainting)
	}
	if !b.has("GET /hop origin=" + a.URL) {
		t.Errorf("B did not get the real origin: %v", b.log())
	}
	if !c.has("GET /final origin=null") {
		t.Errorf("C did not get Origin: null after a cross-origin redirect: %v", c.log())
	}
	if r.URL.String() != cURL+"/final" || len(r.URLList) != 3 {
		t.Errorf("final URL %v list %v", r.URL, r.URLList)
	}
}

func TestPreflightAndCache(t *testing.T) {
	var aURL string
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", aURL)
		if r.Method == "OPTIONS" {
			if r.URL.Path == "/deny" {
				return // no Allow-Methods
			}
			w.Header().Set("Access-Control-Allow-Methods", "PUT")
			w.Header().Set("Access-Control-Allow-Headers", "x-custom")
			w.Header().Set("Access-Control-Max-Age", "600")
			return
		}
		w.Write([]byte("ok"))
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {})
	aURL = a.URL
	// a fresh loader: a fresh preflight cache (netload.Loader.Preflights)
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	req := Request{URL: mustURL(t, b.URL+"/res"), Method: "PUT", Mode: CORS, Origin: ao,
		Header: http.Header{"X-Custom": {"1"}}, UnsafeHeaders: []string{"x-custom"}}
	if _, err := fetch(t, l, req); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(t, l, req); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range b.log() {
		if strings.HasPrefix(r, "OPTIONS /res") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d preflights, want 1 (cached): %v", n, b.log())
	}
	// the preflight carried the request method and headers
	srv := b.log()
	if len(srv) < 2 || !strings.HasPrefix(srv[0], "OPTIONS /res origin="+a.URL) || !strings.HasPrefix(srv[1], "PUT /res") {
		t.Errorf("request order %v", srv)
	}
	// a header not in the cached allow list needs a new preflight, which fails
	req2 := req
	req2.Header = http.Header{"X-Other": {"1"}}
	req2.UnsafeHeaders = []string{"x-other"}
	if _, err := fetch(t, l, req2); !IsPolicyError(err) {
		t.Errorf("unlisted header allowed: %v", err)
	}
	// a refused method fails before the actual request is sent
	req3 := Request{URL: mustURL(t, b.URL+"/deny"), Method: "DELETE", Mode: CORS, Origin: ao}
	if _, err := fetch(t, l, req3); !IsPolicyError(err) {
		t.Errorf("DELETE without Allow-Methods: %v", err)
	}
	if b.has("DELETE /deny") {
		t.Errorf("actual request sent after a failed preflight")
	}
	// simple requests are not preflighted
	if _, err := fetch(t, l, Request{URL: mustURL(t, b.URL+"/simple"), Mode: CORS, Origin: ao}); err != nil {
		t.Fatal(err)
	}
	if b.has("OPTIONS /simple") {
		t.Errorf("simple request preflighted")
	}
}

func TestCredentialsSameOriginPerHop(t *testing.T) {
	var aURL string
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", aURL)
		w.Write([]byte("ok"))
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "a", Value: "1", Path: "/"})
		}
		w.Write([]byte("ok"))
	})
	aURL = a.URL
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	// B shares the host (127.0.0.1) and therefore cookies with A
	if _, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/set"), Mode: CORS, Origin: ao, Credentials: CredInclude}); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/same"), Mode: CORS, Origin: ao}); err != nil {
		t.Fatal(err)
	}
	if !a.has("GET /same origin= cookie=a=1") {
		t.Errorf("same-origin request without cookies: %v", a.log())
	}
	if _, err := fetch(t, l, Request{URL: mustURL(t, b.URL+"/cross"), Mode: CORS, Origin: ao}); err != nil {
		t.Fatal(err)
	}
	for _, r := range b.log() {
		if strings.Contains(r, "cookie=a=1") {
			t.Errorf("credentials sent cross-origin in same-origin credentials mode: %s", r)
		}
	}
}

func TestScriptMIME(t *testing.T) {
	ok := map[string]bool{"text/javascript": true, "application/javascript; charset=utf-8": true,
		"text/plain": false, "": false, "text/html": false, "application/json": false,
		// combined header values: the last valid type counts
		"application/javascript, text/javascript; charset=utf-8": true, "text/javascript, text/html": false,
		"text/html, text/javascript": true, "text/javascript, */*": true}
	for ct, want := range ok {
		r := &netload.Response{URL: &url.URL{Scheme: "https", Host: "x"}, Header: http.Header{}}
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if got := ScriptMIMEOK(r); got != want {
			t.Errorf("%q: %v, want %v", ct, got, want)
		}
	}
}

func TestUpgradedURLMixedImage(t *testing.T) {
	l := &netload.Loader{}
	ini, _ := url.Parse("https://a.example/page")
	u, _ := url.Parse("http://b.example:80/x.png")
	got := upgradedURL(l, Request{URL: u, Dest: netload.DestImage, Initiator: ini, TopLevel: ini}, u)
	if got.String() != "https://b.example/x.png" {
		t.Fatalf("image not upgraded: %s", got)
	}
	got = upgradedURL(l, Request{URL: u, Dest: netload.DestScript, Initiator: ini, TopLevel: ini}, u)
	if got.String() != u.String() {
		t.Fatalf("script must not be upgraded (netload blocks it): %s", got)
	}
}

// FetchStream applies the same per-hop policy as Fetch and hands over the
// final body as a stream (media; security review 3, M1/M7): a chain
// same-origin -> cross-origin -> same-origin stays opaque.
func TestFetchStreamTainting(t *testing.T) {
	big := strings.Repeat("x", 256<<10)
	var a *site
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/back" {
			http.Redirect(w, r, a.URL+"/big", http.StatusFound)
			return
		}
		w.Write([]byte(big))
	})
	a = newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/via-b" {
			http.Redirect(w, r, b.URL+"/back", http.StatusFound)
			return
		}
		w.Write([]byte(big))
	})
	l := netload.NewLoader()
	ao := originOf(t, a.URL)
	read := func(r *Response, st *netload.Stream) int {
		n := len(r.Body)
		if st != nil {
			defer st.Close()
			for {
				p, err := st.Next()
				n += len(p)
				if err != nil {
					break
				}
			}
		}
		return n
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, st, err := FetchStream(ctx, l, Request{URL: mustURL(t, a.URL+"/big"), Mode: NoCORS, Origin: ao})
	if err != nil || r.Tainting != Basic || read(r, st) != len(big) {
		t.Fatalf("same-origin stream: %v %v", r, err)
	}
	r, st, err = FetchStream(ctx, l, Request{URL: mustURL(t, a.URL+"/via-b"), Mode: NoCORS, Origin: ao})
	if err != nil || r.Tainting != Opaque || !r.Redirected || read(r, st) != len(big) {
		t.Fatalf("same->cross->same no-cors stream: tainting %v err %v", r.Tainting, err)
	}
	if _, st, err = FetchStream(ctx, l, Request{URL: mustURL(t, a.URL+"/via-b"), Mode: CORS, Origin: ao}); !IsPolicyError(err) || st != nil {
		t.Fatalf("same->cross->same cors stream without ACAO: %v", err)
	}
}
