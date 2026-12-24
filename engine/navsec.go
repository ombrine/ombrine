package engine

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/netload"
	"browser/webapi"
)

var errPushStateOrigin = &dom.DOMException{Name: "SecurityError", Message: "a history state object with this URL cannot be created in this document"}

// Navigation authority (see SECURITY.md, "Origins and navigation").
//
// Every page-initiated navigation carries its initiating document
// (navRequest.source) and is routed to the browsing context it targets:
// a frame's own location/link/form/meta-refresh navigations navigate the
// frame, not the top-level page. Two checks use the initiator's
// effective origin:
//
//   - allowedToNavigate: may the source navigate the target at all
//     (HTML "allowed by sandboxing to navigate" plus the "familiar with"
//     rule for named targets);
//   - jsURLAllowed: a javascript: URL runs only if the source is same
//     origin-domain with the target's active document at the time it
//     would run; otherwise it is ignored (HTML "navigate", step for
//     javascript: URLs). Ordinary cross-origin URL navigation stays
//     possible (a frame may navigate its top-level page), but never
//     grants script execution in the target.

// jsURLAllowed reports whether the javascript: URL of req may run in
// target's active document.
func jsURLAllowed(req navRequest, target *docState) bool {
	if target == nil || target.unloaded {
		return false
	}
	if req.source == nil {
		// browser-initiated (address bar, bookmarklet) only; a
		// page-initiated request that lost its source fails closed
		return req.initiator == nil
	}
	return sameOriginDocs(req.source, target)
}

// allowedToNavigate reports whether a script/link/form of source may
// navigate target's browsing context.
func allowedToNavigate(source, target *docState) bool {
	if target == nil {
		return false
	}
	if source == nil || source == target {
		return true
	}
	for a, i := target.parent, 0; a != nil && i < 64; a, i = a.parent, i+1 {
		if a == source {
			return true // a document may navigate its descendants
		}
	}
	sandboxed := source.sandbox.on
	if target.parent == nil {
		if target == source.top() {
			// framebusting: allowed unless sandboxed without
			// allow-top-navigation (or with
			// allow-top-navigation-by-user-activation and no transient
			// user activation)
			return !sandboxed || source.sandbox.top || source.sandbox.topUser && source.hasTransientActivation()
		}
		return !sandboxed
	}
	if sandboxed {
		return false
	}
	// "familiar with": an ancestor-or-self of target is same origin with
	// the source
	for a, i := target, 0; a != nil && i < 64; a, i = a.parent, i+1 {
		if sameOriginDocs(a, source) {
			return true
		}
	}
	return false
}

// frameName returns the browsing context name of a frame document: its
// window.name if script set one, else the frame element's name attribute.
func (ds *docState) frameName() string {
	if w, ok := ds.win.(*webWindow); ok {
		if n := w.Name(); n != "" {
			return n
		}
	}
	if ds.frameEl != nil {
		return ds.frameEl.GetAttr("name")
	}
	return ""
}

// findNamedFrame searches the frame tree below root (breadth first) for
// a browsing context named name.
func findNamedFrame(root *docState, name string) *docState {
	queue := root.childFrames()
	for i := 0; i < len(queue) && i < 4*maxFramesPerPage; i++ {
		c := queue[i]
		if c.frameName() == name {
			return c
		}
		queue = append(queue, c.childFrames()...)
	}
	return nil
}

// chooseTarget implements "choose a navigable" for a link/form target:
// it returns the target document, or newTab for "_blank" and for names
// that match no browsing context the source may navigate.
func (ds *docState) chooseTarget(name string) (target *docState, newTab bool) {
	n := strings.TrimSpace(name)
	switch strings.ToLower(n) {
	case "", "_self":
		return ds, false
	case "_parent":
		if ds.parent != nil {
			return ds.parent, false
		}
		return ds, false
	case "_top":
		return ds.top(), false
	case "_blank":
		return nil, true
	}
	if ds.parent != nil && ds.frameName() == n {
		return ds, false
	}
	for _, root := range []*docState{ds, ds.top()} {
		if t := findNamedFrame(root, n); t != nil && allowedToNavigate(ds, t) {
			return t, false
		}
	}
	return nil, true
}

// navigateNamed navigates the browsing context named target on behalf of
// ds (link activation, form submission). req.source and req.initiator are
// set to ds.
func (ds *docState) navigateNamed(target string, req navRequest) {
	req.source = ds
	req.initiator = ds.url
	if !ds.agentAllowSubmit(&req) { // agentapi_guard.go: consent for an AI assistant action
		return
	}
	t, newTab := ds.chooseTarget(target)
	isJS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.url)), "javascript:")
	if newTab {
		if ds.p.canOpenTabs() && req.method == "" && !isJS {
			ds.openTabRef(req.url, req.refPolicy) // sandbox popup rules and popup blocking
			return
		}
		if ds.sandbox.on && !ds.sandbox.popups {
			// a sandboxed document may not create a new browsing context
			// (HTML "choose a navigable": no navigable chosen)
			ds.p.console("error", "Blocked opening '"+redactRaw(req.url)+"' in a new window because the request was made in a sandboxed frame whose 'allow-popups' permission is not set.")
			return
		}
		t = ds
	}
	if !allowedToNavigate(ds, t) {
		ds.p.console("error", "Unsafe attempt to navigate a browsing context that this document is not allowed to navigate: "+redactRaw(req.url))
		return
	}
	if t == ds && t.parent == nil && req.method == "" && !isJS {
		// same-document fragment navigations of the top-level document
		// are synchronous
		// (a URL with a fragment, also an empty one: "#")
		if u, err := netload.ParseURL(req.url); err == nil && strings.Contains(req.url, "#") && sameDocURL(ds.url, u) {
			ds.p.fragmentNavigate(u, false, emptyFragment(req.url))
			return
		}
	}
	t.post("navigation", func() { t.navigate(req) })
}

// navigateFrom navigates target on behalf of source (cross-window
// location assignment from script).
func (source *docState) navigateFrom(target *docState, rawURL string, replace bool) {
	if source == nil || target == nil || target.unloaded {
		return
	}
	if !allowedToNavigate(source, target) {
		source.p.console("error", "Unsafe attempt to navigate a browsing context that this document is not allowed to navigate: "+redactRaw(rawURL))
		return
	}
	req := navRequest{url: rawURL, replace: replace, initiator: source.url, source: source}
	target.post("navigation", func() { target.navigate(req) })
}

func redactRaw(s string) string {
	if u, err := netload.ParseURL(s); err == nil {
		return redactURL(u)
	}
	if len(s) > 60 {
		s = s[:60] + "…"
	}
	return s
}

// canRewriteDocURL reports whether ds may change its URL to u without a
// navigation (history.pushState/replaceState): HTML "can have its URL
// rewritten", and a document with an opaque effective origin may only
// change the fragment.
func canRewriteDocURL(ds *docState, u *url.URL) bool {
	if !webapi.CanRewriteURL(ds.url, u) {
		return false
	}
	if ds.org.IsOpaque() {
		return sameDocURL(ds.url, u)
	}
	return true
}

// framePushState implements pushState/replaceState for a frame document:
// frames have no session history entries of their own, so only the URL
// changes.
func (ds *docState) framePushState(rawURL string) error {
	if rawURL == "" {
		return nil
	}
	u, err := netload.Resolve(ds.baseURL(), rawURL)
	if err != nil || !canRewriteDocURL(ds, u) {
		return errPushStateOrigin
	}
	ds.setURL(u)
	return nil
}
