package broker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/netload"
)

func TestAuthority(t *testing.T) {
	d := NewDocs()
	u, _ := url.Parse("https://192.0.2.1/a")
	id, _ := d.add(Doc{URL: u, Origin: "https://192.0.2.1"})
	n := NewNet(d, nil)
	base := NetRequest{Client: id, URL: u.String(), Mode: "cors", Credentials: "include"}
	for _, tc := range []struct {
		name string
		edit func(*NetRequest)
	}{
		{"unknown", func(r *NetRequest) { r.Client = 999999 }},
		{"file", func(r *NetRequest) { r.URL = "file:///private" }},
		{"credentials URL", func(r *NetRequest) { r.URL = "https://u:p@192.0.2.1/" }},
		{"document from an unknown document", func(r *NetRequest) { r.Dest = netload.DestDocument; r.Mode = "navigate"; r.Client = 999999 }},
		{"document with a frame parent", func(r *NetRequest) { r.Dest = netload.DestDocument; r.Mode = "navigate"; r.FrameParent = id }},
		{"document with a token and a client", func(r *NetRequest) { r.Dest = netload.DestDocument; r.Mode = "navigate"; r.NavToken = 1 }},
		{"document not navigate", func(r *NetRequest) { r.Dest = netload.DestDocument }},
		{"foreign parent", func(r *NetRequest) { r.Dest = netload.DestIframe; r.Mode = "navigate"; r.FrameParent = id + 1 }},
		{"mode", func(r *NetRequest) { r.Mode = "bad" }},
		{"credentials", func(r *NetRequest) { r.Credentials = "bad" }},
		{"method", func(r *NetRequest) { r.Method = "CONNECT" }},
		{"headers", func(r *NetRequest) { r.Header = http.Header{"X-Test": {"a\r\nb"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			tc.edit(&r)
			if _, err := n.Build(r); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	base.Header = http.Header{"cOoKiE": {"secret"}, "Host": {"bad"}, "Origin": {"bad"}, "Sec-Fetch-Site": {"same-origin"}, "Proxy-Test": {"bad"}, "X-Test": {"ok"}}
	q, err := n.Build(base)
	if err != nil || len(q.Header) != 1 || q.Header.Get("X-Test") != "ok" || q.Initiator.String() != u.String() || q.TopLevel.String() != u.String() {
		t.Fatalf("bad derivation: %+v %v", q, err)
	}
	other := NewNet(NewDocs(), nil)
	if _, err = other.Build(base); err == nil {
		t.Fatal("foreign tab")
	}
	// A navigation the page starts: its own authority, never the
	// browser's (an initiator, so no browser-class fetch).
	nav := NetRequest{Client: id, URL: "https://192.0.2.9/next", Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"}
	q, err = n.Build(nav)
	if err != nil || q.Initiator == nil || q.Initiator.String() != u.String() || q.Referrer.String() != u.String() || q.TopLevel != nil {
		t.Fatalf("page navigation authority: %+v %v", q, err)
	}
	tok := n.IssueNavToken(u)
	r := NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: tok}
	if _, err = n.Build(r); err != nil {
		t.Fatal(err)
	}
	if _, err = n.Build(r); err == nil {
		t.Fatal("token reused")
	}
	d.Remove(id)
	if _, err = n.Build(base); err == nil {
		t.Fatal("removed document")
	}
}
func TestDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	n := NewNet(NewDocs(), &netload.Loader{})
	resp, s, err := n.Do(context.Background(), NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: n.IssueNavToken(u)})
	if s != nil {
		defer s.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	d, ok := n.Docs.Get(DocID(resp.Client))
	if !ok || !d.Sandbox || d.Origin != "" || d.Top != d.ID {
		t.Fatalf("bad document: %+v", d)
	}
	q, err := n.Build(NetRequest{Client: d.ID, URL: u.String(), Mode: "cors", Credentials: "include"})
	if err != nil || q.Credentials != netload.CredentialsOmit || !q.CrossSiteAncestor || !q.NoReferrer {
		t.Fatalf("opaque authority %+v %v", q, err)
	}
}
func FuzzBuild(f *testing.F) {
	f.Add("https://192.0.2.1/", "GET", "cors", "include")
	f.Fuzz(func(t *testing.T, u, m, mode, cred string) {
		n := NewNet(NewDocs(), nil)
		n.Build(NetRequest{URL: u, Method: m, Mode: mode, Credentials: cred})
	})
}

func TestDocsBoundsAndCopies(t *testing.T) {
	d := NewDocs()
	u, _ := url.Parse("https://192.0.2.1/")
	id, err := d.add(Doc{URL: u, Origin: "https://192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	u.Host = "192.0.2.2"
	v, _ := d.Get(id)
	if v.URL.Host != "192.0.2.1" {
		t.Fatal("retained mutable URL")
	}
	v.URL.Host = "192.0.2.2"
	child, _ := d.add(Doc{URL: u, Parent: id})
	d.Remove(id)
	if _, ok := d.Get(child); ok {
		t.Fatal("descendant retained")
	}
	for i := 0; i < MaxDocs; i++ {
		if _, err = d.add(Doc{URL: u}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = d.add(Doc{URL: u}); err == nil {
		t.Fatal("unbounded table")
	}
}

// Navigation tokens are not predictable from one another, and a guess
// burns the token it hits.
func TestNavTokensRandom(t *testing.T) {
	n := NewNet(NewDocs(), nil)
	u, _ := url.Parse("https://192.0.2.1/")
	a, b := n.IssueNavToken(u), n.IssueNavToken(u)
	if a == 0 || b == 0 || b == a+1 || a == b+1 {
		t.Fatalf("tokens %d, %d look sequential", a, b)
	}
}

// A redirect to a huge URL is not recorded as a document: the parent's
// table must stay small.
func TestDocURLBounded(t *testing.T) {
	long := "/" + strings.Repeat("a", maxDocURL)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, long, http.StatusFound)
			return
		}
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL + "/")
	n := NewNet(NewDocs(), &netload.Loader{})
	resp, s, err := n.Do(context.Background(), NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: n.IssueNavToken(u)})
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("document with a %d-byte URL: %v %v", len(long), resp, err)
	}
}

// A new top-level document revokes every earlier document and frame, and
// a navigation superseded by a newer one commits nothing.
func TestNavigationRevokes(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-release
		}
		w.Write([]byte("doc"))
	}))
	defer srv.Close()
	n := NewNet(NewDocs(), &netload.Loader{})
	nav := func(path string) (DocID, error) {
		u, _ := url.Parse(srv.URL + path)
		resp, s, err := n.Do(context.Background(), NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: n.IssueNavToken(u)})
		if s != nil {
			s.Close()
		}
		if err != nil {
			return 0, err
		}
		return DocID(resp.Client), nil
	}
	a, err := nav("/a")
	if err != nil {
		t.Fatal(err)
	}
	frameURL := srv.URL + "/frame"
	resp, s, err := n.Do(context.Background(), NetRequest{Client: a, FrameParent: a, URL: frameURL, Dest: netload.DestIframe, Mode: "navigate", Credentials: "include"})
	if s != nil {
		s.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	frame := DocID(resp.Client)
	b, err := nav("/b")
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []DocID{a, frame} {
		if _, err := n.Build(NetRequest{Client: old, URL: srv.URL + "/x", Mode: "no-cors", Credentials: "include"}); err == nil {
			t.Fatalf("document %d kept its authority after a new top-level document", old)
		}
	}
	if _, err := n.Build(NetRequest{Client: b, URL: srv.URL + "/x", Mode: "no-cors", Credentials: "include"}); err != nil {
		t.Fatal("the current document lost its authority:", err)
	}
	// A slow navigation overtaken by a fast one commits nothing.
	done := make(chan error, 1)
	go func() { _, err := nav("/slow"); done <- err }()
	for range 100 { // let /slow reach the server first
		time.Sleep(10 * time.Millisecond)
		n.mu.Lock()
		g := n.navGen
		n.mu.Unlock()
		if g >= 3 {
			break
		}
	}
	c, err := nav("/c")
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrSuperseded) {
		t.Fatalf("superseded navigation: %v", err)
	}
	if _, err := n.Build(NetRequest{Client: c, URL: srv.URL + "/x", Mode: "no-cors", Credentials: "include"}); err != nil {
		t.Fatal("the newest document lost its authority to a late one:", err)
	}
}

// A page navigation built before a newer document committed (so its
// document is revoked) gets nothing when it then runs: the interleaving
// a compromised tab could aim for, forced here between Build and do.
func TestRevokedPageNavigationAfterBuild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("doc")) }))
	defer srv.Close()
	n := NewNet(NewDocs(), &netload.Loader{})
	browserNav := func(path string) DocID {
		u, _ := url.Parse(srv.URL + path)
		resp, s, err := n.Do(context.Background(), NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: n.IssueNavToken(u)})
		if s != nil {
			s.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		return DocID(resp.Client)
	}
	a := browserNav("/a")
	r := NetRequest{Client: a, URL: srv.URL + "/from-a", Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"}
	q, err := n.Build(r)
	if err != nil {
		t.Fatal(err)
	}
	b := browserNav("/b") // revokes a
	if _, s, err := n.do(context.Background(), r, q, navGrant{}); err == nil {
		if s != nil {
			s.Close()
		}
		t.Fatal("a revoked document's navigation was fetched")
	}
	if _, err := n.Build(NetRequest{Client: b, URL: srv.URL + "/x", Mode: "no-cors", Credentials: "include"}); err != nil {
		t.Fatal("the newer document lost its authority:", err)
	}
}

// A navigation token from another tab's document carries that document
// as initiator and referrer; from an opaque one, an opaque initiator
// and no referrer.
func TestNavTokenFrom(t *testing.T) {
	n := NewNet(nil, netload.NewLoader())
	u, _ := url.Parse("https://b.example/page")
	from, _ := url.Parse("https://a.example/opener")
	tok := n.IssueNavTokenFrom(u, Doc{URL: from, Origin: "https://a.example"}, "no-referrer")
	q, err := n.Build(NetRequest{URL: u.String(), NavToken: tok, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
	if err != nil || q.Initiator == nil || q.Initiator.String() != from.String() || q.Referrer.String() != from.String() || q.ReferrerPolicy != "no-referrer" {
		t.Fatalf("%+v %v", q, err)
	}
	tok = n.IssueNavTokenFrom(u, Doc{URL: from}, "")
	q, err = n.Build(NetRequest{URL: u.String(), NavToken: tok, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
	if err != nil || q.Initiator == nil || q.Initiator.String() != "about:blank" || !q.NoReferrer || q.Referrer != nil {
		t.Fatalf("opaque opener: %+v %v", q, err)
	}
	if n.IssueNavTokenFrom(u, Doc{}, "") != 0 {
		t.Fatal("token without an opener URL")
	}
	// The browser's own token: no initiator.
	tok = n.IssueNavToken(u)
	q, err = n.Build(NetRequest{URL: u.String(), NavToken: tok, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
	if err != nil || q.Initiator != nil {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestRevokeFrame(t *testing.T) {
	d := NewDocs()
	u, _ := url.Parse("https://example.test/")
	top, _ := d.add(Doc{URL: u})
	frame, _ := d.add(Doc{URL: u, Parent: top})
	nested, _ := d.add(Doc{URL: u, Parent: frame})
	sibling, _ := d.add(Doc{URL: u, Parent: top})
	n := NewNet(d, nil)
	for _, id := range []DocID{0, top, ^DocID(0)} {
		n.RevokeFrame(id)
	}
	if d.Len() != 4 {
		t.Fatal("unknown or top-level ID revoked documents")
	}
	n.RevokeFrame(frame)
	n.RevokeFrame(frame)
	for _, id := range []DocID{frame, nested} {
		if _, ok := d.Get(id); ok {
			t.Fatalf("revoked %d still recorded", id)
		}
		if _, err := n.Build(NetRequest{Client: id, URL: u.String(), Mode: "cors", Credentials: "omit"}); !errors.Is(err, ErrDenied) {
			t.Fatalf("revoked request: %v", err)
		}
	}
	for _, id := range []DocID{top, sibling} {
		if _, ok := d.Get(id); !ok {
			t.Fatalf("live %d removed", id)
		}
	}
}

// Only the newest browser navigation's token works: one the tab kept
// from an earlier navigation is void.
func TestNavTokenSuperseded(t *testing.T) {
	n := NewNet(nil, netload.NewLoader())
	bank, _ := url.Parse("https://bank.example/")
	other, _ := url.Parse("https://other.example/")
	old := n.IssueNavToken(bank)
	tok := n.IssueNavToken(other)
	if _, err := n.Build(NetRequest{URL: bank.String(), NavToken: old, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("superseded token: %v", err)
	}
	if _, err := n.Build(NetRequest{URL: other.String(), NavToken: tok, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"}); err != nil {
		t.Fatal(err)
	}
}

// After the user's back (GrantHistory), one top-level GET of the entry
// the step lands on goes as the browser's navigation — that entry
// alone: not a page the tab was on but did not step to, not one it
// never visited. Without the grant the current document is the
// initiator.
func TestHistoryStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("page"))
	}))
	defer srv.Close()
	n := NewNet(NewDocs(), netload.NewLoader())
	nav := func(raw string) DocID {
		u, _ := url.Parse(raw)
		resp, s, err := n.Do(context.Background(), NetRequest{URL: raw, NavToken: n.IssueNavToken(u), Mode: "navigate", Credentials: "include", Dest: netload.DestDocument})
		if err != nil {
			t.Fatal(err)
		}
		if s != nil {
			s.Close()
		}
		return DocID(resp.Client)
	}
	nav(srv.URL + "/a")
	nav(srv.URL + "/b")
	cur := nav(srv.URL + "/c")
	build := func(raw string) netload.Request {
		q, err := n.Build(NetRequest{URL: raw, Client: cur, Mode: "navigate", Credentials: "include", Dest: netload.DestDocument})
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	if q := build(srv.URL + "/a"); q.Initiator == nil {
		t.Fatal("a page's navigation went as the browser's")
	}
	n.GrantHistory(-1) // the user's back: one step, to /b
	if q := build(srv.URL + "/never"); q.Initiator == nil {
		t.Fatal("history grant used for a page never visited")
	}
	if q := build(srv.URL + "/a"); q.Initiator == nil {
		t.Fatal("history grant used for a page visited but not the entry stepped to")
	}
	if q := build(srv.URL + "/b#top"); q.Initiator != nil || q.Referrer != nil {
		t.Fatalf("history step: initiator %v", q.Initiator)
	}
	if q := build(srv.URL + "/b"); q.Initiator == nil {
		t.Fatal("one grant, two history steps")
	}
}

// A session the browser restored: the entries it steps back and forward
// in are the ones it restored, and only the one the step lands on.
func TestHistoryStepRestored(t *testing.T) {
	n := NewNet(NewDocs(), netload.NewLoader())
	a, _ := url.Parse("https://a.example/1")
	b, _ := url.Parse("https://b.example/2")
	c, _ := url.Parse("https://c.example/3")
	n.Restored([]*url.URL{a, b, c}, 1) // showing b
	id, err := n.Docs.add(Doc{URL: copyURL(b)})
	if err != nil {
		t.Fatal(err)
	}
	step := func(u *url.URL, offset int64) bool {
		n.GrantHistory(offset)
		q, err := n.Build(NetRequest{Client: id, URL: u.String(), Mode: "navigate", Credentials: "include", Dest: netload.DestDocument})
		if err != nil {
			t.Fatal(err)
		}
		return q.Initiator == nil
	}
	if !step(a, -1) {
		t.Error("back to the restored entry before the current one refused")
	}
	if !step(b, 1) {
		t.Error("forward to the restored entry after the back refused")
	}
	if step(a, -2) {
		t.Error("a jump past the restored entry granted")
	}
	d, _ := url.Parse("https://d.example/4")
	if step(d, -1) {
		t.Error("the step's grant used for a page the tab was never on")
	}
}

func TestCSPSandboxDownloadAndModalFlags(t *testing.T) {
	for _, tc := range []struct {
		policy          string
		download, modal bool
	}{
		{"", false, false}, {"sandbox allow-same-origin allow-scripts", true, true}, {"sandbox allow-downloads", false, true}, {"sandbox allow-modals", true, false}, {"sandbox allow-downloads allow-modals", false, false}, {"sandbox allow-downloads; sandbox", false, true}, {"sandbox allow-downloads, sandbox", true, true},
	} {
		h := http.Header{"Content-Security-Policy": {tc.policy}}
		if got := cspSandboxPolicy(h).blocks("allow-downloads"); got != tc.download {
			t.Errorf("%q downloads %v", tc.policy, got)
		}
		if got := cspSandboxPolicy(h).blocks("allow-modals"); got != tc.modal {
			t.Errorf("%q modals %v", tc.policy, got)
		}
	}
}

func TestPopupSandboxInheritance(t *testing.T) {
	docs := NewDocs()
	top := Doc{Origin: "https://example.test"}
	top.applySandbox(cspSandboxPolicy(http.Header{
		"Content-Security-Policy": {"sandbox allow-popups allow-same-origin allow-scripts"},
	}))
	id, err := docs.add(top)
	if err != nil {
		t.Fatal(err)
	}
	frameID, err := docs.add(Doc{Parent: id, Origin: "https://frame.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	frame, _ := docs.Get(frameID)
	if frame.Origin == "" || !frame.DownloadsBlocked || !frame.ModalsBlocked {
		t.Fatalf("frame lost the parent's sandbox policy: %+v", frame)
	}
	allow, ok := frame.PopupAllow(true, "allow-scripts allow-same-origin")
	if !ok || allow != "allow-scripts allow-same-origin" {
		t.Fatalf("inherited popup allowances = %q, allowed = %v", allow, ok)
	}
	// The parent's sandbox has no escape token: a popup that claims to be
	// unsandboxed is refused.
	if _, ok := frame.PopupAllow(false, ""); ok {
		t.Fatal("a popup escaped a sandbox without allow-popups-to-escape-sandbox")
	}
}

// TestPopupSandboxEscape: with allow-popups-to-escape-sandbox in the
// opener's sandbox, a popup may run unsandboxed, as in one process.
func TestPopupSandboxEscape(t *testing.T) {
	sandboxed := func(tokens string) Doc {
		d := Doc{Origin: "https://example.test"}
		d.applySandbox(cspSandboxPolicy(http.Header{"Content-Security-Policy": {"sandbox " + tokens}}))
		return d
	}
	d := sandboxed("allow-scripts allow-popups allow-popups-to-escape-sandbox")
	if _, ok := d.PopupAllow(false, ""); !ok {
		t.Fatal("a popup could not escape a sandbox with allow-popups-to-escape-sandbox")
	}
	if allow, ok := d.PopupAllow(true, "allow-scripts allow-modals"); !ok || allow != "allow-scripts" {
		t.Fatalf("sandboxed popup: %q %v", allow, ok)
	}
	// the escape token alone does not allow popups
	if _, ok := sandboxed("allow-popups-to-escape-sandbox").PopupAllow(false, ""); ok {
		t.Fatal("a popup was allowed without allow-popups")
	}
}
