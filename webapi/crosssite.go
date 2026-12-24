package webapi

import (
	"net/url"

	"browser/internal/origin"
	"browser/netload"
)

// CrossSiteAncestorHost is implemented by hosts that know the window's
// frame tree (the engine): CrossSiteAncestor reports whether the
// document's origin is opaque, or the document or one of its ancestor
// documents is cross-site with the top-level document
// (netload.Request.CrossSiteAncestor). The window walk below is the
// fallback; it misses ancestors without a script window.
type CrossSiteAncestorHost interface {
	CrossSiteAncestor() bool
}

// crossSiteAncestor reports the CrossSiteAncestorHost fact for w. A
// worker has its creator's: its site for cookies is the null site then.
func (w *Window) crossSiteAncestor() bool {
	if w.wk != nil {
		return w.wk.crossSite || w.wk.siteCookies == nil || w.wk.siteCookies.Scheme == "data"
	}
	if h, ok := w.host.(CrossSiteAncestorHost); ok {
		return h.CrossSiteAncestor()
	}
	top := w.topWindow().effOrigin()
	tu := originURL(top)
	if tu == nil {
		return true
	}
	for t, i := w, 0; t != nil; t, i = t.parentWindow(), i+1 {
		ou := originURL(t.effOrigin())
		if i >= 32 || ou == nil || !netload.SameSite(ou, tu) {
			return true
		}
	}
	return false
}

// originURL is a tuple origin as a URL, nil for opaque origins.
func originURL(o origin.Origin) *url.URL {
	if o.IsOpaque() {
		return nil
	}
	u, err := netload.ParseURL(o.Serialize())
	if err != nil {
		return nil
	}
	return u
}

// storagePartition is the partition part of the window's storage keys
// (BroadcastChannel, Web Locks, workers): the top-level site, plus a
// cross-site-ancestor mark for a document that is same-site with the top
// but has a cross-site ancestor (an A->B->A frame), which must not share
// the top-level site's first-party partition (Chrome's ancestor chain
// bit). A worker has its creator's.
func (w *Window) storagePartition() string {
	if w.wk != nil {
		return w.wk.partition
	}
	part := siteKey(w.topWindow().effOrigin())
	if o := w.effOrigin(); !o.IsOpaque() && siteKey(o) == part && w.crossSiteAncestor() {
		part += "\x00cross-site-ancestor"
	}
	return part
}
