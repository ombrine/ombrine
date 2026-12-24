package engine

import (
	"strings"

	"browser/dom"
	"browser/netload"
	"browser/webapi"
)

// <link rel=preload> and <link rel=modulepreload> elements (HTML "link
// type preload", "link type modulepreload"), parser- or script-inserted.
//
// rel=preload fetches its href for the destination named by as (style,
// script, font, image, fetch) when the type and media attributes allow
// it, into the document's preload cache (scripts.go startPreload), where
// the later consumer of the same URL, destination and CORS mode finds
// it; the element fires load when the response is OK, error otherwise.
// An unknown as value, an unsupported type or non-matching media fetch
// nothing and fire nothing, as in browsers. React 19 holds a transition
// commit until the preload of a precedence stylesheet fires load or
// error, so Next.js client navigations depend on it.
//
// rel=modulepreload fetches the module into the window's module map
// (webapi PreloadModule: CORS, strict MIME check, as LoadModule fetches
// it) and fires load or error.
//
// The fetch delays the load event. integrity is checked (sri.go): a
// failed check fires error (modulepreload: webapi's module map checks it,
// with the import map's entry when the link has no integrity).

// linkPreloadState is the request a link element last started.
type linkPreloadState struct {
	key string // rel kind, destination, URL and CORS mode
}

// linkPreload handles a connected <link> whose rel has preload or
// modulepreload; it reports whether it did (the caller then ignores the
// link otherwise unless it is also a stylesheet).
func (ds *docState) linkPreload(n *dom.Node, relL string) {
	module := hasToken(relL, "modulepreload")
	if !module && !hasToken(relL, "preload") {
		return
	}
	href := strings.TrimSpace(n.GetAttr("href"))
	if href == "" {
		return
	}
	as := strings.ToLower(strings.TrimSpace(n.GetAttr("as")))
	typ, hasType := n.GetAttribute("type")
	var dest netload.Destination
	cors := webapi.CrossOriginSetting(n)
	if module {
		// modulepreload: as defaults to script; only script-like
		// destinations are module destinations
		if as != "" && as != "script" {
			return
		}
		dest = netload.DestScript
	} else {
		switch as {
		case "style":
			dest = netload.DestStyle
			if hasType && strings.TrimSpace(typ) != "" && !strings.EqualFold(strings.TrimSpace(typ), "text/css") {
				return
			}
		case "script":
			dest = netload.DestScript
			if hasType && !isJSType(typ) {
				return
			}
		case "image":
			dest = netload.DestImage
			if hasType && !imageTypeSupported(typ) || ds.imagesBlocked() {
				return // images off: no fetch (sitesettings.go)
			}
		case "font":
			dest = netload.DestFont
			if hasType && !fontTypeSupported(typ) {
				return
			}
			cors = webapi.CORSAnonymous // fonts are always fetched in CORS mode (webfonts.go)
		case "fetch":
			dest = netload.DestEmpty
		default:
			return // not a valid destination: no fetch, no event
		}
	}
	if m := strings.TrimSpace(n.GetAttr("media")); m != "" && !ds.mediaMatches(m) {
		return
	}
	u, err := netload.ResolveEncoding(ds.baseURL(), href, ds.doc.CharacterSet)
	if err != nil {
		ds.post("networking", func() { ds.fireSimple(n, "error") })
		return
	}
	kind := "p"
	if module {
		kind = "m"
	}
	key := kind + string(rune('0'+int(cors))) + dest.String() + " " + u.String()
	if ds.linkPreloads == nil {
		ds.linkPreloads = map[*dom.Node]linkPreloadState{}
	}
	if old, ok := ds.linkPreloads[n]; ok && old.key == key {
		return // same request: not fetched again
	}
	ds.linkPreloads[n] = linkPreloadState{key: key}
	fire := func(ok bool) {
		if cur, had := ds.linkPreloads[n]; had && cur.key == key && n.IsConnected() {
			if ok {
				ds.fireSimple(n, "load")
			} else {
				ds.fireSimple(n, "error")
			}
		}
		ds.removeBlocker()
	}
	ds.addBlocker()
	if module {
		mg, ok := ds.win.(moduleGraphFetcher)
		// CSP script-src-elem with the link's nonce, silently like other
		// preloads (csp.go); webapi's PreloadModule skips blocked modules
		// without reporting
		ri := cspReq{nonce: cspNonce(n), integrity: n.GetAttr("integrity"), speculative: true}
		if !ok || subresourceAllowed(ds.policyURL(), u) != nil || !ds.scriptURLAdmitted(u) || // first-party only (sitesettings.go)
			!ds.cspPrecheck(netload.DestScript, u, &ri) {
			ds.post("networking", func() { fire(false) })
			return
		}
		if mp, ok := ds.win.(modulePreloaderSRI); ok {
			// SRI (sri.go): "" takes the import map's entry; an empty
			// attribute is passed as " " (no metadata, no fallback)
			integ := n.GetAttr("integrity")
			if integ == "" && n.HasAttribute("integrity") {
				integ = " "
			}
			mp.PreloadModuleIntegrity(u.String(), integ, fire)
		} else {
			mg.PreloadModule(u.String(), fire)
		}
		return
	}
	// Subresource Integrity (sri.go): the metadata is kept with the
	// preload for its consumers
	integ := n.GetAttr("integrity")
	var fut *future // with the link's referrerpolicy (referrer.go)
	ds.withRefPolicy(elemRefPolicy(n), func() {
		ds.withFetchCSP(cspReq{integrity: integ, speculative: true}, func() { fut = ds.preloadFuture(u, dest, cors) })
	})
	ds.onDone(fut, "networking", func() {
		fire(fut.err == nil && fut.resp != nil && fut.resp.OK() && ds.sriAllowed(integ, fut.resp, sriProv(cors)))
	})
}

// preloadFuture starts (or finds) the speculative fetch of u for dest in
// the preload cache and returns its future without taking it: the
// consumer still finds it there.
func (ds *docState) preloadFuture(u interface{ String() string }, dest netload.Destination, cors webapi.CORSSetting) *future {
	pu, err := netload.ParseURL(u.String())
	if err != nil {
		f := newFuture(u.String())
		f.resolve(nil, err)
		return f
	}
	if err := subresourceAllowed(ds.policyURL(), pu); err != nil {
		f := newFuture(u.String())
		f.resolve(nil, err)
		return f
	}
	ds.startPreload(pu, dest, cors, prioFor(dest), "")
	key := preloadKey{dest, preloadKeyURL(pu)}
	if cors != webapi.CORSNone {
		if pre := ds.corsPreloads[corsPreloadKey{key, corsCred(cors)}]; pre != nil {
			ds.markLinkPreload(pre.fut)
			return pre.fut
		}
	} else if f := ds.preloads[key]; f != nil {
		ds.markLinkPreload(f)
		return f
	}
	// the consumer already took the speculative fetch (or the limits
	// were reached): an ordinary fetch, which the HTTP cache serves
	if cors != webapi.CORSNone {
		return ds.fetchCORSPrio(pu, dest, cors, &fetchProv{}, prioFor(dest))
	}
	return ds.fetchSubPrio(pu, dest, prioFor(dest))
}
