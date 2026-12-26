package webapi

// Referrer policy of the requests scripts make (Referrer Policy spec).
// fetch() and Request use their referrerPolicy member, falling back to
// the policy of the document (or worker) when it is "" (as do XHR,
// sendBeacon, EventSource and script, font, media and worker script
// fetches). The engine supplies the document's policy through
// ReferrerPolicyHost (its Referrer-Policy header or <meta
// name=referrer>); a worker's comes from its script response's
// Referrer-Policy header, or is its creator's for blob: and data:
// workers (HTML policy container).

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/netload"
)

// ReferrerPolicyHost is an optional Host extension: the document's
// referrer policy ("" = strict-origin-when-cross-origin), the default
// policy of the requests its scripts make. Called on the window's
// goroutine.
type ReferrerPolicyHost interface {
	DocReferrerPolicy() string
}

// ReferrerSourceHost is an optional Host extension: the referrer source
// of the requests the document's scripts make when it is not the
// document URL (u: an about:srcdoc document's container's URL), or none
// at all (a document with an opaque origin). Called on the window's
// goroutine.
type ReferrerSourceHost interface {
	ReferrerSource() (u *url.URL, none bool)
}

// referrerSource returns the referrer source URL override (nil: use the
// document URL) and whether no referrer should be sent at all (opaque
// origin or host-signaled none).
func (w *Window) referrerSource() (*url.URL, bool) {
	if w.effOrigin().IsOpaque() {
		return nil, true
	}
	if h, ok := w.host.(ReferrerSourceHost); ok {
		return h.ReferrerSource()
	}
	return nil, false
}

// clientReferrer maps a request's referrer ("client", "" or a URL) to
// what the loader sends for it: "client" becomes the document's
// referrer source when the host names another one, or "" (none).
func (w *Window) clientReferrer(ref string) string {
	if ref != "client" {
		return ref
	}
	if w.effOrigin().IsOpaque() {
		return ""
	}
	if h, ok := w.host.(ReferrerSourceHost); ok {
		u, none := h.ReferrerSource()
		switch {
		case none:
			return ""
		case u != nil:
			return u.String()
		}
	}
	return ref
}

// docReferrerPolicy returns the policy of the window's document or
// worker ("" = the default).
func (w *Window) docReferrerPolicy() string {
	if h, ok := w.host.(ReferrerPolicyHost); ok {
		return h.DocReferrerPolicy()
	}
	return ""
}

// refPolicyOr returns p, or the document's policy when p is "".
func (w *Window) refPolicyOr(p string) string {
	if p != "" {
		return p
	}
	return w.docReferrerPolicy()
}

// DocReferrerPolicy implements ReferrerPolicyHost for workers.
func (h *workerHost) DocReferrerPolicy() string {
	if p := h.refPol.Load(); p != nil {
		return *p
	}
	return ""
}

// setWorkerRefPolicy sets the referrer policy of the worker global w:
// the Referrer-Policy header of its script response (resp non-nil), or
// inherited (the creator's) for local-scheme scripts.
func (w *Window) setWorkerRefPolicy(inherited string, resp *netload.Response) {
	h, ok := w.host.(*workerHost)
	if !ok {
		return
	}
	p := inherited
	if resp != nil {
		p = netload.ParseReferrerPolicy(strings.Join(resp.Header.Values("Referrer-Policy"), ","))
	}
	h.refPol.Store(&p)
}

// elementReferrerPolicy parses el's referrerpolicy content attribute (an
// enumerated attribute: one keyword, ASCII case-insensitive; anything
// else is the empty state, which defers to the document's policy).
func elementReferrerPolicy(el *dom.Node) string {
	if el == nil {
		return ""
	}
	v := el.GetAttr("referrerpolicy")
	p := netload.ParseReferrerPolicy(v)
	if p == "" || !strings.EqualFold(v, p) {
		return ""
	}
	return p
}

// NoteModuleScript records the fetch options of module script element el
// whose source at url is in, before its graph is prefetched
// (PrefetchModuleGraph): its imports inherit the element's referrer
// policy, nonce and parser metadata. Loop goroutine.
func (w *Window) NoteModuleScript(url string, el *dom.Node) { w.noteScriptOpts(url, el) }
