package engine

// Trusted Types in the engine: the "prepare the script element" step for
// inline scripts (webapi.Window.TrustedScriptText decides, runs the
// default policy and reports). Everything else (the trustedTypes API and
// the DOM sinks) lives in webapi/trustedtypes.go; the CSP directives in
// internal/csp/trustedtypes.go.

import "browser/dom"

// trustedScriptTexter and trustedJSURLer are implemented by
// webapi.Window.
type trustedScriptTexter interface {
	TrustedScriptText(el *dom.Node, text string) (string, bool)
}

type trustedJSURLer interface {
	TrustedJavaScriptURL(src string) (string, bool)
}

// ttScriptText returns the source an inline script element runs with
// (the default policy may rewrite script text modified through the DOM)
// and false when Trusted Types refuse it.
func (ds *docState) ttScriptText(el *dom.Node, text string) (string, bool) {
	if t, ok := ds.win.(trustedScriptTexter); ok && t != nil {
		return t.TrustedScriptText(el, text)
	}
	return text, true
}

// ttJavaScriptURL returns the source a javascript: URL navigation runs
// in ds (the default policy may rewrite it, "Location href" sink) and
// false when Trusted Types refuse it. Navigations the browser started
// (no source document) are not checked.
func (ds *docState) ttJavaScriptURL(src string, pageInitiated bool) (string, bool) {
	if !pageInitiated {
		return src, true
	}
	if t, ok := ds.win.(trustedJSURLer); ok && t != nil {
		return t.TrustedJavaScriptURL(src)
	}
	return src, true
}
