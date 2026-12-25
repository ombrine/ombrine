package engine

import (
	"net/url"
	"sync"

	"browser/netload"
)

// Storage Access API (webapi/storageaccess.go): an embedded document of
// another site asks for its unpartitioned cookies. The rules (Firefox's
// and the specification's, simplified):
//
//   - top-level and same-site documents always have access (webapi),
//     except a same-site frame under a cross-site frame (A->B->A);
//   - opaque origins, sandboxed frames and documents that are not a
//     secure context (with every ancestor) never get it (the
//     allow-storage-access-by-user-activation token is not supported);
//   - access the jar already gives (a grant, a top-level site exception,
//     third-party cookies allowed) resolves at once;
//   - a remembered refusal rejects without a prompt (for its 30 days);
//   - otherwise the request needs transient activation, which it
//     consumes, and the user is asked through Config.OnPermissionRequest
//     (PermissionRequest.StorageAccess); a nil hook denies. One prompt
//     per page at a time. Allow and Block are remembered for the
//     (top-level site, embedded site) pair (profile.SetStorageAccess);
//     dismissing the prompt remembers nothing.
//
// A document that goes away withdraws its prompt (storageAccessDocGone).

// storageAccessState is a page's pending Storage Access prompt.
type storageAccessState struct {
	pending    *saPrompt
	nextID     uint64
	dismissals map[string]int // (topSite + "\x00" + site) -> consecutive dismissals
}

const (
	maxStorageAccessDismissals = 3
	maxStorageAccessTracked    = 64
)

type saPrompt struct {
	ds        *docState
	top, site string
	cancel    chan struct{}
	done      func(errName string)
	over      bool
}

func (sp *saPrompt) finish(errName string) {
	if sp.over {
		return
	}
	sp.over = true
	close(sp.cancel)
	sp.done(errName)
}

// storageAccessIDBase keeps storage access prompt IDs apart from the
// capture prompts' (PermissionRequest.ID).
const storageAccessIDBase = 1 << 62

// storageAccessURLs returns the URLs of the document's origin and of its
// top-level document's origin (nil if opaque).
func (ds *docState) storageAccessURLs() (own, top *url.URL) {
	if ds.org.IsOpaque() {
		return nil, nil
	}
	t := ds.top()
	if t == nil || t.org.IsOpaque() {
		return nil, nil
	}
	own, _ = url.Parse(ds.org.Serialize())
	top, _ = url.Parse(t.org.Serialize())
	return own, top
}

func (ds *docState) cookieJar() *netload.CookieJar {
	if ds.p.loader == nil {
		return nil
	}
	j, _ := ds.p.loader.Jar.(*netload.CookieJar)
	return j
}

// storageAccessEligible reports whether ds may use the Storage Access
// API at all: an embedded document of another site than the top-level
// one, in a secure context, not sandboxed, not under a cross-site frame
// while same-site with the top (isolation.go).
func (ds *docState) storageAccessEligible() bool {
	own, top := ds.storageAccessURLs()
	return own != nil && top != nil && ds.parent != nil && !ds.sandbox.on && !ds.unloaded &&
		ds.isSecureContext() && !ds.sameSiteFrameUnderCrossSite()
}

// storageAccessSites returns the schemeful sites of ds's top-level
// document and of ds ("https://example.com"), the keys of remembered
// decisions; "" when not eligible or same-site.
func (ds *docState) storageAccessSites() (topSite, site string) {
	if !ds.storageAccessEligible() {
		return "", ""
	}
	own, top := ds.storageAccessURLs()
	topSite, site = netload.CookiePartitionKey(top), netload.CookiePartitionKey(own)
	if topSite == "" || site == "" || topSite == site {
		return "", ""
	}
	return topSite, site
}

// HasStorageAccess implements webapi.StorageAccessHost.
func (h webHost) HasStorageAccess() bool {
	ds := h.ds
	if !ds.storageAccessEligible() {
		return false
	}
	own, top := ds.storageAccessURLs()
	j := ds.cookieJar()
	return j != nil && j.ThirdPartyMode(own, top) == netload.ThirdPartyCookiesAllow
}

// StorageAccessState implements webapi.StorageAccessHost.
func (h webHost) StorageAccessState() string {
	if h.HasStorageAccess() {
		return "granted"
	}
	ds := h.ds
	topSite, site := ds.storageAccessSites()
	prof := ds.p.cfg.Profile
	if topSite == "" || prof == nil {
		return "denied"
	}
	if dec, ok := prof.StorageAccess(topSite, site); dec && !ok {
		return "denied"
	}
	return "prompt"
}

// RequestStorageAccess implements webapi.StorageAccessHost.
func (h webHost) RequestStorageAccess(done func(errName string)) {
	ds := h.ds
	p := ds.p
	deny := func() { done("NotAllowedError") }
	// eligibility first: no grant or site exception lets an insecure,
	// sandboxed or A->B->A document resolve
	topSite, site := ds.storageAccessSites()
	prof := p.cfg.Profile
	if topSite == "" || prof == nil {
		deny()
		return
	}
	if h.HasStorageAccess() {
		done("")
		return
	}
	if dec, ok := prof.StorageAccess(topSite, site); dec {
		if ok {
			done("") // granted (the jar's policy is evaluated per request)
		} else {
			deny()
		}
		return
	}
	if p.hidden || p.sa.dismissals[topSite+"\x00"+site] >= maxStorageAccessDismissals {
		deny()
		return
	}
	if !ds.consumeActivation() || p.sa.pending != nil || p.cfg.OnPermissionRequest == nil {
		deny()
		return
	}
	p.sa.nextID++
	sp := &saPrompt{ds: ds, top: topSite, site: site, cancel: make(chan struct{}), done: done}
	p.sa.pending = sp
	req := PermissionRequest{
		ID:            storageAccessIDBase + p.sa.nextID,
		Origin:        ds.org.Serialize(),
		TopOrigin:     ds.topOrigin(),
		StorageAccess: true, // Block and Allow, both remembered (no "Allow always")
		Cancel:        sp.cancel,
	}
	var once sync.Once
	decide := func(d PermissionDecision) {
		once.Do(func() { p.post("permission", func() { p.storageAccessDecided(sp, d) }) })
	}
	hook := p.cfg.OnPermissionRequest
	p.safely("storage access prompt", func() { hook(req, decide) })
}

// storageAccessDecided applies the user's answer on the page loop.
func (p *Page) storageAccessDecided(sp *saPrompt, d PermissionDecision) {
	if sp.over {
		return
	}
	if p.sa.pending == sp {
		p.sa.pending = nil
	}
	key := sp.top + "\x00" + sp.site
	if d.Dismissed {
		if p.sa.dismissals == nil {
			p.sa.dismissals = map[string]int{}
		}
		if _, ok := p.sa.dismissals[key]; ok || len(p.sa.dismissals) < maxStorageAccessTracked {
			p.sa.dismissals[key]++
		}
	} else {
		delete(p.sa.dismissals, key)
	}
	if prof := p.cfg.Profile; prof != nil && !d.Dismissed {
		prof.SetStorageAccess(sp.top, sp.site, d.Allow)
	}
	if d.Allow {
		sp.finish("")
		return
	}
	sp.finish("NotAllowedError")
}

// storageAccessDocGone withdraws ds's prompt (doc.go destroy).
func (p *Page) storageAccessDocGone(ds *docState) {
	if sp := p.sa.pending; sp != nil && sp.ds == ds {
		p.sa.pending = nil
		sp.over = true
		close(sp.cancel)
	}
}
