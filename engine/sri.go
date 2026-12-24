package engine

import (
	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/webapi"
)

// Subresource Integrity (W3C SRI) for the elements the engine fetches:
// <script src> (classic and module; a module script without an
// integrity attribute takes the import map's "integrity" entry for its
// URL), <link rel=stylesheet>, <link rel=preload> and <link
// rel=modulepreload> (checked by webapi's module map). The metadata is
// captured when the fetch starts; the check runs on the complete
// response before the resource is used. A response that cannot be
// checked (opaque: a cross-origin no-cors fetch, or a no-cors redirect
// chain leaving the document's origin) fails whenever the metadata has a
// valid hash, as in Chromium. A failure blocks the resource, fires error
// at the element and logs Chromium's console error. The parser and the
// check are csp.CheckIntegrity (internal/csp/integrity.go); fetch() and
// webapi's own script fetches are checked in webapi (webapi/sri.go).

// sriAllowed runs the SRI check of a fetched subresource of ds. integrity
// is the metadata captured when the fetch started, prov the provenance of
// a CORS-mode fetch (nil: no-cors, judged from the redirect chain).
// It logs the parse errors and the failure; false means blocked.
func (ds *docState) sriAllowed(integrity string, resp *netload.Response, prov *fetchProv) bool {
	if integrity == "" || resp == nil {
		return true
	}
	eligible := false
	if prov != nil {
		eligible = prov.tainting != secfetch.Opaque
	} else {
		eligible = ds.noCORSClean(resp)
	}
	r := csp.CheckIntegrity(integrity, resp.Body, eligible, redactURL(resp.URL))
	for _, m := range r.Warnings {
		ds.p.console("error", m)
	}
	if r.Error != "" {
		ds.p.console("error", r.Error)
	}
	return r.OK
}

// moduleIntegrityHost is implemented by script windows with import maps
// (webapi.Window.ModuleIntegrity).
type moduleIntegrityHost interface {
	ModuleIntegrity(url string) string
}

// moduleIntegrity returns the integrity metadata the document's import
// maps give module URL u ("" if none).
func (ds *docState) moduleIntegrity(u string) string {
	if mi, ok := ds.win.(moduleIntegrityHost); ok {
		return mi.ModuleIntegrity(u)
	}
	return ""
}

// modulePreloaderSRI is implemented by script windows whose
// modulepreload takes the link's integrity metadata
// (webapi.Window.PreloadModuleIntegrity).
type modulePreloaderSRI interface {
	PreloadModuleIntegrity(url, integrity string, done func(ok bool))
}

// sriPassed runs the SRI check of an external script's response once
// (the module graph start and execFetched both ask).
func (ds *docState) sriPassed(ps *pendingScript) bool {
	if ps.integrity == "" || ps.fut == nil {
		return true
	}
	if !ps.sriDone {
		ps.sriDone = true
		ps.sriOK = ds.sriAllowed(ps.integrity, ps.fut.resp, ps.prov)
	}
	return ps.sriOK
}

// sriProv is the provenance sriAllowed needs for a fetch whose own
// provenance is not at hand: a CORS-mode fetch that succeeded passed
// the CORS check (secfetch fails it otherwise), so it is eligible; nil
// for no-cors (judged from the redirect chain).
func sriProv(cors webapi.CORSSetting) *fetchProv {
	if cors == webapi.CORSNone {
		return nil
	}
	return &fetchProv{tainting: secfetch.CORSOK}
}

// moduleGraphResultFetcher is implemented by script windows whose module
// graph prefetch reports whether every module was fetched
// (webapi.Window.PrefetchModuleGraphResult).
type moduleGraphResultFetcher interface {
	PrefetchModuleGraphResult(url, src string, done func(ok bool))
}

// moduleGraphFailed reports a module script whose graph failed to fetch
// (a failed import: network, MIME, CSP or an import map integrity
// mismatch) and fires error at it: HTML gives such a script a null
// result, so it does not run and nothing is reported as an exception.
func (ds *docState) moduleGraphFailed(ps *pendingScript) bool {
	if !ps.module || !ps.graphFailed {
		return false
	}
	ds.fireSimple(ps.el, "error")
	return true
}

// preloadSRIOK decides whether a consumer whose integrity metadata is
// integ may take preload f (as Chromium, WPT
// preload/subresource-integrity.html): a consumer with metadata only a
// preload fetched for the same metadata (else it fetches anew); a
// consumer without metadata any preload, adopting the preload's
// metadata (takePreloadInteg) so that it fails when the preload failed
// its check. Call it last in the reuse condition: it records the
// adoption.
func (ds *docState) preloadSRIOK(f *future, integ string) bool {
	if integ != "" {
		return f.sriInteg == integ || csp.ParseIntegrity(f.sriInteg).Canonical() == csp.ParseIntegrity(integ).Canonical()
	}
	ds.preloadTakenInteg = f.sriInteg
	return true
}

// takePreloadInteg returns (and clears) the metadata the last consumer
// without metadata adopted from a preload. Consumers clear it before
// their fetch and read it after.
func (ds *docState) takePreloadInteg() string {
	s := ds.preloadTakenInteg
	ds.preloadTakenInteg = ""
	return s
}
