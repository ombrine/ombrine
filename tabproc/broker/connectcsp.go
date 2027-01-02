package broker

// The connect-src of a document's CSP, enforced by the parent: a
// compromised tab skips any check made inside it, so what a document may
// connect to is decided here too. Only enforced, header-delivered
// policies are kept — those of the committed response, which the parent
// fetched itself — plus a copy for a local-scheme document (about:,
// blob:, data:) of its creator's, as the engine's policy container
// inherits them. <meta> policies restrict further inside the tab; the
// parent cannot read them, so it does not enforce what it cannot know
// (it is never looser than the engine for the same reason: the engine
// blocks everything this blocks, and more).
//
// The engine builds the same list from the same headers (engine csp.go
// cspForCommit) and checks the same requests (webapi connect-src), so a
// page never meets a refusal the engine would not make; a compromised
// tab just cannot skip the check by lying about its document.

import (
	"net/url"

	"browser/internal/csp"
	"browser/internal/navmime"
	"browser/netload"
)

// connectCSP is the enforced header CSP of a committed response, kept for
// its connect-src. As the engine's cspForCommit: only a document rendered
// from the response's own markup (HTML, XML) carries one — not a book, a
// view-source page or one of the engine's synthesized viewers, whose own
// markup the policy would block.
func connectCSP(resp *netload.Response, viewSource bool) *csp.List {
	if resp == nil || resp.Header == nil || viewSource || navmime.Book(resp) != "" {
		return nil
	}
	ct := resp.ContentType
	if !(ct == "" || ct == "text/html" || navmime.XMLDoc(ct)) {
		return nil
	}
	self := csp.SelfOf(resp.URL)
	var ps []*csp.Policy
	for _, hv := range resp.Header.Values("Content-Security-Policy") {
		ps = append(ps, csp.ParseHeader(hv, csp.Enforce, self)...)
	}
	if len(ps) == 0 {
		return nil
	}
	return csp.NewList(ps...)
}

// connectAllowed is a document's connect-src decision on u (redirected:
// u is the target of a redirect hop, so host-source paths are ignored).
// A nil list allows everything.
func connectAllowed(l *csp.List, u *url.URL, redirected bool) bool {
	return l.CheckRequest(csp.Request{Directive: csp.ConnectSrc, URL: u, Redirected: redirected}).Allowed
}

// connectAllowedWebSocket is connectAllowed for a WebSocket target: as
// the engine (webapi network_ws.go), upgrade-insecure-requests rewrites
// ws: to wss: before the check, and the ws: URL is matched, not the
// handshake's http form.
func connectAllowedWebSocket(l *csp.List, u *url.URL) bool {
	if u != nil && u.Scheme == "ws" && l.UpgradeInsecureRequests() {
		v := *u
		v.Scheme = "wss"
		u = &v
	}
	return connectAllowed(l, u, false)
}
