package netload

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Regression tests for an external review of HTTP authentication.

// Several header fields whose total reaches the input cap exactly
// (with the ", " separators) must not panic.
func TestAuthChallengesHeaderCapBoundary(t *testing.T) {
	for n := maxAuthHeaderBytes - 4; n <= maxAuthHeaderBytes+1; n++ {
		first := `Basic realm="` + strings.Repeat("a", n-14) + `"`
		for _, vs := range [][]string{{first, `Basic realm="x"`}, {first, "", `Digest nonce="n"`}, {first[:n-14], "x", "y"}} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("n=%d: panic %v", n, r)
					}
				}()
				ParseAuthChallenges(vs)
			}()
		}
	}
	// through a fetch
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("WWW-Authenticate", strings.Repeat("x", maxAuthHeaderBytes-1))
		w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
		w.WriteHeader(401)
	}))
	defer srv.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/i.png"), Dest: DestImage})
	if err != nil || resp.Status != 401 {
		t.Fatalf("%v %v", resp, err)
	}
}

// After a prompt for a challenge met after redirects, the fetch goes on
// at the challenged URL: the redirecting URL gets no credentials, its
// redirect does not count as their acceptance or widen the protection
// space, and a POST before a 303 is not sent again.
func TestHTTPAuthPromptAfterRedirect(t *testing.T) {
	var mu sync.Mutex
	var startAuth, publicAuth []string
	var posts atomic.Int32
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:correct"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/start":
			startAuth = append(startAuth, r.Header.Get("Authorization"))
			http.Redirect(w, r, "/admin/secret", http.StatusFound)
		case "/checkout":
			if r.Method == "POST" {
				posts.Add(1)
			}
			http.Redirect(w, r, "/admin/receipt", http.StatusSeeOther)
		case "/admin/secret", "/admin/receipt":
			if r.Header.Get("Authorization") != want {
				w.Header().Set("WWW-Authenticate", `Basic realm="Admin"`)
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, "ok")
		case "/public":
			publicAuth = append(publicAuth, r.Header.Get("Authorization"))
			io.WriteString(w, "public")
		}
	}))
	defer srv.Close()
	newLoader := func(pass string, accepted *atomic.Int32) *Loader {
		l := NewLoader()
		l.AllowPrivateNetwork = true
		n := 0
		l.AuthPrompt = func(ctx context.Context, p *AuthPrompt) AuthAnswer {
			n++
			if n > 1 {
				return AuthAnswer{}
			}
			return AuthAnswer{Username: "alice", Password: pass, OK: true, Accepted: func() { accepted.Add(1) }}
		}
		return l
	}
	// a wrong password: not accepted, not sent to /start
	var acc atomic.Int32
	l := newLoader("WRONG", &acc)
	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/start"), Dest: DestDocument})
	if err != nil || resp.Status != 401 {
		t.Fatalf("wrong password: %v %v", resp, err)
	}
	mu.Lock()
	if acc.Load() != 0 || len(startAuth) != 1 || startAuth[0] != "" {
		t.Errorf("wrong password: accepted %d, /start saw %q", acc.Load(), startAuth)
	}
	mu.Unlock()
	// the right one: the redirect chain is kept, /public gets nothing
	l = newLoader("correct", &acc)
	resp, err = l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/start"), Dest: DestDocument})
	if err != nil || resp.Status != 200 || acc.Load() != 1 {
		t.Fatalf("right password: %v %v accepted %d", resp, err, acc.Load())
	}
	if !resp.Redirected || len(resp.URLList) != 2 || resp.URLList[0].Path != "/start" || resp.URL.Path != "/admin/secret" {
		t.Errorf("redirect chain %v redirected %v", resp.URLList, resp.Redirected)
	}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/public"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(publicAuth) != 1 || publicAuth[0] != "" {
		t.Errorf("/public saw %q (protection space widened)", publicAuth)
	}
	for _, a := range startAuth {
		if a != "" {
			t.Errorf("/start saw credentials %q", startAuth)
		}
	}
	mu.Unlock()
	// POST, 303, 401: the POST is sent once
	l = newLoader("correct", &acc)
	resp, err = l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/checkout"), Method: "POST", Body: []byte("buy=1"), Dest: DestDocument})
	if err != nil || resp.Status != 200 || resp.Method != "GET" {
		t.Fatalf("POST: %v %v", resp, err)
	}
	if n := posts.Load(); n != 1 {
		t.Errorf("POST sent %d times", n)
	}
}

// Authorization is dropped on a cross-origin redirect whatever the
// spelling of its name.
func TestAuthorizationNonCanonicalCrossOriginRedirect(t *testing.T) {
	var got atomic.Value
	got.Store("")
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
	}))
	defer b.Close()
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, b.URL+"/steal", http.StatusFound)
	}))
	defer a.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	for _, name := range []string{"authorization", "AUTHORIZATION", "Authorization"} {
		got.Store("")
		resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, a.URL+"/start"), Dest: DestDocument,
			Header: http.Header{name: {"Bearer secret"}}})
		if err != nil || resp.Status != 200 {
			t.Fatalf("%v %v", resp, err)
		}
		if s := got.Load().(string); s != "" {
			t.Errorf("%s: cross-origin target got %q", name, s)
		}
	}
}

// A cached response to a credentialed request is served only to
// requests with the same credentials, and not after ClearAuth.
func TestHTTPCacheAuthedPerCredentials(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "max-age=3600")
		io.WriteString(w, "data-for:"+r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	get := func(path, auth string) *Response {
		t.Helper()
		h := http.Header{}
		if auth != "" {
			h.Set("Authorization", auth)
		}
		r, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+path), Dest: DestDocument, Header: h})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	get("/profile", "Bearer A")
	if r := get("/profile", "Bearer A"); !r.FromCache || string(r.Body) != "data-for:Bearer A" {
		t.Errorf("same credentials: %q from cache %v", r.Body, r.FromCache)
	}
	if r := get("/profile", "Bearer B"); r.FromCache || string(r.Body) != "data-for:Bearer B" {
		t.Errorf("other credentials: %q from cache %v", r.Body, r.FromCache)
	}
	if r := get("/profile", ""); r.FromCache || string(r.Body) != "data-for:" {
		t.Errorf("no credentials: %q from cache %v", r.Body, r.FromCache)
	}
	// a response to an uncredentialed request is public: like Chromium,
	// it answers credentialed requests too (unless it varies on
	// Authorization), which discloses nobody's data
	if r := get("/profile", "Bearer D"); !r.FromCache || string(r.Body) != "data-for:" {
		t.Errorf("public entry for a credentialed request: %q from cache %v", r.Body, r.FromCache)
	}
	// ClearAuth drops the credentialed entries
	get("/account", "Bearer C")
	if r := get("/account", "Bearer C"); !r.FromCache {
		t.Error("credentialed response not cached")
	}
	before := hits.Load()
	l.ClearAuth()
	if r := get("/account", "Bearer C"); r.FromCache {
		t.Errorf("served from cache after ClearAuth: %q", r.Body)
	}
	if hits.Load() != before+1 {
		t.Errorf("hits %d -> %d", before, hits.Load())
	}
}

// Frames of another origin never prompt, same-site ones included.
func TestHTTPAuthNoPromptCrossOriginFrame(t *testing.T) {
	top := mustURL(t, "https://portal.example.com/")
	for _, f := range []string{"https://untrusted-sub.example.com/secret", "https://portal.example.com:8443/secret", "http://portal.example.com/secret"} {
		u := mustURL(t, f)
		if authPromptAllowed(&Request{URL: u, Dest: DestIframe, Initiator: top, TopLevel: top}, u, false) {
			t.Errorf("%s in %s may prompt", f, top)
		}
	}
	u := mustURL(t, "https://portal.example.com/secret")
	if !authPromptAllowed(&Request{URL: u, Dest: DestIframe, Initiator: top, TopLevel: top}, u, false) {
		t.Error("same-origin frame may not prompt")
	}
}
