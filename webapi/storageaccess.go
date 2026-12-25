package webapi

import (
	"browser/js"
)

// Storage Access API: document.hasStorageAccess() and
// document.requestStorageAccess(). Third-party cookies are partitioned by
// top-level site by default (netload cookiepartition.go); an embedded
// document (a single sign-on frame, an embedded editor) asks for its
// unpartitioned cookies with requestStorageAccess() from a user gesture,
// the browser asks the user, and an accepted request is remembered for
// the (top-level site, embedded site) pair (profile/privacy.go). As in
// Firefox the grant applies to the embedded site's cookies in every
// frame and request under that top-level site; storage (localStorage,
// IndexedDB) stays partitioned.

// StorageAccessHost is an optional Host extension implementing the
// Storage Access API for the window's document. Hosts without it behave
// as if every request was denied (embedded documents) or granted
// (top-level and same-site documents).
type StorageAccessHost interface {
	// HasStorageAccess reports whether the document has its unpartitioned
	// cookies now (top-level, same-site with the top-level site, a grant,
	// a site exception, or third-party cookies allowed).
	HasStorageAccess() bool
	// StorageAccessState answers navigator.permissions.query for
	// "storage-access": "granted", "denied" or "prompt".
	StorageAccessState() string
	// RequestStorageAccess runs the request: checks, transient
	// activation (consumed), the prompt and the remembered decision. done
	// is called once, on the page loop, with "" when access is granted,
	// else the DOMException name to reject with.
	RequestStorageAccess(done func(errName string))
}

// storageAccessSameSite reports whether the document is top-level or
// same-site with its top-level document without a cross-site ancestor
// (it has its cookies anyway; an A->B->A frame does not).
func (w *Window) storageAccessSameSite() bool {
	if w.crossSiteAncestor() {
		return false
	}
	if w.parentWindow() == nil {
		return true
	}
	top := w.topWindow().effOrigin()
	own := w.effOrigin()
	if top.IsOpaque() || own.IsOpaque() {
		return false
	}
	return siteKey(top) == siteKey(own) // crosssite.go
}

func (w *Window) storageAccessPermission() string {
	if w.effOrigin().IsOpaque() {
		return "denied"
	}
	if w.storageAccessSameSite() {
		return "granted"
	}
	if h, ok := w.host.(StorageAccessHost); ok {
		switch s := h.StorageAccessState(); s {
		case "granted", "denied", "prompt":
			return s
		}
	}
	return "denied"
}

// installStorageAccess adds the Storage Access API methods to Document.
func (w *Window) installStorageAccess(d *Class) {
	d.PromiseMethod("hasStorageAccess", 0, func(c *Call) js.Value {
		if c.Doc() != w.doc || w.wk != nil || !w.fullyActive() {
			return w.RejectedPromise(DOMErr("InvalidStateError", "The document is not fully active."))
		}
		if w.effOrigin().IsOpaque() {
			return w.ResolvedPromise(Bool(false))
		}
		if w.storageAccessSameSite() {
			return w.ResolvedPromise(Bool(true))
		}
		h, ok := w.host.(StorageAccessHost)
		return w.ResolvedPromise(Bool(ok && h.HasStorageAccess()))
	})
	d.PromiseMethod("requestStorageAccess", 0, func(c *Call) js.Value {
		if c.Doc() != w.doc || w.wk != nil || !w.fullyActive() {
			return w.RejectedPromise(DOMErr("InvalidStateError", "The document is not fully active."))
		}
		if w.effOrigin().IsOpaque() {
			return w.RejectedPromise(DOMErr("NotAllowedError", "requestStorageAccess: the document has an opaque origin."))
		}
		if w.storageAccessSameSite() {
			return w.ResolvedPromise(js.Undefined)
		}
		h, ok := w.host.(StorageAccessHost)
		if !ok {
			return w.RejectedPromise(DOMErr("NotAllowedError", "requestStorageAccess: not allowed."))
		}
		p, resolve, reject := w.rt.NewPromise()
		h.RequestStorageAccess(func(errName string) {
			if w.closed || !w.fullyActive() {
				return
			}
			if errName == "" {
				resolve(js.Undefined)
				return
			}
			reject(w.newDOMException(errName, "requestStorageAccess: "+storageAccessMessage(errName)))
		})
		return p.Value()
	})
}

func storageAccessMessage(name string) string {
	if name == "InvalidStateError" {
		return "the document is not fully active."
	}
	return "permission denied."
}
