package broker

import (
	"context"
	"errors"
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

// policyEnv is a tab whose document is on server a, fetching from a and
// from another origin, b.
type policyEnv struct {
	n      *Net
	a, b   *httptest.Server
	doc    DocID
	mu     sync.Mutex
	seen   []string // "METHOD path origin=..." as b saw them
	handle func(w http.ResponseWriter, r *http.Request)
}

func newPolicyEnv(t *testing.T, docHeader http.Header) *policyEnv {
	e := &policyEnv{}
	e.a = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range docHeader {
			w.Header()[k] = v
		}
		if r.URL.Path == "/go" {
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
			return
		}
		if r.URL.Path == "/json" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"secret": 1}`))
			return
		}
		w.Write([]byte("<!doctype html><title>a</title>"))
	}))
	t.Cleanup(e.a.Close)
	e.b = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.seen = append(e.seen, r.Method+" "+r.URL.Path+" origin="+r.Header.Get("Origin"))
		h := e.handle
		e.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(e.b.Close)
	e.n = NewNet(NewDocs(), &netload.Loader{})
	u, _ := url.Parse(e.a.URL + "/")
	resp, s, err := e.n.Do(context.Background(), NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: e.n.IssueNavToken(u)})
	if s != nil {
		s.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	e.doc = DocID(resp.Client)
	return e
}

func (e *policyEnv) serve(h func(w http.ResponseWriter, r *http.Request)) {
	e.mu.Lock()
	e.handle, e.seen = h, nil
	e.mu.Unlock()
}

func (e *policyEnv) requests() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.seen...)
}

func (e *policyEnv) fetch(r NetRequest) ([]byte, *netload.Response, error) {
	if r.Client == 0 {
		r.Client = e.doc
	}
	if r.Credentials == "" {
		r.Credentials = "include"
	}
	if r.Redirect == 0 {
		r.Redirect = netload.RedirectFollow
	}
	resp, s, err := e.n.Do(context.Background(), r)
	if err != nil {
		return nil, nil, err
	}
	body := append([]byte(nil), resp.Body...)
	if s != nil {
		rest, _ := s.ReadAll()
		s.Close()
		body = append(body, rest...)
	}
	return body, resp, nil
}

func typed(ct, body string, extra ...string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ct)
		for i := 0; i+1 < len(extra); i += 2 {
			w.Header().Set(extra[i], extra[i+1])
		}
		w.Write([]byte(body))
	}
}

func TestCORSInParent(t *testing.T) {
	e := newPolicyEnv(t, nil)
	aOrigin := strings.TrimSuffix(e.a.URL, "/")

	// No Access-Control-Allow-Origin: nothing reaches the tab.
	e.serve(typed("application/json", `{"secret": 1}`))
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/data", Mode: "cors"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("CORS without ACAO: %v", err)
	}
	if got := e.requests(); len(got) != 1 || got[0] != "GET /data origin="+aOrigin {
		t.Fatalf("the browser must send the document's Origin: %q", got)
	}
	// Allowed for the document's origin.
	e.serve(typed("application/json", `{"ok": 1}`, "Access-Control-Allow-Origin", aOrigin))
	if body, _, err := e.fetch(NetRequest{URL: e.b.URL + "/data", Mode: "cors", Credentials: "omit"}); err != nil || string(body) != `{"ok": 1}` {
		t.Fatalf("allowed CORS: %q %v", body, err)
	}
	// A wildcard does not allow a credentialed request.
	e.serve(typed("application/json", `{"ok": 1}`, "Access-Control-Allow-Origin", "*"))
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/data", Mode: "cors"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("credentialed CORS with *: %v", err)
	}
	// A tainted origin is "null", even towards the document's own origin.
	e.serve(typed("application/json", `{"ok": 1}`, "Access-Control-Allow-Origin", aOrigin))
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/data", Mode: "cors", Credentials: "omit", TaintedOrigin: true}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("tainted origin read with the document's ACAO: %v", err)
	}

	// A non-simple request is preflighted by the browser; refused, the
	// request itself never reaches the server.
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", aOrigin)
	})
	_, _, err := e.fetch(NetRequest{URL: e.b.URL + "/rpc", Method: "PUT", Header: http.Header{"X-Custom": {"1"}}, Mode: "cors", Credentials: "omit"})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("refused preflight: %v", err)
	}
	if got := e.requests(); len(got) != 1 || !strings.HasPrefix(got[0], "OPTIONS /rpc") {
		t.Fatalf("expected only the preflight, got %q", got)
	}
	// A simple method with a header that is not safelisted is
	// preflighted too.
	_, _, err = e.fetch(NetRequest{URL: e.b.URL + "/rpc", Method: "POST", Header: http.Header{"X-Custom": {"1"}}, Mode: "cors", Credentials: "omit"})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("refused preflight (header): %v", err)
	}
	if got := e.requests(); len(got) != 2 || !strings.HasPrefix(got[1], "OPTIONS /rpc") {
		t.Fatalf("expected only preflights, got %q", got)
	}
	// Accepted: preflight, then the request.
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", aOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "PUT")
		w.Header().Set("Access-Control-Allow-Headers", "x-custom")
		w.Write([]byte("done"))
	})
	body, _, err := e.fetch(NetRequest{URL: e.b.URL + "/rpc2", Method: "PUT", Header: http.Header{"X-Custom": {"1"}}, Mode: "cors", Credentials: "omit"})
	if err != nil || string(body) != "done" {
		t.Fatalf("accepted preflight: %q %v", body, err)
	}
	if got := e.requests(); len(got) != 2 || !strings.HasPrefix(got[0], "OPTIONS /rpc2") || !strings.HasPrefix(got[1], "PUT /rpc2") {
		t.Fatalf("expected preflight then PUT, got %q", got)
	}
	// Same origin: readable without CORS.
	if body, _, err := e.fetch(NetRequest{URL: e.a.URL + "/json", Mode: "cors"}); err != nil || !strings.Contains(string(body), "secret") {
		t.Fatalf("same-origin CORS: %q %v", body, err)
	}
}

func TestNoCORSInParent(t *testing.T) {
	e := newPolicyEnv(t, nil)
	png := "\x89PNG\r\n\x1a\nrest"
	cases := []struct {
		name  string
		h     func(w http.ResponseWriter, r *http.Request)
		block bool
	}{
		{"JSON", typed("application/json", `{"secret": 1}`), true},
		{"JSON with a parser breaker", typed("application/javascript", `)]}'`+"\n"+`{"secret": 1}`), false}, // not a protected type
		{"JSON as text/plain", typed("text/plain", `{"secret": 1}`), true},
		{"breaker as JSON", typed("application/json", `for(;;);{"a":1}`), true},
		{"HTML", typed("text/html", "<!DOCTYPE html><title>inbox</title>"), true},
		{"HTML comment", typed("text/html", "  <!-- x -->"), true},
		{"script served as HTML", typed("text/html", "var x = 1;"), false},
		{"HTML with nosniff", typed("text/html", "var x = 1;", "X-Content-Type-Options", "nosniff"), true},
		{"XML", typed("application/xml", `<?xml version="1.0"?><a/>`), true},
		{"SVG", typed("image/svg+xml", `<?xml version="1.0"?><svg/>`), false},
		{"PDF", typed("application/pdf", "%PDF-1.7"), true},
		{"CSV", typed("text/csv", "a,b"), true},
		{"partial HTML", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Range", "bytes 0-3/10")
			w.WriteHeader(206)
			w.Write([]byte("var "))
		}, true},
		{"image", typed("image/png", png), false},
		{"script", typed("text/javascript", "var x = 1;"), false},
		{"style sheet", typed("text/css", "body{}"), false},
		{"image with CORP same-origin", typed("image/png", png, "Cross-Origin-Resource-Policy", "same-origin"), true},
		{"image with CORP cross-origin", typed("image/png", png, "Cross-Origin-Resource-Policy", "cross-origin"), false},
	}
	for _, c := range cases {
		e.serve(c.h)
		_, _, err := e.fetch(NetRequest{URL: e.b.URL + "/r", Mode: "no-cors", Dest: netload.DestImage})
		if c.block != errors.Is(err, ErrBlocked) || err != nil && !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: block %v, got %v", c.name, c.block, err)
		}
	}
	// The document's own origin reads anything.
	if body, _, err := e.fetch(NetRequest{URL: e.a.URL + "/json", Mode: "no-cors"}); err != nil || !strings.Contains(string(body), "secret") {
		t.Fatalf("same-origin no-cors: %q %v", body, err)
	}
	// What a page cannot send without CORS is refused before the network.
	e.serve(typed("image/png", png))
	for _, r := range []NetRequest{
		{URL: e.b.URL + "/r", Mode: "no-cors", Method: "PUT"},
		{URL: e.b.URL + "/r", Mode: "no-cors", Method: "DELETE"},
		{URL: e.b.URL + "/r", Mode: "no-cors", Header: http.Header{"X-Requested-With": {"1"}}},
		{URL: e.b.URL + "/r", Mode: "no-cors", Header: http.Header{"Content-Type": {"application/json"}}, Method: "POST"},
	} {
		if _, _, err := e.fetch(r); !errors.Is(err, ErrDenied) {
			t.Errorf("%s %v: %v", r.Method, r.Header, err)
		}
	}
	if got := e.requests(); len(got) != 0 {
		t.Fatalf("refused requests reached the server: %q", got)
	}
	// A simple cross-origin POST carries the document's Origin.
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/form", Mode: "no-cors", Method: "POST", Header: http.Header{"Content-Type": {"text/plain"}}, Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if got := e.requests(); len(got) != 1 || got[0] != "POST /form origin="+strings.TrimSuffix(e.a.URL, "/") {
		t.Fatalf("no-cors POST: %q", got)
	}
	// A manual redirect of another origin is followed by the browser:
	// the tab gets the final response, not the Location, and only the
	// metadata its engine needs (no private headers, no redirect hops,
	// no status text).
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			w.Header().Set("Location", "/private-token/pixel")
			w.WriteHeader(302)
			w.Write([]byte("<html><body>secret page</body></html>"))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Account-Secret", "token")
		w.Header().Set("ETag", "user-123")
		w.WriteHeader(200)
		w.Write([]byte("\x89PNG\r\n\x1a\n"))
	})
	body, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/moved", Mode: "no-cors", Redirect: netload.RedirectManual})
	if err != nil || resp.Status != 200 || len(body) == 0 {
		t.Fatalf("manual redirect: %v %q %v", resp, body, err)
	}
	if resp.Header.Get("X-Account-Secret") != "" || resp.Header.Get("ETag") != "" || resp.Header.Get("Location") != "" || resp.StatusText != "" {
		t.Fatalf("opaque response metadata: %v %q", resp.Header, resp.StatusText)
	}
	if resp.Header.Get("Content-Type") != "image/png" || len(resp.URLList) != 1 || resp.URLList[0].String() != resp.URL.String() {
		t.Fatalf("opaque response: %v %v", resp.Header, resp.URLList)
	}
	// Followed by the browser to a cross-origin JSON: blocked, though
	// the first URL is the document's own origin.
	e.serve(typed("application/json", `{"secret": 1}`))
	if _, _, err := e.fetch(NetRequest{URL: e.a.URL + "/go?to=" + url.QueryEscape(e.b.URL+"/data"), Mode: "no-cors"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("same-origin URL redirected to cross-origin JSON: %v", err)
	}
	// Through another origin and back: the response is the document's
	// origin, but the chain was not (Fetch taints it).
	e.serve(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, e.a.URL+"/json", http.StatusFound) })
	if _, _, err := e.fetch(NetRequest{URL: e.a.URL + "/go?to=" + url.QueryEscape(e.b.URL+"/bounce"), Mode: "no-cors"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("A -> B -> A JSON: %v", err)
	}
}

func TestCOEPInParent(t *testing.T) {
	e := newPolicyEnv(t, http.Header{"Cross-Origin-Embedder-Policy": {"require-corp"}})
	// httptest serves http on 127.0.0.1, a potentially trustworthy
	// origin, so the policy applies.
	e.serve(typed("image/png", "\x89PNG\r\n\x1a\n"))
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/i", Mode: "no-cors", Dest: netload.DestImage}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("require-corp without CORP: %v", err)
	}
	e.serve(typed("image/png", "\x89PNG\r\n\x1a\n", "Cross-Origin-Resource-Policy", "cross-origin"))
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/i", Mode: "no-cors", Dest: netload.DestImage}); err != nil {
		t.Fatalf("require-corp with CORP cross-origin: %v", err)
	}
}

func TestUnsafeHeaderNames(t *testing.T) {
	got := unsafeHeaderNames(http.Header{
		"Accept": {"*/*"}, "Content-Type": {"application/json"}, "X-B": {"1"}, "X-A": {"1"}, "Range": {"bytes=0-"},
	})
	if strings.Join(got, ",") != "content-type,x-a,x-b" {
		t.Fatalf("%q", got)
	}
	if got := unsafeHeaderNames(http.Header{"Accept": {strings.Repeat("a", 120)}, "Accept-Language": {strings.Repeat("b", 120)},
		"Content-Language": {strings.Repeat("c", 120), strings.Repeat("c", 120), strings.Repeat("c", 120), strings.Repeat("c", 120), strings.Repeat("c", 120), strings.Repeat("c", 120), strings.Repeat("c", 120), strings.Repeat("c", 120)}}); strings.Join(got, ",") != "content-language" {
		t.Fatalf("combined Content-Language exceeds 128 bytes: %q", got)
	}
}

func FuzzBlockOpaque(f *testing.F) {
	for _, s := range []string{"", "{\"a\":1}", "<!doctype html>", ")]}'", "\xef\xbb\xbf<?xml", "{\"\\", "{ \"a\"\n:"} {
		f.Add("text/html", s)
		f.Add("application/json", s)
		f.Add("text/plain", s)
		f.Add("", s)
		f.Add("application/xml", s)
		f.Add("application/xhtml+xml", s)
		f.Add("application/json, application/json", s)
	}
	f.Add("text/plain", "%PDF-1.7")
	f.Add("", "PK\x03\x04secret")
	f.Add("", "\x1f\x8b\x08secret")
	f.Add("application/xml", "<!-- c --><root/>")
	f.Add("application/xhtml+xml", "<!DOCTYPE html><html/>")
	f.Fuzz(func(t *testing.T, ct, body string) {
		resp := &netload.Response{Status: 200, Header: http.Header{"Content-Type": {ct}}}
		for _, status := range []int{200, 206} {
			for _, nosniff := range []bool{false, true} {
				resp.Status, resp.NoSniff = status, nosniff
				blockOpaque(resp, []byte(body))
				needsSniff(resp)
			}
		}
	})
}

// A page that refuses framing never reaches the tab as a frame.
func TestFramePolicyInParent(t *testing.T) {
	e := newPolicyEnv(t, nil)
	aOrigin := strings.TrimSuffix(e.a.URL, "/")
	frame := func(path string) error {
		_, _, err := e.fetch(NetRequest{URL: e.b.URL + path, Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc})
		return err
	}
	cases := []struct {
		name  string
		h     []string
		block bool
	}{
		{"no policy", nil, false},
		{"XFO DENY", []string{"X-Frame-Options", "DENY"}, true},
		{"XFO SAMEORIGIN, cross-origin parent", []string{"X-Frame-Options", "SAMEORIGIN"}, true},
		{"frame-ancestors 'none'", []string{"Content-Security-Policy", "frame-ancestors 'none'"}, true},
		{"frame-ancestors 'self'", []string{"Content-Security-Policy", "frame-ancestors 'self'"}, true},
		{"frame-ancestors the parent", []string{"Content-Security-Policy", "frame-ancestors " + aOrigin}, false},
		{"frame-ancestors overrides XFO", []string{"Content-Security-Policy", "frame-ancestors *", "X-Frame-Options", "DENY"}, false},
	}
	for _, c := range cases {
		e.serve(typed("text/html", "<title>inbox</title>secret", c.h...))
		if err := frame("/f"); c.block != errors.Is(err, ErrBlocked) || err != nil && !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: block %v, got %v", c.name, c.block, err)
		}
	}
	// Same origin as its parent, SAMEORIGIN is fine.
	_, _, err := e.fetch(NetRequest{URL: e.a.URL + "/", Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc})
	if err != nil {
		t.Fatal(err)
	}
}

// From a security review: the blocking decision reads enough of a
// streamed body (the loader's prefix can be 3 bytes), HTML tags end at
// any HTML whitespace, and a redirect cannot carry a request a page may
// not send to the next origin.
func TestNoCORSReviewCases(t *testing.T) {
	e := newPolicyEnv(t, nil)
	release := make(chan struct{})
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<!d"))
		w.(http.Flusher).Flush()
		<-release
		w.Write([]byte("octype html><html><body>SECRET"))
	})
	go func() { time.Sleep(200 * time.Millisecond); close(release) }()
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/private", Mode: "no-cors", Dest: netload.DestImage}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("streamed HTML: %v", err)
	}
	// A short body that ends early is judged on what there is.
	e.serve(typed("text/html; charset=utf-8", "var a"))
	if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/s", Mode: "no-cors", Dest: netload.DestScript}); err != nil {
		t.Fatalf("short script served as HTML: %v", err)
	}
	for _, ws := range []string{"\n", "\t", "\r", "\f"} {
		e.serve(typed("text/html", "<html"+ws+"lang=en><body>SECRET</body>"))
		if _, _, err := e.fetch(NetRequest{URL: e.b.URL + "/private", Mode: "no-cors", Dest: netload.DestImage}); !errors.Is(err, ErrBlocked) {
			t.Errorf("HTML tag ended by %q: %v", ws, err)
		}
	}
	e.serve(typed("text/javascript", "ok"))
	_, _, err := e.fetch(NetRequest{URL: e.a.URL + "/go?to=" + url.QueryEscape(e.b.URL+"/private"), Mode: "no-cors", Header: http.Header{"X-Private": {"yes"}}})
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("unsafe header redirected cross-origin: %v", err)
	}
	if got := e.requests(); len(got) != 0 {
		t.Fatalf("the request reached the other origin: %q", got)
	}
}

// A frame navigation revokes the document the frame showed (and its
// frames), never another one.
func TestFrameNavigationRevokes(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(typed("text/html", "<title>f</title>"))
	frame := func(replaces DocID) DocID {
		_, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/f", Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc, Replaces: replaces})
		if err != nil {
			t.Fatal(err)
		}
		return DocID(resp.Client)
	}
	alive := func(id DocID) bool { _, ok := e.n.Docs.Get(id); return ok }
	f1 := frame(0)
	_, resp, err := e.fetch(NetRequest{Client: f1, URL: e.b.URL + "/g", Dest: netload.DestIframe, Mode: "navigate", FrameParent: f1})
	if err != nil {
		t.Fatal(err)
	}
	grandchild := DocID(resp.Client)
	f2 := frame(f1)
	if alive(f1) || alive(grandchild) || !alive(f2) {
		t.Fatalf("after the frame navigated: old %v, its frame %v, new %v", alive(f1), alive(grandchild), alive(f2))
	}
	// Naming a document that is not a child of the parent revokes nothing.
	frame(e.doc)
	if !alive(e.doc) || !alive(f2) {
		t.Fatal("a frame navigation revoked a document that was not its frame's")
	}
}

// From a security review: a top-level navigation started by a frame
// that is revoked while the response is on its way commits nothing.
func TestRevokedFrameTopNavigation(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(typed("text/html", "frame"))
	_, f, err := e.fetch(NetRequest{URL: e.b.URL + "/frame", Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc})
	if err != nil {
		t.Fatal(err)
	}
	old := DocID(f.Client)
	arrived, release := make(chan struct{}), make(chan struct{})
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/late-top" {
			close(arrived)
			<-release
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("new document"))
	})
	result := make(chan error, 1)
	go func() {
		_, s, err := e.n.Do(context.Background(), NetRequest{Client: old, URL: e.b.URL + "/late-top", Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
		if s != nil {
			s.Close()
		}
		result <- err
	}()
	<-arrived
	_, _, err = e.fetch(NetRequest{URL: e.b.URL + "/replacement", Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc, Replaces: old})
	close(release)
	navErr := <-result
	if err != nil {
		t.Fatal(err)
	}
	if navErr == nil {
		top, _ := e.n.Docs.Top()
		t.Fatalf("a revoked frame committed a top-level navigation: %s", top.URL)
	}
	if _, ok := e.n.Docs.Get(e.doc); !ok {
		t.Fatal("the top document was replaced")
	}
}

// A CORS response from another origin reaches the tab with the headers
// CORS exposes (and those its engine needs), not the others.
func TestCORSResponseView(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Expose-Headers", "X-Exposed")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Exposed", "yes")
		w.Header().Set("X-Private", "token")
		w.Write([]byte(`{}`))
	})
	_, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/api", Mode: "cors"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Exposed") != "yes" || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("X-Private") != "" {
		t.Fatalf("CORS response headers: %v", resp.Header)
	}
}

// Revocation while a frame's top navigation is in flight must win over
// that navigation's commit, just as a replacement frame does.
func TestFrameGoneRevokesPendingNavigation(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(typed("text/html", "frame"))
	_, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/frame", Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc})
	if err != nil {
		t.Fatal(err)
	}
	frame := DocID(resp.Client)
	arrived, release := make(chan struct{}), make(chan struct{})
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("late"))
	})
	result := make(chan error, 1)
	go func() {
		_, body, err := e.n.Do(context.Background(), NetRequest{Client: frame, URL: e.b.URL + "/late", Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
		if body != nil {
			body.Close()
		}
		result <- err
	}()
	<-arrived
	e.n.RevokeFrame(frame)
	close(release)
	if err := <-result; !errors.Is(err, ErrDenied) {
		t.Fatalf("late navigation: %v", err)
	}
	if e.n.Docs.Len() != 1 {
		t.Fatal("revoked frame committed a document")
	}
}

// A navigation response that commits no document (an attachment, a 204,
// a redirect) gives the tab no document of that origin to act as, and no
// attachment bytes.
func TestNonCommittingFrameResponse(t *testing.T) {
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"attachment": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Disposition", `attachment; filename="a.txt"`)
			w.Write([]byte("secret"))
		},
		"204": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) },
		"205": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(205) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newPolicyEnv(t, nil)
			e.serve(h)
			for _, dest := range []netload.Destination{netload.DestIframe, netload.DestDocument} {
				r := NetRequest{URL: e.b.URL + "/x", Dest: dest, Mode: "navigate"}
				if dest == netload.DestIframe {
					r.FrameParent = e.doc
				}
				body, resp, err := e.fetch(r)
				if err != nil {
					t.Fatal(err)
				}
				if resp.Client != 0 || len(body) != 0 || e.n.Docs.Len() != 1 {
					t.Fatalf("%v: client %d, body %q, %d docs", dest, resp.Client, body, e.n.Docs.Len())
				}
				if top, _ := e.n.Docs.Top(); top.Origin != origin.FromURL(mustURL(e.a.URL)).String() {
					t.Fatalf("top document now %s", top.URL)
				}
			}
		})
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

// A navigation is GET or a form's POST: no other method, no header of the
// page's, no manual redirects (each would need a CORS preflight).
func TestNavigationRequestShape(t *testing.T) {
	e := newPolicyEnv(t, nil)
	var got []string
	var mu sync.Mutex
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" ct="+r.Header.Get("Content-Type")+" x="+r.Header.Get("X-Requested-With")+" origin="+r.Header.Get("Origin"))
		mu.Unlock()
		w.Write([]byte("<p>ok"))
	})
	nav := func(method, ct string, body string, redirect netload.RedirectMode) error {
		h := http.Header{"X-Requested-With": {"XMLHttpRequest"}}
		if ct != "" {
			h.Set("Content-Type", ct)
		}
		_, _, err := e.fetch(NetRequest{URL: e.b.URL + "/x", Method: method, Header: h, Body: []byte(body), Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc, Redirect: redirect})
		return err
	}
	for _, c := range []struct {
		method, ct string
	}{{"DELETE", ""}, {"PUT", "text/plain"}, {"POST", "application/json"}} {
		if err := nav(c.method, c.ct, "{}", netload.RedirectFollow); !errors.Is(err, ErrDenied) {
			t.Fatalf("%s %s navigation: %v", c.method, c.ct, err)
		}
	}
	if err := nav("POST", "application/x-www-form-urlencoded", "a=1", netload.RedirectFollow); err != nil {
		t.Fatal(err)
	}
	q, err := e.n.Build(NetRequest{URL: e.b.URL + "/x", Dest: netload.DestIframe, Mode: "navigate", Credentials: "include", FrameParent: e.doc, Client: e.doc, Redirect: netload.RedirectManual})
	if err != nil || q.Redirect != netload.RedirectFollow {
		t.Fatalf("manual-redirect navigation: %v %v", q.Redirect, err)
	}
	a := origin.FromURL(mustURL(e.a.URL)).String()
	if len(got) != 1 || got[0] != "POST ct=application/x-www-form-urlencoded x= origin="+a {
		t.Fatalf("requests sent: %q", got)
	}
}

// A CSP sandbox among comma-separated policies still sandboxes.
func TestCSPSandboxPolicies(t *testing.T) {
	for _, v := range [][]string{
		{"sandbox"}, {"default-src 'none', sandbox"}, {"sandbox, frame-ancestors *"},
		{"script-src 'self'", "sandbox allow-scripts"},
	} {
		if !cspSandboxPolicy(http.Header{"Content-Security-Policy": v}).blocks("allow-same-origin") {
			t.Errorf("%q: not sandboxed", v)
		}
	}
	for _, v := range [][]string{
		{"sandbox allow-same-origin"}, {"default-src 'none'"}, {"script-src sandbox"},
		{"sandbox allow-same-origin; sandbox"},
	} {
		if cspSandboxPolicy(http.Header{"Content-Security-Policy": v}).blocks("allow-same-origin") {
			t.Errorf("%q: sandboxed", v)
		}
	}
}

// A frame navigation's redirect without CORP, under the parent's
// require-corp, stops the chain (not only the final response counts).
// From Sol's review.
func TestFrameRedirectCORP(t *testing.T) {
	e := newPolicyEnv(t, http.Header{"Cross-Origin-Embedder-Policy": {"require-corp"}})
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, e.b.URL+"/final", 302)
			return
		}
		typed("text/html", "<html>frame", "Cross-Origin-Resource-Policy", "cross-origin")(w, r)
	})
	body, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/hop", Mode: "navigate", Dest: netload.DestIframe, FrameParent: e.doc})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("hop without CORP followed: requests=%v body=%q response=%+v err=%v", e.requests(), body, resp, err)
	}
}

// A token the browser issues supersedes a top-level fetch already
// running: the older response cannot commit and void the newer token.
// From Sol's review.
func TestIssuedTokenSupersedesInflight(t *testing.T) {
	e := newPolicyEnv(t, nil)
	started, release := make(chan struct{}), make(chan struct{})
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		typed("text/html", "<html>old")(w, r)
	})
	old, _ := url.Parse(e.b.URL + "/old")
	tok := e.n.IssueNavToken(old)
	done := make(chan error, 1)
	go func() {
		_, s, err := e.n.Do(context.Background(), NetRequest{URL: old.String(), Mode: "navigate", Dest: netload.DestDocument, Credentials: "include", NavToken: tok})
		if s != nil {
			s.Close()
		}
		done <- err
	}()
	<-started
	newer, _ := url.Parse(e.a.URL + "/new")
	next := e.n.IssueNavToken(newer)
	close(release)
	oldErr := <-done
	_, newErr := e.n.Build(NetRequest{URL: newer.String(), Mode: "navigate", Dest: netload.DestDocument, Credentials: "include", NavToken: next})
	if !errors.Is(oldErr, ErrSuperseded) || newErr != nil {
		t.Fatalf("old response err=%v; newer issued token err=%v", oldErr, newErr)
	}
}

// A browser navigation whose token was checked just before a newer one
// was issued still loses: the token carries its generation. From Sol's
// and agy's reviews.
func TestTokenCheckedBeforeSupersession(t *testing.T) {
	e := newPolicyEnv(t, nil)
	old, _ := url.Parse(e.a.URL + "/old")
	newer, _ := url.Parse(e.a.URL + "/new")
	r := NetRequest{URL: old.String(), Mode: "navigate", Dest: netload.DestDocument, Credentials: "include", NavToken: e.n.IssueNavToken(old)}
	q, g, err := e.n.build(r)
	if err != nil {
		t.Fatal(err)
	}
	next := e.n.IssueNavToken(newer)
	_, s, err := e.n.do(context.Background(), r, q, g)
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, ErrSuperseded) {
		t.Fatalf("older navigation: %v", err)
	}
	if _, err := e.n.Build(NetRequest{URL: newer.String(), Mode: "navigate", Dest: netload.DestDocument, Credentials: "include", NavToken: next}); err != nil {
		t.Fatalf("newer token: %v", err)
	}
}

// A navigation the engine would download (attachment however written,
// a type it does not show) creates no document record.
func TestNavigationDownloadNotCommitted(t *testing.T) {
	for _, h := range []http.Header{
		{"Content-Disposition": {"attachment; filename=bank statement.csv"}, "Content-Type": {"text/html"}},
		{"Content-Type": {"application/zip"}},
		{"Content-Type": {"text/calendar"}},
		{"Content-Type": {"application/octet-stream"}},
	} {
		e := newPolicyEnv(t, nil)
		e.serve(func(w http.ResponseWriter, r *http.Request) {
			for k, v := range h {
				w.Header()[k] = v
			}
			w.Write([]byte("data"))
		})
		body, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/statement", Client: e.doc, Dest: netload.DestDocument, Mode: "navigate"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Client != 0 || len(body) != 0 || e.n.Docs.Len() != 1 {
			t.Fatalf("%v: committed (client %d, body %q)", h, resp.Client, body)
		}
	}
}

// A top-level CSV is previewed (a document), a frame's downloaded; a
// top-level book is recorded opaque, as the engine shows it. From Sol's
// and Grok's reviews.
func TestNavigationTablesAndBooks(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".csv") {
			w.Header().Set("Content-Type", "text/csv")
		} else {
			w.Header().Set("Content-Type", "application/epub+zip")
		}
		w.Write([]byte("a,b\n1,2\n"))
	})
	_, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/frame.csv", Dest: netload.DestIframe, Mode: "navigate", FrameParent: e.doc})
	if err != nil || resp.Client != 0 {
		t.Fatalf("frame CSV committed: %v %v", resp, err)
	}
	body, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/t.csv", Client: e.doc, Dest: netload.DestDocument, Mode: "navigate"})
	if err != nil || resp.Client == 0 || len(body) == 0 {
		t.Fatalf("top-level CSV: %v %q %v", resp, body, err)
	}
	_, resp, err = e.fetch(NetRequest{URL: e.b.URL + "/b.epub", Client: DocID(resp.Client), Dest: netload.DestDocument, Mode: "navigate"})
	if err != nil || resp.Client == 0 {
		t.Fatalf("book: %v %v", resp, err)
	}
	if d, _ := e.n.Docs.Get(DocID(resp.Client)); d.Origin != "" {
		t.Fatalf("book recorded with origin %q", d.Origin)
	}
}

// A browser navigation to data: or about:blank ends the previous
// document's authority and older tokens; its record is opaque. From
// Grok's review.
func TestCommitLocal(t *testing.T) {
	e := newPolicyEnv(t, nil)
	old, _ := url.Parse(e.a.URL + "/slow")
	tok := e.n.IssueNavToken(old)
	id, err := e.n.CommitLocal()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.n.Docs.Get(e.doc); ok {
		t.Fatal("previous document still valid")
	}
	if d, ok := e.n.Docs.Get(id); !ok || d.Origin != "" {
		t.Fatalf("local record %+v", d)
	}
	if _, err := e.n.Build(NetRequest{URL: old.String(), NavToken: tok, Mode: "navigate", Dest: netload.DestDocument, Credentials: "include"}); err == nil {
		t.Fatal("older token survived a local navigation")
	}
	q, err := e.n.Build(NetRequest{URL: e.b.URL + "/img", Client: id, Mode: "no-cors", Dest: netload.DestImage, Credentials: "include"})
	if err != nil || q.Initiator == nil || !origin.FromURL(q.Initiator).IsOpaque() {
		t.Fatalf("subresource of a local document: %v %v", q.Initiator, err)
	}
}

// A source view stays opaque when reloaded, and shows an attachment's
// source instead of dropping it. From Sol's review.
func TestViewSourceReloadAndAttachment(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Disposition", "attachment; filename=t.txt")
		w.Write([]byte("source text"))
	})
	u, _ := url.Parse(e.b.URL + "/t.txt")
	resp, s, err := e.n.Do(context.Background(), NetRequest{URL: u.String(), NavToken: e.n.IssueViewSourceToken(u), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
	var body []byte
	if err == nil {
		body = append(body, resp.Body...)
		if s != nil {
			rest, _ := s.ReadAll()
			s.Close()
			body = append(body, rest...)
		}
	}
	if err != nil || resp.Client == 0 || string(body) != "source text" {
		t.Fatalf("source view of an attachment: %v %q %v", resp, body, err)
	}
	e.n.GrantHistory(0) // the reload button
	_, resp, err = e.fetch(NetRequest{URL: u.String(), Client: DocID(resp.Client), Dest: netload.DestDocument, Mode: "navigate"})
	if err != nil || resp.Client == 0 {
		t.Fatalf("reload: %v %v", resp, err)
	}
	if d, _ := e.n.Docs.Get(DocID(resp.Client)); d.Origin != "" {
		t.Fatalf("reloaded source view recorded with origin %q", d.Origin)
	}
}

// Frames of a local page keep their own origin (and credentials); the
// user's history grant ends with the local navigation. From vibe's
// review.
func TestCommitLocalFramesAndGrant(t *testing.T) {
	e := newPolicyEnv(t, nil)
	e.serve(typed("text/html", "frame"))
	e.n.Loader.AllowPrivateNetwork = true // an opaque page may not reach the loopback test server otherwise
	e.n.GrantHistory(-1)
	id, err := e.n.CommitLocal()
	if err != nil {
		t.Fatal(err)
	}
	q, err := e.n.Build(NetRequest{URL: e.a.URL + "/", Client: id, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
	if err != nil || q.Initiator == nil {
		t.Fatalf("history grant survived a local navigation: %v %v", q.Initiator, err)
	}
	_, resp, err := e.fetch(NetRequest{URL: e.b.URL + "/f", Client: id, FrameParent: id, Dest: netload.DestIframe, Mode: "navigate"})
	if err != nil || resp.Client == 0 {
		t.Fatalf("frame: %v %v", resp, err)
	}
	if d, _ := e.n.Docs.Get(DocID(resp.Client)); d.Origin == "" {
		t.Fatal("a local page's frame was recorded opaque")
	}
}
