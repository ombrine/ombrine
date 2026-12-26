package engine

import (
	"net/url"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/style"
	"browser/webapi"
)

const maxImportDepth = 5

// sheetLoad is a <link rel=stylesheet> or @import fetch.
type sheetLoad struct {
	link    *dom.Node       // for <link>
	imp     *css.ImportRule // for @import
	href    string
	fut     *future
	applied bool
	depth   int
	chain   []string           // @import: URLs of the importing sheets (cycle detection)
	cors    webapi.CORSSetting // crossorigin state when the fetch started
	prov    *fetchProv         // provenance of a CORS-mode fetch (nil: no-cors)
	sheet   *css.Stylesheet    // <link>: the applied sheet (nil until loaded or on error)
	media   string             // <link>: media attribute the sheet was last evaluated with
	// parsed is the sheet parsed from the response on the fetch worker
	// (parseSheetOffLoop), set before sl.fut completes; parsedOK tells it
	// was attempted (else applySheet parses on the loop)
	parsed   *css.Stylesheet
	parsedOK bool
	// <link>: whether the pending load blocks rendering / parser
	// scripts (sheetBlocking); decided when the load starts
	renderBlock, scriptBlock bool
	// provenance recorded when the response arrived (applySheet):
	// finalURL is the URL of the last redirect hop, clean reports that
	// the response was same-origin with the document's effective origin
	// across every hop (no-cors) or passed the CORS check (CORS mode)
	provKnown bool
	finalURL  string
	clean     bool
	// refPolicy is the response's Referrer-Policy header ("" = default
	// strict-origin-when-cross-origin), used for @import requests from this sheet.
	refPolicy string
	// integrity is the <link>'s SRI metadata when the fetch started (sri.go)
	integrity string
}

// maxSheetProv bounds the style sheet provenance records of a document;
// sheets beyond it have no record (cssRules access fails closed).
const maxSheetProv = 4096

// recordSheetProv records the provenance of sl's response and binds it
// to sheet, the object parsed from it.
func (ds *docState) recordSheetProv(sl *sheetLoad, sheet *css.Stylesheet) {
	if !sl.provKnown {
		sl.provKnown = true
		resp, err := sl.fut.resp, sl.fut.err
		switch {
		case err != nil || resp == nil:
			sl.clean = false
		case sl.prov != nil:
			sl.clean = sl.prov.tainting != secfetch.Opaque
		default:
			sl.clean = ds.noCORSClean(resp)
		}
		if resp != nil && resp.URL != nil {
			sl.finalURL = resp.URL.String()
		}
		if resp != nil && resp.Header != nil {
			sl.refPolicy = netload.ParseReferrerPolicy(strings.Join(resp.Header.Values("Referrer-Policy"), ","))
		}
	}
	if sheet == nil {
		return
	}
	if ds.sheetProv == nil {
		ds.sheetProv = map[*css.Stylesheet]*sheetLoad{}
	}
	if len(ds.sheetProv) < maxSheetProv {
		ds.sheetProv[sheet] = sl
	}
}

// styleSheetOriginClean reports the provenance recorded for a style
// sheet object parsed from a fetched response (<link> or @import). It
// depends only on the sheet object, never on its owner's current state.
func (ds *docState) styleSheetOriginClean(sheet *css.Stylesheet) (clean, known bool) {
	sl := ds.sheetProv[sheet]
	if sl == nil || !sl.provKnown {
		return false, false
	}
	return sl.clean, true
}

// linkChanged (re)starts loading a <link> element's stylesheet.
func (ds *docState) linkChanged(n *dom.Node) {
	if !n.IsConnected() {
		return
	}
	rel, _ := n.GetAttribute("rel")
	relL := strings.ToLower(rel)
	if hasToken(relL, "icon") || hasToken(relL, "shortcut") {
		return // favicons are not shown
	}
	ds.linkPreload(n, relL) // rel=preload / modulepreload (preloadlink.go)
	ds.linkHint(n, relL)    // rel=preconnect / dns-prefetch (hints.go)
	if !style.IsStylesheetLink(n) || n.HasAttribute("disabled") {
		if sl := ds.sheets[n]; sl != nil {
			delete(ds.sheets, n)
			ds.res.SetLinkedSheet(n, nil)
			if !sl.applied {
				sl.applied = true
				ds.removeBlocker()
			}
		}
		return
	}
	href := strings.TrimSpace(n.GetAttr("href"))
	if href == "" {
		return
	}
	u, err := netload.ResolveEncoding(ds.baseURL(), href, ds.doc.CharacterSet)
	if err != nil {
		ds.post("networking", func() { ds.fireSimple(n, "error") })
		return
	}
	cors := webapi.CrossOriginSetting(n)
	if old := ds.sheets[n]; old != nil {
		if old.href == u.String() && old.cors == cors {
			// same request: a media (or rel) change only re-evaluates the
			// sheet's media; it neither refetches nor reparses the sheet
			// nor fires load again (the async-CSS idiom
			// media=print onload="this.media='all'" used to loop forever)
			if old.applied {
				ds.updateLinkMedia(old)
			}
			return
		}
		if !old.applied {
			old.applied = true
			ds.removeBlocker()
		}
	}
	sl := &sheetLoad{link: n, href: u.String(), cors: cors, integrity: n.GetAttr("integrity")}
	sl.renderBlock, sl.scriptBlock = ds.sheetBlocking(n)
	prio := sheetPrio(ds, n)
	// style-src nonce (csp.go); the metadata selects a preload, which
	// may hand its own metadata to a sheet without one (sri.go)
	ds.takePreloadInteg()
	ds.withFetchCSP(cspReq{nonce: cspNonce(n), integrity: sl.integrity}, func() {
		defer ds.pushRefPolicy(elemRefPolicy(n))() // referrerpolicy (referrer.go)
		if cors != webapi.CORSNone {
			// <link crossorigin>: CORS request; a failed CORS check fails
			// the load (provenance decides CSSOM cssRules access)
			sl.prov = &fetchProv{}
			sl.fut = ds.parseSheetOffLoop(sl, ds.fetchCORSPrio(u, netload.DestStyle, cors, sl.prov, prio))
		} else {
			sl.fut = ds.parseSheetOffLoop(sl, ds.fetchSubPrio(u, netload.DestStyle, prio))
		}
	})
	if ti := ds.takePreloadInteg(); sl.integrity == "" && ti != "" {
		sl.integrity = ti // a preload's metadata, adopted (sri.go)
	}
	ds.sheets[n] = sl
	ds.addBlocker()
	ds.onDone(sl.fut, "networking", func() { ds.applySheet(sl) })
}

// sheetBlocking reports whether a <link rel=stylesheet> starting to load
// blocks rendering and parser-blocking scripts (HTML "implicitly
// potentially render-blocking", "contributes a script-blocking style
// sheet"): only links created by the document's parser do (or, for
// rendering, ones with blocking=render), and only when their media
// matches. Script-inserted sheets (SPA routes, consent and ad scripts),
// print sheets and the media=print onload async-CSS idiom block neither.
// Documents from the XML parser keep blocking on every sheet (it does not
// mark links as parser-created).
func (ds *docState) sheetBlocking(n *dom.Node) (render, script bool) {
	if m := linkMedia(n); m != "" && !ds.mediaMatches(m) {
		return false, false
	}
	parser := n.ParserInserted() || !ds.doc.IsHTML
	render = parser || hasToken(strings.ToLower(n.GetAttr("blocking")), "render")
	return render, parser
}

// sheetPrio is the fetch priority of a <link rel=stylesheet>: the
// lowest when its media does not match (a print sheet, the media=print
// async-CSS idiom), as in browsers, so it neither competes with the
// render-blocking sheets nor holds back images (fetch.go counts only
// higher-priority sheets as pending style sheets).
func sheetPrio(ds *docState, n *dom.Node) int {
	if m := linkMedia(n); m != "" && !ds.mediaMatches(m) {
		return prioLowest
	}
	return prioFor(netload.DestStyle)
}

// linkMedia returns a <link>'s media attribute, trimmed ("" when absent:
// the sheet applies to all media).
func linkMedia(n *dom.Node) string {
	m, _ := n.GetAttribute("media")
	return strings.TrimSpace(m)
}

// updateLinkMedia re-evaluates an applied <link> sheet against its
// current media attribute (added, changed or removed) in place: the sheet
// keeps its identity, CSSOM edits and load state.
func (ds *docState) updateLinkMedia(sl *sheetLoad) {
	if sl.link == nil || sl.sheet == nil {
		return
	}
	m := linkMedia(sl.link)
	if m == sl.media {
		return
	}
	sl.media = m
	sl.sheet.Media = nil
	if m != "" {
		sl.sheet.Media = css.ParseMediaQueryList(m)
	}
	ds.res.SetLinkedSheet(sl.link, sl.sheet)
	ds.sheetsChanged()
}

// parseSheetOffLoop returns a future that completes like fut once the
// response's sheet was decoded and parsed on a worker goroutine (into
// sl.parsed), so the event loop only installs it (applySheet, still in
// the order the loads complete and the parser asks for them). The
// environment encoding is the document's when the fetch starts. Parsing
// is pure (css.ParseStylesheet shares no mutable state) and bounded by
// the parser's own limits; a panic leaves the parse to applySheet.
func (ds *docState) parseSheetOffLoop(sl *sheetLoad, fut *future) *future {
	env := ds.doc.CharacterSet
	return ds.decodeAfter(fut, func(f *future) {
		resp := f.resp
		if f.err != nil || resp == nil || !resp.OK() {
			return
		}
		if resp.NoSniff && responseMIME(resp) != "text/css" {
			return // refused by the strict MIME check: don't bother
		}
		defer func() {
			if recover() != nil {
				sl.parsed, sl.parsedOK = nil, false
			}
		}()
		src, derr := netload.DecodeCSS(resp.Body, resp.Charset, env)
		if derr != nil {
			src = netload.DecodeUTF8(resp.Body)
		}
		sl.parsed = css.ParseStylesheet(src, resp.URL.String(), css.OriginAuthor)
		sl.parsedOK = true
	})
}

// applySheet installs a fetched sheet (parsed on the fetch worker, or
// here) in the resolver. It is idempotent (the parser-blocking path may
// apply it before the task).
func (ds *docState) applySheet(sl *sheetLoad) {
	if sl.applied || ds.unloaded {
		return
	}
	sl.applied = true
	defer ds.removeBlocker()
	// once applied, the load is asked for its provenance only
	// (sheetOriginClean), never for the bytes: a <link> stays in
	// ds.sheets while it is in the document, and the raw body of every
	// style sheet stayed alive with it
	defer func() { sl.fut = sl.fut.withoutBody() }()
	resp, err := sl.fut.resp, sl.fut.err
	var sheet *css.Stylesheet
	mimeOK := true
	if err == nil && resp != nil && sl.integrity != "" && !ds.sriAllowed(sl.integrity, resp, sl.prov) {
		mimeOK = false // Subresource Integrity (sri.go): blocked, fires error
	}
	if err == nil && resp != nil && resp.OK() && mimeOK {
		// strict MIME type checking (mimecheck.go): a non-CSS response,
		// cross-origin or under nosniff, is a load failure
		var mime string
		if mimeOK, mime = ds.sheetMIMEAllowed(resp); !mimeOK {
			ds.p.console("error", "Refused to apply style from '"+redactURL(resp.URL)+"' because its MIME type ('"+mime+"') is not a supported stylesheet MIME type, and strict MIME checking is enabled.")
		}
	}
	if err == nil && resp != nil && resp.OK() && mimeOK {
		ds.accountBytes(resp)
		if sl.parsedOK {
			sheet = sl.parsed
		} else {
			// environment encoding: the document's (css-syntax "decode")
			src, derr := netload.DecodeCSS(resp.Body, resp.Charset, ds.doc.CharacterSet)
			if derr != nil {
				src = netload.DecodeUTF8(resp.Body)
			}
			sheet = css.ParseStylesheet(src, resp.URL.String(), css.OriginAuthor)
		}
		sl.parsed = nil
	}
	if sheet == nil && sl.imp != nil {
		sheet = css.ParseStylesheet("", sl.href, css.OriginAuthor)
	}
	ds.recordSheetProv(sl, sheet)
	if sl.link != nil {
		if ds.sheets[sl.link] != sl {
			return // superseded
		}
		// the cached layout is invalidated before load/error fires, so
		// the handlers observe the new sheet set
		if sheet == nil {
			// as in Chromium, a failed load still gives the link an empty
			// sheet (link.sheet non-null, no rules) and fires error. After
			// a network error or an error status the sheet is origin-dirty
			// (cssRules throws); a response refused by the MIME or
			// integrity check keeps its own provenance
			sheet = css.ParseStylesheet("", sl.href, css.OriginAuthor)
			if err != nil || resp == nil || !resp.OK() {
				sl.clean = false
			}
			ds.recordSheetProv(sl, sheet)
			if m := linkMedia(sl.link); m != "" {
				sheet.Media = css.ParseMediaQueryList(m)
			}
			sl.sheet = sheet
			ds.res.SetLinkedSheet(sl.link, sheet)
			ds.sheetsChanged()
			ds.fireSimple(sl.link, "error")
			return
		}
		sl.media = linkMedia(sl.link)
		if sl.media != "" {
			sheet.Media = css.ParseMediaQueryList(sl.media)
		}
		sl.sheet = sheet
		ds.res.SetLinkedSheet(sl.link, sheet)
		ds.loadImportsFrom(sheet, sl.depth+1, []string{sl.href}, sl.finalURL, sl.refPolicy, true)
		ds.sheetsChanged()
		ds.fireSimple(sl.link, "load")
		return
	} else if sl.imp != nil {
		sl.imp.Sheet = sheet
		ds.loadImportsFrom(sheet, sl.depth+1, append(sl.chain[:len(sl.chain):len(sl.chain)], sl.href), sl.finalURL, sl.refPolicy, true)
		ds.res.Engine.Invalidate()
		ds.res.Invalidate()
	}
	ds.sheetsChanged()
}

// loadImports starts fetches for a sheet's @import rules. chain lists the
// URLs of sheet and the sheets importing it (sheet.BaseURL is added): as in
// Chromium, an @import of a URL already on the chain is a cycle and is not
// loaded (a sheet importing itself k times used to cost k+k^2+...+k^5
// fetches and parses).
func (ds *docState) loadImports(sheet *css.Stylesheet, depth int, chain []string) {
	if sl := ds.sheetProv[sheet]; sl != nil {
		ds.loadImportsFrom(sheet, depth, chain, sl.finalURL, sl.refPolicy, true)
		return
	}
	ds.loadImportsFrom(sheet, depth, chain, "", "", false)
}

func (ds *docState) loadImportsFrom(sheet *css.Stylesheet, depth int, chain []string, refRaw, refPol string, hasRef bool) {
	if sheet == nil || depth > maxImportDepth {
		return
	}
	if sheet.BaseURL != "" {
		chain = append(chain[:len(chain):len(chain)], sheet.BaseURL)
	}
	var refU *url.URL
	if hasRef {
		raw := refRaw
		if raw == "" {
			raw = sheet.BaseURL
		}
		if raw != "" {
			if pu, err := netload.ParseURL(raw); err == nil && (strings.EqualFold(pu.Scheme, "http") || strings.EqualFold(pu.Scheme, "https")) {
				refU = pu
			}
		}
		if refU != nil {
			defer ds.pushRefSource(refU, refPol)()
		}
	}
	for _, imp := range sheet.Imports {
		if imp == nil || imp.Sheet != nil || ds.imports[imp] != nil || imp.URL == "" {
			continue
		}
		u, err := netload.Resolve(ds.baseURL(), imp.URL)
		if err != nil {
			continue
		}
		if importCycle(u, chain) {
			continue
		}
		sl := &sheetLoad{imp: imp, href: u.String(), depth: depth, chain: chain}
		sl.fut = ds.parseSheetOffLoop(sl, ds.fetchSub(u, netload.DestStyle))
		ds.imports[imp] = sl
		ds.addBlocker()
		ds.onDone(sl.fut, "networking", func() { ds.applySheet(sl) })
	}
}

// importCycle reports whether u (ignoring its fragment) is on chain.
func importCycle(u *url.URL, chain []string) bool {
	c := *u
	c.Fragment, c.RawFragment = "", ""
	want := c.String()
	for _, s := range chain {
		if s == want {
			return true
		}
		if p, err := netload.ParseURL(s); err == nil {
			p.Fragment, p.RawFragment = "", ""
			if p.String() == want {
				return true
			}
		}
	}
	return false
}

// styleChanged schedules a scan of <style> sheets for @import and
// @font-face rules.
func (ds *docState) styleChanged() {
	if ds.importScan {
		return
	}
	ds.importScan = true
	ds.post("dom-manipulation", func() {
		ds.importScan = false
		for _, s := range ds.res.Sheets() {
			ds.loadImports(s, 1, nil)
		}
		ds.sheetsChanged()
	})
}

// sheetsChanged is called whenever the set of sheets changed.
func (ds *docState) sheetsChanged() {
	ds.p.dirty = true
	// sheetGen is part of the layout cache key: the next layout reuses
	// the subtrees of the current tree whose styles did not change (the
	// resolver restyles only what added or removed sheets can affect)
	ds.sheetGen++
	if ds.fontScan {
		return
	}
	ds.fontScan = true
	ds.post("rendering", func() {
		ds.fontScan = false
		ds.loadFonts()
	})
}

// loadFonts registers the document's @font-face rules with its font
// database; faces load lazily when text needs them (webfonts.go).
func (ds *docState) loadFonts() {
	ds.res.Sheets() // syncs the engine's sheets
	ds.syncFontFaces()
}
