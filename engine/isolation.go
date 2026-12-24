package engine

import (
	"net/url"

	"browser/netload"
)

// Frame-tree facts that requests, storage and the Storage Access API
// need about a document beyond its own origin and the top-level URL
// (isolation_test.go).

// SecureContext implements webapi.SecureContextHost.
func (h webHost) SecureContext() bool { return h.ds.isSecureContext() }

// isSecureContext reports whether ds and every ancestor document are
// potentially trustworthy (HTML "secure context" for a window, as in
// Chrome): each document by its origin, or by its URL when the origin is
// opaque (a sandboxed https frame stays a secure context, a data: frame
// is not one; about:blank and about:srcdoc have their creator's origin).
func (ds *docState) isSecureContext() bool {
	for d, i := ds, 0; d != nil; d, i = d.parent, i+1 {
		if i > maxPPDepth {
			return false
		}
		u := d.url
		if !d.org.IsOpaque() {
			ou, err := url.Parse(d.org.Serialize())
			if err != nil {
				return false
			}
			u = ou
		}
		if !netload.IsPotentiallyTrustworthy(u) {
			return false
		}
	}
	return true
}

// crossSiteAncestor reports whether ds's origin is opaque, or ds or one
// of its ancestor documents is cross-site with the top-level document
// (netload.Request.CrossSiteAncestor): then requests of the document get
// no SameSite=Lax/Strict cookies and no first-party cache or credentials,
// even when its URL is same-site with the top (an A->B->A frame, a
// sandboxed frame, an about:srcdoc frame created by a cross-site frame).
func (ds *docState) crossSiteAncestor() bool {
	top := ds.top()
	if ds == top || top.org.IsOpaque() {
		return top.org.IsOpaque()
	}
	tu, err := url.Parse(top.org.Serialize())
	if err != nil {
		return true
	}
	for d, i := ds, 0; d != nil && d != top; d, i = d.parent, i+1 {
		if i > maxPPDepth || d.org.IsOpaque() {
			return true
		}
		du, err := url.Parse(d.org.Serialize())
		if err != nil || !netload.SameSite(du, tu) {
			return true
		}
	}
	return false
}

// CrossSiteAncestor implements webapi.CrossSiteAncestorHost.
func (h webHost) CrossSiteAncestor() bool { return h.ds.crossSiteAncestor() }

// sameSiteFrameUnderCrossSite reports whether ds is same-site with the
// top-level document but has a cross-site ancestor (an A->B->A frame):
// its storage must not be the top-level site's first-party partition
// (Chrome's ancestor chain bit). profile.StorageKey has no such bit, so
// these documents get page-memory storage (storagekey.go; profile/TODO.md).
func (ds *docState) sameSiteFrameUnderCrossSite() bool {
	top := ds.top()
	if ds == top || ds.org.IsOpaque() || top.org.IsOpaque() {
		return false
	}
	du, err1 := url.Parse(ds.org.Serialize())
	tu, err2 := url.Parse(top.org.Serialize())
	return err1 == nil && err2 == nil && netload.SameSite(du, tu) && ds.crossSiteAncestor()
}
