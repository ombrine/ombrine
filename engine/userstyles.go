package engine

import (
	"strings"

	"browser/css"
	"browser/dom"
)

// User styles (contentblock/userstyles.go): the user's CSS for a site is
// one more user-origin sheet of the site's documents, installed with the
// content-blocking sheets (applyUserSheets) and swapped at the next
// flush when the user edits it (the blocker tells open pages through
// OnEngineChange; cbFlush calls userStylesFlush).

// userStyleSheet returns the user style of the document's site (nil if
// none) and the styles' generation.
func (ds *docState) userStyleSheet() (*css.Stylesheet, uint64) {
	if ds.cb.page == nil || ds.url == nil {
		return nil, 0
	}
	svc := ds.p.contentBlocker()
	if svc == nil {
		return nil, 0
	}
	u := ds.url
	if (u.Scheme == "about" || u.Scheme == "data" || u.Scheme == "blob") && ds.parent != nil && ds.parent.url != nil {
		u = ds.parent.url // about:blank and srcdoc frames: styled as their parent
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, 0
	}
	return svc.UserStyleSheet(u.Hostname())
}

// userStylesFlush installs the document's new user style after an edit;
// it reports whether anything changed.
func (ds *docState) userStylesFlush() bool {
	if ds.cb.page == nil {
		return false
	}
	svc := ds.p.contentBlocker()
	if svc == nil || svc.UserStylesGen() == ds.cb.styleGen {
		return false
	}
	sh, gen := ds.userStyleSheet()
	ds.cb.styleGen = gen
	if sh == ds.cb.styleSheet {
		return false
	}
	ds.applyUserSheets()
	ds.cbRestyle()
	return true
}

// userStyleMutation restyles an element whose attribute changed, and its
// subtree, while the document has a user style: the document's own style
// invalidation does not know user sheets (as for the hiding sheets,
// cbMutation). Inline style changes restyle the element anyway.
func (ds *docState) userStyleMutation(m dom.MutationRecord) {
	if m.Type != dom.MutationAttributes || m.AttributeName == "style" {
		return
	}
	if t := m.Target; t != nil && t.Type == dom.ElementNode {
		ds.res.InvalidateElements([]*dom.Node{t})
	}
}
