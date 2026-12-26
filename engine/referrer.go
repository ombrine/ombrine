package engine

// Referrer policy (Referrer Policy spec, HTML; matching Chromium).
//
//   - The document's policy (refState.policy) comes from the
//     Referrer-Policy header of its response (refCommit) or, for local-
//     scheme documents (about:blank, about:srcdoc, data:, blob:), from
//     the creator's (refInherit: the initiating document, the parent for
//     srcdoc and initial frame documents). A <meta name=referrer>
//     inserted into the document (or whose name/content changes) sets it
//     afterwards (refMeta; legacy keywords never/always/default/
//     origin-when-crossorigin; removal changes nothing, the last one
//     processed wins).
//   - Every request the document makes uses it when the request has no
//     policy of its own (reqRefPolicy): subresources (subRequest,
//     fetchCORSPolicy, fetchSameOrigin, preloads), frame and top-level
//     navigations (navRequest.referrerPolicy), and the requests of its
//     scripts (webapi.ReferrerPolicyHost: fetch/XHR/beacon/EventSource,
//     workers).
//   - Element policies (elemRefPolicy): the referrerpolicy attribute of
//     a, area, img, script, link and iframe, and rel=noreferrer on a
//     and area (it wins over the attribute; Chromium ignores it on
//     forms). Element fetches run
//     inside withRefPolicy, which the request builders read.
//   - netload applies the policy per redirect hop (a Referrer-Policy
//     header on a redirect updates it) to the value the previous hop
//     sent, and reports the Referer of the final hop in
//     netload.Response.Referrer: that is document.referrer of a navigated
//     document (host.Referrer), so both come from one computation.
//   - A preloaded response is only reused by a consumer whose effective
//     policy is the one it was fetched with (future.refPol).
//   - Deviation kept from netload.ReferrerFor: an https→http downgrade
//     never carries a referrer, whatever the policy (unsafe-url too).

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/netload"
	"browser/webapi"
)

// refState is a document's referrer state.
type refState struct {
	policy   string // the document's referrer policy ("" = strict-origin-when-cross-origin)
	referrer string // document.referrer
	// next is the policy of the element or stylesheet whose fetch is being
	// started (withRefPolicy / pushRefSource); when nextSet is true, next
	// overrides the document policy even when empty (default policy).
	next    string
	nextSet bool
	// nextRef, when non-nil, overrides the request's referrer URL (e.g. an
	// external stylesheet's URL for its @import requests).
	nextRef *url.URL
}

// Referrer implements webapi.Referrerer (document.referrer).
func (h *host) Referrer() string { return h.ds.ref.referrer }

// DocReferrerPolicy implements webapi.ReferrerPolicyHost: the default
// policy of the requests the document's scripts make.
func (h *host) DocReferrerPolicy() string { return h.ds.ref.policy }

// ReferrerSource implements webapi.ReferrerSourceHost.
func (h *host) ReferrerSource() (*url.URL, bool) { return h.ds.refURL(), h.ds.refNone() }

// canonRefPolicy maps "" to the default policy, for comparisons.
func canonRefPolicy(p string) string {
	if p == "" {
		return netload.PolicyStrictOriginWhenCrossOrigin
	}
	return p
}

// reqRefPolicy is the referrer policy of a request of ds: explicit if
// set, else the policy of the element or stylesheet whose fetch is being
// started, else the document's.
func (ds *docState) reqRefPolicy(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if ds.ref.nextSet {
		return ds.ref.next
	}
	if ds.ref.next != "" {
		return ds.ref.next
	}
	return ds.ref.policy
}

// reqRefURL returns the referrer URL override and no-referrer flag for a
// subresource request of ds.
func (ds *docState) reqRefURL() (*url.URL, bool) {
	if ds.refNone() {
		return nil, true
	}
	if ds.ref.nextRef != nil {
		return ds.ref.nextRef, false
	}
	return ds.refURL(), false
}

// pushRefSource sets an explicit referrer URL and policy ("" = default
// strict-origin-when-cross-origin, not the document's policy) for a
// stylesheet's subresource fetches, returning a restore function.
func (ds *docState) pushRefSource(refURL *url.URL, policy string) func() {
	oldNext, oldSet, oldRef := ds.ref.next, ds.ref.nextSet, ds.ref.nextRef
	ds.ref.next, ds.ref.nextSet, ds.ref.nextRef = policy, true, refURL
	return func() { ds.ref.next, ds.ref.nextSet, ds.ref.nextRef = oldNext, oldSet, oldRef }
}

// withRefPolicy runs fn (which starts the fetches of one element) with p
// ("" = the document's) as the policy of the requests it starts.
func (ds *docState) withRefPolicy(p string, fn func()) {
	old := ds.ref.next
	ds.ref.next = p
	defer func() { ds.ref.next = old }()
	fn()
}

// pushRefPolicy is withRefPolicy for a whole function body:
// defer ds.pushRefPolicy(p)().
func (ds *docState) pushRefPolicy(p string) func() {
	old := ds.ref.next
	ds.ref.next = p
	return func() { ds.ref.next = old }
}

// startImageRef is startImageMode for <img> element n, with its
// referrer policy.
func (ds *docState) startImageRef(n *dom.Node, raw string, mode webapi.CORSSetting) *imgEntry {
	defer ds.pushRefPolicy(elemRefPolicy(n))()
	return ds.startImageMode(raw, mode)
}

// preloadRefOK reports whether a preloaded future may serve a consumer
// fetch whose policy is the current request policy.
func (ds *docState) preloadRefOK(f *future) bool {
	return f == nil || canonRefPolicy(f.refPol) == canonRefPolicy(ds.reqRefPolicy(""))
}

// attrRefPolicy parses a referrerpolicy content attribute (an enumerated
// attribute: one keyword, ASCII case-insensitive; anything else is the
// empty state, which defers to the document's policy).
func attrRefPolicy(v string) string {
	p := netload.ParseReferrerPolicy(v)
	if p == "" || !strings.EqualFold(v, p) {
		return ""
	}
	return p
}

// elemRefPolicy is the referrer policy of the fetches and navigations of
// el: no-referrer for a hyperlink with rel=noreferrer, else its
// referrerpolicy attribute ("" = the document's policy). (Chromium
// ignores rel=noreferrer on forms, so do we.)
func elemRefPolicy(el *dom.Node) string {
	if el == nil || el.Type != dom.ElementNode {
		return ""
	}
	if el.IsHTMLElement("a") || el.IsHTMLElement("area") {
		if hasRelToken(el.GetAttr("rel"), "noreferrer") {
			return netload.PolicyNoReferrer
		}
	}
	if el.IsHTML() {
		switch el.LocalName {
		case "a", "area", "img", "script", "link", "iframe":
			return attrRefPolicy(el.GetAttr("referrerpolicy"))
		}
	}
	return ""
}

// hasRelToken reports whether the space-separated rel value contains tok
// (ASCII case-insensitive).
func hasRelToken(rel, tok string) bool {
	for _, t := range strings.FieldsFunc(rel, isHTMLSpace) {
		if strings.EqualFold(t, tok) {
			return true
		}
	}
	return false
}

// refNone reports whether ds's requests carry no referrer at all: a
// document with an opaque origin (a sandboxed frame without
// allow-same-origin, data:) has none (Referrer Policy "determine
// request's referrer", Chromium Document::OutgoingReferrer).
func (ds *docState) refNone() bool { return ds.org.IsOpaque() }

// refURL is the referrer source of ds's requests when it is not ds's own
// URL (nil otherwise; Request.Referrer then defaults to the initiator):
// an about:srcdoc document's requests use the URL of the nearest
// ancestor that is not a srcdoc document.
func (ds *docState) refURL() *url.URL {
	if ds.url == nil || aboutName(ds.url) != "srcdoc" {
		return nil
	}
	d := ds
	for i := 0; i <= maxFrameDepth && d.parent != nil && aboutName(d.url) == "srcdoc"; i++ {
		d = d.parent
	}
	if aboutName(d.url) == "srcdoc" {
		return nil
	}
	return d.url
}

// refSourceOf returns the referrer source URL of a request initiated by
// src with initiator ini (nil: no referrer).
func refSourceOf(src *docState, ini *url.URL) *url.URL {
	if src == nil {
		return ini
	}
	if src.refNone() {
		return nil
	}
	if u := src.refURL(); u != nil {
		return u
	}
	return ini
}

// referrerPolicy is the policy of a navigation request: the initiating
// element's, else the source document's.
func (r *navRequest) referrerPolicy() string {
	if r.refPolicy != "" {
		return r.refPolicy
	}
	if r.source != nil {
		return r.source.ref.policy
	}
	return ""
}

// refApply sets the referrer fields of the netload request of
// navigation r.
func (r *navRequest) refApply(nreq *netload.Request) {
	nreq.ReferrerPolicy = r.referrerPolicy()
	if r.source != nil {
		nreq.Referrer, nreq.NoReferrer = r.source.refURL(), r.source.refNone()
	}
}

// refInherit gives a new document the referrer state of its creator
// (newDocIn): local-scheme documents inherit the policy; an initial or
// navigated about:blank/about:srcdoc document's referrer is its
// creator's URL (HTML "create a new browsing context"; refCommit
// replaces it for navigations that carried a Referer).
func (ds *docState) refInherit(u *url.URL, creator *docState, failed bool) {
	if failed || creator == nil || !cspInherits(u) {
		return
	}
	ds.ref.policy = creator.ref.policy
	switch aboutName(u) {
	case "blank", "srcdoc":
		if creator.url != nil {
			ds.ref.referrer = creator.url.String()
		}
	}
}

// refCommit sets the referrer state of a document committed for
// navigation req with response resp (Page.commit, commitFrame): the
// policy of its Referrer-Policy header, and document.referrer from the
// Referer the navigation request carried.
func (ds *docState) refCommit(req *navRequest, resp *netload.Response, err error) {
	if err != nil || resp == nil || ds.url == nil {
		ds.ref.referrer = ""
		return
	}
	switch strings.ToLower(ds.url.Scheme) {
	case "http", "https":
		ds.ref.policy = netload.ParseReferrerPolicy(strings.Join(resp.Header.Values("Referrer-Policy"), ","))
		ds.ref.referrer = resp.Referrer
	case "file":
		ds.ref.policy = netload.ParseReferrerPolicy(strings.Join(resp.Header.Values("Referrer-Policy"), ","))
		ds.ref.referrer = netload.ReferrerFor(req.referrerPolicy(), refSourceOf(req.source, req.initiator), ds.url)
	case "data", "blob":
		ds.ref.referrer = netload.ReferrerFor(req.referrerPolicy(), refSourceOf(req.source, req.initiator), ds.url)
	case "about":
		if src := refSourceOf(req.source, req.initiator); req.srcdoc != nil && src != nil {
			// the parent's referrer source under the navigation's policy,
			// as a cross-origin request that is not a downgrade (Chromium)
			other := &url.URL{Scheme: src.Scheme, Host: "srcdoc.invalid", Path: "/"}
			ds.ref.referrer = netload.ReferrerFor(req.referrerPolicy(), src, other)
		}
	}
}

// metaReferrerName reports whether n is a <meta name=referrer>.
func metaReferrerName(n *dom.Node) bool {
	return n.IsHTMLElement("meta") && strings.EqualFold(strings.TrimSpace(n.GetAttr("name")), "referrer")
}

// refMeta applies a <meta name=referrer> that was inserted into the
// document or whose name or content changed (HTML: an invalid value
// changes nothing; a meta in a shadow tree or a detached tree does not
// count).
func (ds *docState) refMeta(n *dom.Node) {
	if !metaReferrerName(n) || !n.IsConnected() || n.ContainingShadowRoot() != nil || n.OwnerDocument != ds.doc {
		return
	}
	if p := metaReferrerPolicy(n.GetAttr("content")); p != "" {
		ds.ref.policy = p
	}
}

// moduleScriptNoter is implemented by webapi.Window: the fetch options
// (referrer policy) a module script's imports inherit.
type moduleScriptNoter interface {
	NoteModuleScript(url string, el *dom.Node)
}
