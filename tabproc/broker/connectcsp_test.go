package broker

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"browser/netload"
)

// connectFetch is the broker's fetch decision (Build), without the
// network: connect-src is decided before any request is sent.
func connectFetch(e *policyEnv, client DocID, target string) error {
	_, err := e.n.Build(NetRequest{Client: client, URL: target, Dest: netload.DestEmpty, Mode: "cors", Credentials: "include"})
	return err
}

// TestConnectSrcInParent: the broker keeps the committed document's
// header connect-src (as it keeps its sandbox) and refuses the tab's
// fetches that violate it — a check a compromised tab cannot skip, as
// it can the engine's. Report-only policies and documents that do not
// carry header policies (an image, not markup) are left alone.
func TestConnectSrcInParent(t *testing.T) {
	e := newPolicyEnv(t, http.Header{"Content-Security-Policy": {"connect-src 'self'"}})
	a, _ := url.Parse(e.a.URL)
	b, _ := url.Parse(e.b.URL + "/json")
	if err := connectFetch(e, e.doc, a.String()+"/json"); err != nil {
		t.Errorf("fetch to the document's own origin: %v", err)
	}
	if err := connectFetch(e, e.doc, b.String()); !errors.Is(err, ErrDenied) {
		t.Errorf("fetch to another origin under connect-src 'self': %v", err)
	}
	// end to end: the request is refused before it is sent
	if _, _, err := e.fetch(NetRequest{Dest: netload.DestEmpty, Mode: "cors", URL: b.String()}); !errors.Is(err, ErrDenied) {
		t.Errorf("do: fetch to another origin under connect-src 'self': %v", err)
	}

	e = newPolicyEnv(t, http.Header{"Content-Security-Policy-Report-Only": {"connect-src 'self'"}})
	if err := connectFetch(e, e.doc, b.String()); err != nil {
		t.Errorf("report-only policy blocks: %v", err)
	}

	e = newPolicyEnv(t, http.Header{"Content-Security-Policy": {"default-src 'self'"}})
	if err := connectFetch(e, e.doc, b.String()); !errors.Is(err, ErrDenied) {
		t.Errorf("fetch to another origin under default-src 'self': %v", err)
	}

	// an image document is not markup: it carries no header policy
	e = newPolicyEnv(t, http.Header{"Content-Type": {"image/png"}, "Content-Security-Policy": {"connect-src 'self'"}})
	if err := connectFetch(e, e.doc, b.String()); err != nil {
		t.Errorf("image document carries connect-src: %v", err)
	}

	e = newPolicyEnv(t, nil)
	if err := connectFetch(e, e.doc, b.String()); err != nil {
		t.Errorf("document without CSP: %v", err)
	}
}

// TestConnectSrcRedirectHop: connect-src holds for every redirect hop
// (CSP3 §4.1.3); the parent follows the tab's redirects, so the parent
// enforces them.
func TestConnectSrcRedirectHop(t *testing.T) {
	e := newPolicyEnv(t, http.Header{"Content-Security-Policy": {"connect-src 'self'"}})
	a, _ := url.Parse(e.a.URL)
	b, _ := url.Parse(e.b.URL + "/json")
	q, err := e.n.Build(NetRequest{Client: e.doc, URL: a.String() + "/go", Dest: netload.DestEmpty, Mode: "cors", Credentials: "include"})
	if err != nil {
		t.Fatal(err)
	}
	if q.CheckRedirect == nil {
		t.Fatal("no connect-src redirect check")
	}
	if err := q.CheckRedirect(&netload.RedirectHop{From: a, URL: b, Method: "GET", Index: 1}); !errors.Is(err, ErrDenied) {
		t.Errorf("redirect hop to another origin: %v", err)
	}
	same, _ := url.Parse(a.String() + "/json")
	if err := q.CheckRedirect(&netload.RedirectHop{From: a, URL: same, Method: "GET", Index: 1}); err != nil {
		t.Errorf("redirect hop within the origin: %v", err)
	}
	// end to end, through the parent's redirect follower
	if _, _, err := e.fetch(NetRequest{Dest: netload.DestEmpty, Mode: "cors", URL: a.String() + "/go?to=" + b.String()}); !errors.Is(err, ErrDenied) {
		t.Errorf("do: redirect to another origin under connect-src 'self': %v", err)
	}
}

// TestConnectSrcWebSocket: a WebSocket target is checked against the
// document's connect-src at its ws: URL, as the engine checks it, with
// upgrade-insecure-requests applied first.
func TestConnectSrcWebSocket(t *testing.T) {
	e := newPolicyEnv(t, http.Header{"Content-Security-Policy": {"connect-src 'self'"}})
	wa := "ws" + strings.TrimPrefix(e.a.URL, "http")
	wb := "ws" + strings.TrimPrefix(e.b.URL, "http") + "/ws"
	if _, err := e.n.WebSocketRequest(e.doc, wa, nil); err != nil {
		t.Errorf("WebSocket to the document's own origin: %v", err)
	}
	if _, err := e.n.WebSocketRequest(e.doc, wb, nil); !errors.Is(err, ErrDenied) {
		t.Errorf("WebSocket to another origin under connect-src 'self': %v", err)
	}

	// upgrade-insecure-requests rewrites ws: to wss: before the check
	e = newPolicyEnv(t, http.Header{"Content-Security-Policy": {"upgrade-insecure-requests; connect-src wss://" + e.a.URL[len("http://"):]}})
	if _, err := e.n.WebSocketRequest(e.doc, wa, nil); err != nil {
		t.Errorf("upgraded WebSocket to the allowed origin: %v", err)
	}

	e = newPolicyEnv(t, nil)
	if _, err := e.n.WebSocketRequest(e.doc, wb, nil); err != nil {
		t.Errorf("WebSocket without CSP: %v", err)
	}
}

// TestConnectSrcInheritsToLocalDocuments: a local-scheme document
// (about:blank, data:) inherits its creator's enforced header policies,
// as the engine's policy container does; the tab cannot shed connect-src
// by moving its fetches into its own about:blank frame.
func TestConnectSrcInheritsToLocalDocuments(t *testing.T) {
	e := newPolicyEnv(t, http.Header{"Content-Security-Policy": {"connect-src 'self'"}})
	a, _ := url.Parse(e.a.URL)
	b, _ := url.Parse(e.b.URL + "/json")
	id, err := e.n.OpaqueClient(e.doc, 0, false, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	if err := connectFetch(e, id, b.String()); !errors.Is(err, ErrDenied) {
		t.Errorf("fetch from the opaque child to another origin: %v", err)
	}
	if err := connectFetch(e, id, a.String()+"/json"); err != nil {
		t.Errorf("fetch from the opaque child to the creator's origin: %v", err)
	}
	blob, err := e.n.BlobDocument(e.doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := connectFetch(e, blob, b.String()); !errors.Is(err, ErrDenied) {
		t.Errorf("fetch from the blob child to another origin: %v", err)
	}
}
