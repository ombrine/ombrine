package netload

import (
	"errors"
	"net/url"
	"strings"
)

// ErrMixedContent is returned for blockable mixed content: an insecure
// (http) script, stylesheet, frame, font, object or fetch/XHR request made
// by a document whose context is https.
var ErrMixedContent = errors.New("netload: blocked mixed content")

// MixedContentAction is the outcome of the mixed content check.
type MixedContentAction int

const (
	// MixedContentAllow: not mixed content (or not restricted).
	MixedContentAllow MixedContentAction = iota
	// MixedContentUpgrade: upgradeable passive content (images, audio,
	// video); load it over https instead (Chrome's autoupgrade; there is
	// no fallback to http).
	MixedContentUpgrade
	// MixedContentBlock: blockable active content; fail the request.
	MixedContentBlock
)

func (a MixedContentAction) String() string {
	switch a {
	case MixedContentUpgrade:
		return "upgrade"
	case MixedContentBlock:
		return "block"
	}
	return "allow"
}

// isSecureScheme reports whether u's scheme restricts mixed content.
func isSecureScheme(u *url.URL) bool {
	if u == nil {
		return false
	}
	s := strings.ToLower(u.Scheme)
	return s == "https" || s == "wss"
}

// MixedContext is the document context the Mixed Content rules judge a
// request by when its Initiator or TopLevel is a stand-in: a tab-process
// broker passes an opaque document's about:blank there (for SameSite,
// Sec-Fetch-Site and the cache partition), and the committed URLs here,
// as the engine inside the tab would pass them — an opaque https
// document is still a secure context (Request.MixedContext).
type MixedContext struct {
	Initiator *url.URL
	TopLevel  *url.URL
}

// ProhibitsMixedContent reports whether a request made by the document
// at initiator, nested in the top-level document topLevel (may be nil),
// is subject to mixed content restrictions: either document's context is
// https. blob: URLs count as their creator's origin; about:/data:
// documents are judged by their top-level document.
func ProhibitsMixedContent(initiator, topLevel *url.URL) bool {
	return isSecureScheme(siteURL(initiator)) || isSecureScheme(siteURL(topLevel))
}

// isAPrioriAuthenticated reports whether a target URL can never be mixed
// content: secure schemes, local schemes, and loopback hosts.
func isAPrioriAuthenticated(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https", "wss", "file", "data", "blob", "about":
		return true
	}
	return IsPotentiallyTrustworthy(u)
}

// MixedContentPolicy decides how a request to target (the request URL or
// a redirect target) is treated under the Mixed Content rules, keyed on
// the request's initiator: top-level navigations and requests from
// non-https contexts are always allowed; http images, audio and video
// are upgraded to https; every other insecure request (scripts, styles,
// iframes, fonts, objects, fetch/XHR) is blocked. Loopback targets
// (http://localhost, 127.0.0.1) are not mixed content.
func MixedContentPolicy(req *Request, target *url.URL) MixedContentAction {
	if req == nil || target == nil || req.Dest == DestDocument {
		return MixedContentAllow
	}
	initiator, topLevel := req.Initiator, req.TopLevel
	if req.MixedContext != nil {
		initiator, topLevel = req.MixedContext.Initiator, req.MixedContext.TopLevel
	}
	if !ProhibitsMixedContent(initiator, topLevel) {
		return MixedContentAllow
	}
	if isAPrioriAuthenticated(target) {
		return MixedContentAllow
	}
	switch req.Dest {
	case DestImage, DestMedia:
		switch strings.ToLower(target.Scheme) {
		case "http", "ws":
			return MixedContentUpgrade
		}
	}
	return MixedContentBlock
}
