package engine

import (
	"context"
	"net/url"
	"strings"

	"browser/dom"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/webapi"
)

// Subresource fetch policy (see SECURITY.md, "Resource provenance").
//
// No-cors subresources (classic scripts, images and style sheets without
// crossorigin) are fetched by fetchSub; whether their bytes are
// CORS-same-origin with the document is derived afterwards from the
// response's whole redirect chain (noCORSClean). Module scripts and
// elements with a crossorigin attribute are fetched in CORS mode through
// secfetch (fetchCORS), with the document's effective origin as the
// request origin; the recorded tainting is their provenance. The CORS
// mode is taken from the element when the fetch starts and never
// re-derived from later attribute values.

// fetchProv is the provenance of a CORS-mode fetch, written on the worker
// goroutine before the future resolves.
type fetchProv struct {
	tainting secfetch.Tainting
}

// fetchCORS fetches a subresource of ds in CORS mode. cred selects the
// credentials mode: use-credentials → include, otherwise same-origin
// (module scripts without crossorigin use anonymous).
func (ds *docState) fetchCORS(u *url.URL, dest netload.Destination, cred webapi.CORSSetting, prov *fetchProv) *future {
	return ds.fetchCORSPrio(u, dest, cred, prov, prioFor(dest))
}

// fetchCORSPrio is fetchCORS with a scheduling priority (fetch.go).
func (ds *docState) fetchCORSPrio(u *url.URL, dest netload.Destination, cred webapi.CORSSetting, prov *fetchProv, prio int) *future {
	return ds.fetchCORSPolicy(u, dest, cred, prov, prio, "")
}

// fetchCORSPolicy is fetchCORSPrio with a referrer policy ("" for the
// default; the preload scanner passes the element's).
func (ds *docState) fetchCORSPolicy(u *url.URL, dest netload.Destination, cred webapi.CORSSetting, prov *fetchProv, prio int, refPolicy string) *future {
	ri := ds.takeCSPReq()
	if !ds.cspPrecheck(dest, u, &ri) { // Content Security Policy (csp.go)
		return cspBlockedFuture(u)
	}
	if f := ds.takeCORSPreload(u, dest, cred, prov, ri.integrity); f != nil {
		return f
	}
	key := u.String()
	if ds.resCount >= maxResourcesPerDoc || ds.resBytes >= maxBytesPerDoc {
		f := newFuture(key)
		f.resolve(nil, errResourceLimit)
		return f
	}
	if err := subresourceAllowed(ds.policyURL(), u); err != nil {
		f := newFuture(key)
		f.resolve(nil, err)
		ds.p.console("error", err.Error()+": "+redactURL(u))
		return f
	}
	if dest == netload.DestScript && !ds.scriptURLAdmitted(u) { // scripts off, or first-party only (sitesettings.go)
		f := newFuture(key)
		f.resolve(nil, &netload.BlockedError{URL: u})
		return f
	}
	ds.resCount++
	req := secfetch.Request{URL: u, Dest: dest, Mode: secfetch.CORS, Origin: ds.org,
		Initiator: ds.url, TopLevel: ds.top().url, InitiatorAddressSpace: ds.addrSpace, ReferrerPolicy: ds.reqRefPolicy(refPolicy),
		Referrer: ds.refURL(), NoReferrer: ds.refNone(), // referrer.go
		CrossSiteAncestor: ds.crossSiteAncestor()}
	if cred == webapi.CORSUseCredentials {
		req.Credentials = secfetch.CredInclude
	}
	loader := ds.p.loader
	warn := ds.mixedContentObserver(u, dest)
	f := ds.trackRes(ds.p.fetch.startFunc(ds.cspFetchCtx(ri), u, dest, prio, func(ctx context.Context) (*netload.Response, error) {
		req := req
		cspSecfetch(ctx, &req) // upgrade-insecure-requests, redirect checks (csp.go)
		if dest == netload.DestScript {
			if ds := cspDocOf(ctx); ds != nil && ds.fpOnly {
				req.CheckRedirect = chainRedirectCheck(req.CheckRedirect, ds.fpScriptRedirectHook())
			}
		}
		r, err := secfetch.Fetch(ctx, loader, req)
		if err != nil {
			warn(err)
			return nil, err
		}
		prov.tainting = r.Tainting
		return r.Response, nil
	}, nil), dest, true)
	f.refPol = req.ReferrerPolicy // (preloadRefOK)
	return f
}

// noCORSClean reports whether a no-cors response is CORS-same-origin with
// ds: every URL of its redirect chain is same-origin with the document's
// effective origin (data: URLs count as same-origin). A document with an
// opaque origin has no clean cross-document responses.
func (ds *docState) noCORSClean(resp *netload.Response) bool {
	if resp == nil || resp.URL == nil {
		return false
	}
	list := resp.URLList
	if len(list) == 0 {
		list = []*url.URL{resp.URL}
	}
	for _, u := range list {
		if strings.EqualFold(u.Scheme, "data") {
			continue
		}
		if !origin.SameOriginURL(ds.org, u) {
			return false
		}
	}
	return true
}

// imageKey is the image cache key of url fetched with CORS setting mode:
// a CORS-mode load never shares an entry with a no-cors load of the same
// URL.
func imageKey(u string, mode webapi.CORSSetting) string {
	switch mode {
	case webapi.CORSAnonymous:
		return "cors-anonymous " + u
	case webapi.CORSUseCredentials:
		return "cors-credentials " + u
	}
	return u
}

// imageOriginClean reports the recorded provenance of n's current image.
func (ds *docState) imageOriginClean(n *dom.Node) (clean, known bool) {
	key, ok := ds.imgCurrent(n)
	if !ok || key == "" {
		return false, false
	}
	e := ds.images[key]
	if e == nil || e.state != imgOK {
		return false, false
	}
	return e.clean, true
}

// sheetOriginClean reports the recorded provenance of a <link>'s style
// sheet.
func (ds *docState) sheetOriginClean(link *dom.Node) (clean, known bool) {
	sl := ds.sheets[link]
	if sl == nil || sl.fut == nil || !sl.fut.ready() {
		return false, false
	}
	if sl.fut.err != nil || sl.fut.resp == nil {
		return false, true
	}
	if sl.prov != nil {
		return sl.prov.tainting != secfetch.Opaque, true
	}
	return ds.noCORSClean(sl.fut.resp), true
}
