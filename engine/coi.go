package engine

// Cross-origin isolation: Cross-Origin-Opener-Policy,
// Cross-Origin-Embedder-Policy and Cross-Origin-Resource-Policy
// (internal/coi parses and decides; this file applies them to the
// engine's documents and fetches). See SECURITY.md, "Cross-origin
// isolation".
//
// Without separate processes, "isolation" here is a capability gate, not
// a process boundary: a cross-origin isolated document gets
// SharedArrayBuffer, 5 µs timers and the like (webapi, from
// Options.CrossOriginIsolated), exactly where Chromium would give them.
//
//   - Every document gets an embedder policy when it is created
//     (newDocIn, from p.coiNext): the response's COEP headers in a secure
//     context, the creator's for about:, blob: and data: documents, the
//     default otherwise. A top-level document also gets its opener policy
//     (same-origin becomes same-origin-plus-COEP with a COEP compatible
//     with isolation); relCommit (popup.go) matches it for browsing
//     context group switches.
//   - The page (agent cluster) is isolated when its top-level document is
//     a secure context with COOP same-origin-plus-COEP. A document's
//     crossOriginIsolated is the page's AND the Permissions-Policy feature
//     cross-origin-isolated (default allowlist 'self'; the frame's allow
//     attribute, the ancestors' headers and the document's own header).
//   - Frames: under a parent whose COEP is compatible with isolation
//     (require-corp or credentialless), the frame's response must have
//     such a COEP too, and pass the CORP check "for navigation";
//     otherwise the frame shows an error page (Chromium's
//     net::ERR_BLOCKED_BY_RESPONSE). Local-scheme frames inherit.
//   - Subresources: every no-cors fetch of the engine's fetcher (images,
//     classic scripts, style sheets, preloads) is CORP-checked against
//     the document's origin and COEP once the response is in (always,
//     also without COEP, as Chromium); under COEP credentialless a
//     cross-origin no-cors request is sent without credentials (cookies,
//     HTTP auth; netload has no client certificates). CORS-mode fetches
//     (modules, crossorigin elements, fonts) are not CORP-checked: their
//     response tainting is "cors" (Fetch).
//   - Each redirect response's CORP header is checked before the redirect
//     is followed (coiRedirectHook via netload.Request.CheckRedirect),
//     and the final response is checked in coiGateResponse.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"browser/internal/coi"
	"browser/internal/origin"
	"browser/netload"
)

// docCOI is a document's cross-origin isolation state, fixed when the
// document is created (newDocIn) and read-only afterwards (fetch worker
// goroutines read it through the document's context).
type docCOI struct {
	coep coi.EmbedderPolicy
	coop coi.OpenerPolicy // top-level documents only
	// pageIsolated: the page's browsing context group (the agent
	// cluster) is cross-origin isolated (the top-level document's
	// COOP/COEP); isolated: this document's crossOriginIsolated
	// (pageIsolated and the Permissions-Policy feature)
	pageIsolated bool
	isolated     bool
}

// coiCommit is what the response being committed says about isolation
// (p.coiNext, read by newDocIn).
type coiCommit struct {
	coep     coi.EmbedderPolicy
	coop     coi.OpenerPolicy
	ppHeader http.Header // the response's headers (its own Permissions-Policy)
}

// errCOOPSandbox: a sandboxed document's response has a COOP other than
// unsafe-none (HTML "navigation response is a network error").
var errCOOPSandbox = errors.New("net::ERR_BLOCKED_BY_RESPONSE: a sandboxed document cannot have a Cross-Origin-Opener-Policy")

// coiBlockedError is a frame or subresource response refused by CORP or
// COEP (net::ERR_BLOCKED_BY_RESPONSE).
type coiBlockedError struct{ msg string }

func (e *coiBlockedError) Error() string { return e.msg }

// coiForResponse parses the isolation headers of a document response
// (Page.commit, commitFrame): COEP in a secure context, COOP for a
// top-level secure-context document.
func coiForResponse(resp *netload.Response, u *url.URL, top, secure bool) *coiCommit {
	c := &coiCommit{}
	if resp == nil {
		return c
	}
	c.ppHeader = resp.Header
	if !secure || u == nil {
		return c
	}
	c.coep = coi.ParseEmbedderPolicy(resp.Header)
	if top {
		c.coop = coi.ParseOpenerPolicy(resp.Header, c.coep)
	}
	return c
}

// coiPrepareTop prepares the isolation state of the top-level document
// being committed from resp (Page.commit): p.coiNext; an error when the
// response must be replaced by an error page.
func (p *Page) coiPrepareTop(resp *netload.Response, u *url.URL, sb sandboxFlags) error {
	if u == nil || coiLocal(u) {
		return nil // about:blank, blob:, data: inherit the creator's (coiInit)
	}
	c := coiForResponse(resp, u, true, netload.IsPotentiallyTrustworthy(u))
	p.coiNext = c
	if c.coop.Value != coi.OpenerUnsafeNone && (sb.on || p.cfg.Sandbox.On || cspSandbox(sandboxFlags{}, p.cspNext).on) {
		// HTML: a document with sandboxing flags cannot have an opener
		// policy (coop-sandbox, coop-csp-sandbox WPT)
		p.coiNext = nil
		p.console("error", "Blocked loading '"+redactURL(u)+"': a sandboxed document cannot use Cross-Origin-Opener-Policy.")
		return errCOOPSandbox
	}
	return nil
}

// coiFrameCheck applies the parent's embedder policy to a frame's
// navigation response (HTML "check a navigation response's adherence to
// its embedder policy" and the CORP check for navigation). It returns the
// commit state for the child (to set as p.coiNext right before newDocIn)
// or an error that turns the frame into an error page. srcdoc and other
// local-scheme frames inherit and are not checked.
func (ds *docState) coiFrameCheck(resp *netload.Response, u *url.URL) (*coiCommit, error) {
	if u == nil || coiLocal(u) || resp == nil {
		return nil, nil
	}
	secure := netload.IsPotentiallyTrustworthy(u) && ds.isSecureContext()
	c := coiForResponse(resp, u, false, secure)
	parent := ds.coi.coep
	if parent.ReportOnlyValue.CompatibleWithIsolation() && !c.coep.Value.CompatibleWithIsolation() {
		ds.p.console("warn", "[Report Only] The frame '"+redactURL(u)+"' would be blocked: it does not set Cross-Origin-Embedder-Policy, and its parent's report-only policy is "+parent.ReportOnlyValue.String()+".")
	}
	if parent.Value.CompatibleWithIsolation() && !c.coep.Value.CompatibleWithIsolation() {
		ds.p.console("error", "Blocked loading the frame '"+redactURL(u)+"': its parent requires Cross-Origin-Embedder-Policy ("+parent.Value.String()+"), and the frame's response does not set a compatible one.")
		return nil, &coiBlockedError{msg: "net::ERR_BLOCKED_BY_RESPONSE: the frame does not set a Cross-Origin-Embedder-Policy compatible with its parent's"}
	}
	v := coi.CheckCORP(coi.CORPCheck{Origin: ds.org, Embedder: parent, URL: resp.URL, Header: resp.Header,
		CredentialsIncluded: true, ForNavigation: true})
	if v.ReportOnly {
		ds.p.console("warn", "[Report Only] "+coi.CORPBlockMessage(v, resp.URL))
	}
	if !v.Allowed {
		ds.p.console("error", coi.CORPBlockMessage(v, resp.URL))
		return nil, &coiBlockedError{msg: "net::ERR_BLOCKED_BY_RESPONSE: Cross-Origin-Resource-Policy"}
	}
	return c, nil
}

// coiLocal reports whether u is a local-scheme URL, whose documents and
// workers inherit their creator's policy container.
func coiLocal(u *url.URL) bool { return cspInherits(u) }

// coiInit sets the isolation state of a document being created (newDocIn,
// after its origin and parent are set, before its script window).
func (ds *docState) coiInit(c *coiCommit, creator *docState, failed bool) {
	internal := isInternalPage(ds.url)
	switch {
	case failed || internal:
		// error and internal pages: default policies, not isolated
	case c != nil:
		ds.coi.coep = c.coep
		ds.coi.coop = c.coop
	case coiLocal(ds.url):
		// about:blank, about:srcdoc, blob:, data: inherit the creator's
		// (the parent for srcdoc) embedder policy (HTML policy container)
		if creator == nil {
			creator = ds.parent
		}
		if creator != nil {
			ds.coi.coep = creator.coi.coep
		}
	}
	if ds.parent != nil {
		ds.coi.coop = coi.OpenerPolicy{} // frames have no opener policy
		ds.coi.pageIsolated = ds.top().coi.pageIsolated
	} else if !failed && !internal {
		ds.coi.pageIsolated = coi.IsolatedTopLevel(ds.coi.coop, ds.coi.coep, ds.isSecureContext())
	}
	var own http.Header
	if c != nil {
		own = c.ppHeader
	}
	ds.coi.isolated = ds.coi.pageIsolated && !failed && !internal && ds.isSecureContext() && ds.coiPermitted(own)
}

// coiPermitted is "is feature enabled in document for origin" for the
// Permissions-Policy feature cross-origin-isolated, with the document's
// own response header given (it is recorded after the script window
// exists).
func (ds *docState) coiPermitted(own http.Header) bool {
	if !ds.inheritedEnabled(featCrossOriginIsolated, ds.org, 0) {
		return false
	}
	if own != nil {
		if vals := own.Values("Permissions-Policy"); len(vals) > 0 {
			if pol, ok := parsePermissionsPolicyHeader(vals); ok && pol[featCrossOriginIsolated].declared {
				return pol[featCrossOriginIsolated].matches(ds.org, ds.org, origin.Origin{})
			}
		}
	}
	return true
}

// coiTopIsolated reports whether the page's top-level document is
// cross-origin isolated (tests). Loop goroutine.
func (p *Page) coiTopIsolated() bool { return p.cur != nil && p.cur.coi.isolated }

// ---------------------------------------------------------------------------
// The fetch gate (fetcher.run)

// coiNoCORSDest reports whether a fetch of the engine's fetcher with
// destination d is a no-cors subresource request (the fetcher's plain
// loader.Fetch jobs; CORS-mode jobs carry their own do func).
func coiNoCORSDest(d netload.Destination) bool {
	switch d {
	case netload.DestDocument, netload.DestIframe:
		return false
	}
	return true
}

// coiGateRequest applies COEP credentialless and per-redirect CORP checks
// to a no-cors request of the document in ctx before it is sent: no
// credentials to another origin under credentialless, and every redirect
// response's own CORP header is checked before the redirect is followed
// (Chromium blocks a redirect response whose CORP refuses the requester).
func coiGateRequest(ctx context.Context, req *netload.Request) {
	ds := cspDocOf(ctx)
	if ds == nil || !coiNoCORSDest(req.Dest) || req.URL == nil {
		return
	}
	if ri, _ := ctx.Value(cspReqKey{}).(cspReq); ri.skip {
		return // browser-initiated (favicon)
	}
	if ds.coi.coep.Value == coi.EmbedderCredentialless {
		if !origin.SameOriginURL(ds.org, req.URL) {
			req.Credentials = netload.CredentialsOmit
		} else if req.Credentials == netload.CredentialsInclude && ds.url != nil && origin.SameOriginURL(ds.org, ds.url) {
			// same-origin: credentials, but not on a hop that leaves the
			// origin (netload decides per hop against the initiator URL)
			req.Credentials = netload.CredentialsSameOrigin
		}
	}
	req.CheckRedirect = chainRedirectCheck(req.CheckRedirect, coiRedirectHook(ds, req.Credentials))
}

// coiRedirectHook returns a netload.Request.CheckRedirect hook that checks
// each cross-origin redirect response's own CORP header before the next hop
// is followed. Goroutine-safe.
func coiRedirectHook(ds *docState, creds netload.CredentialsMode) func(*netload.RedirectHop) error {
	return func(h *netload.RedirectHop) error {
		if h == nil || h.From == nil || h.Index > 32 {
			return nil
		}
		if origin.SameOriginURL(ds.org, h.From) || !strings.HasPrefix(strings.ToLower(h.From.Scheme), "http") {
			return nil
		}
		credIncl := creds == netload.CredentialsInclude && ds.coi.coep.Value != coi.EmbedderCredentialless
		v := coi.CheckCORP(coi.CORPCheck{
			Origin:              ds.org,
			Embedder:            ds.coi.coep,
			URL:                 h.From,
			Header:              h.Header,
			CredentialsIncluded: credIncl,
		})
		if v.ReportOnly {
			msg := "[Report Only] " + coi.CORPBlockMessage(v, h.From)
			ds.post("networking", func() { ds.p.console("warn", msg) })
		}
		if v.Allowed {
			return nil
		}
		msg := coi.CORPBlockMessage(v, h.From)
		ds.post("networking", func() { ds.p.console("error", msg) })
		return &coiBlockedError{msg: "net::ERR_BLOCKED_BY_RESPONSE: Cross-Origin-Resource-Policy"}
	}
}

// coiGateResponse is the cross-origin resource policy check of a no-cors
// response of the document in ctx (nil: allowed). Blocked responses are
// reported on the document's console.
func coiGateResponse(ctx context.Context, req *netload.Request, resp *netload.Response) error {
	if resp == nil || resp.URL == nil || !coiNoCORSDest(req.Dest) {
		return nil
	}
	ds, tagged := cspDocRef(ctx)
	if ds == nil {
		if tagged {
			return context.Canceled // the document is gone
		}
		return nil
	}
	if ri, _ := ctx.Value(cspReqKey{}).(cspReq); ri.skip {
		return nil // browser-initiated (favicon)
	}
	if origin.SameOriginURL(ds.org, resp.URL) || !strings.HasPrefix(strings.ToLower(resp.URL.Scheme), "http") {
		return nil
	}
	v := coi.CheckCORP(coi.CORPCheck{Origin: ds.org, Embedder: ds.coi.coep, URL: resp.URL, Header: resp.Header,
		CredentialsIncluded: req.Credentials == netload.CredentialsInclude && ds.coi.coep.Value != coi.EmbedderCredentialless})
	if v.ReportOnly {
		msg := "[Report Only] " + coi.CORPBlockMessage(v, resp.URL)
		ds.post("networking", func() { ds.p.console("warn", msg) })
	}
	if v.Allowed {
		return nil
	}
	msg := coi.CORPBlockMessage(v, resp.URL)
	ds.post("networking", func() { ds.p.console("error", msg) })
	return &coiBlockedError{msg: "net::ERR_BLOCKED_BY_RESPONSE: Cross-Origin-Resource-Policy"}
}
