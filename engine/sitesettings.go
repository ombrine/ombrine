package engine

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// Per-site content settings (profile.PrefStore): JavaScript and images
// can be turned off globally or per site. Like Chromium's JavaScript
// content setting, the setting of the top-level document's site applies
// to the whole page: its frames (third-party ones included), the scripts
// it loads from other sites, its workers and service workers (a document
// without scripting gets no realm) and its event handler attributes and
// javascript: URLs. Config.SiteJSTier (or the two-state
// Config.SiteJavaScript) lets the UI override the profile for one tab (a
// temporary choice). Without a profile, scripting follows
// Config.ScriptingEnabled and images load.
//
// JavaScript has three trust tiers (profile.JSTier): blocked, allowed,
// and between them "first-party only". With first-party only the page's
// own scripts run: inline scripts, event handler attributes, javascript:
// URLs, data: script URLs (written by the page itself), and scripts whose
// URL is on the top-level page's site (profile.SiteKey, the eTLD+1:
// www.example.com and static.example.com are the same site; blob: URLs
// count as their creator's origin, file: pages trust file: scripts).
// Refused:
//   - <script src> on another site: not fetched (the element gets an
//     error event, as for a request the content blocker refuses), and
//     neither are preloads of such scripts (link preload/modulepreload,
//     the preload scanner);
//   - a same-site script URL that redirected to another site: refused
//     before the third-party host is contacted (fpScriptRedirectHook, with
//     scriptResponseAdmitted as defence in depth);
//   - every script of a third-party frame (a frame whose document is on
//     another site; about:blank, srcdoc and data: frames take their
//     creator's site): the frame gets no realm, as with scripts blocked,
//     and its <noscript> content shows;
//   - the window's own script fetches on another site (module imports,
//     dynamic import(), import maps, workers' importScripts, audio
//     worklet modules, scripts document.write inserts after
//     document.open): refused before the fetch, or after it when a
//     redirect hop leaves the site (webapi.Options.ScriptURLAllowed,
//     scriptURLGate), and a redirected module's imports are not fetched;
//   - with the content blocker installed (the GUI), every script fetch
//     hop on another site is also refused before anything is dialled
//     (contentblock.Page.LimitScripts; the window's requests carry the
//     document's blocker page, webapi_glue.go).
// Workers, shared workers and service workers are same-origin with the
// page that made them, so they run when that page does. Code a
// first-party script fetches and evals itself is beyond any tier.
//
// With scripts blocked, <noscript> content is parsed and shown (the
// parser's scripting flag is off; it can be selected and copied), no
// script is fetched (not even a preload), meta refresh still works, and the
// script elements that did not run are counted for the toolbar
// (Page.JavaScriptTier, Page.JavaScriptState); with first-party only the
// refused scripts are counted. Internal pages never run scripts and are
// not counted. A document cached in the back/forward cache under another
// tier is not restored (bfRestore: the page is loaded again).

// siteSettings returns the effective settings for a document at u nested
// in parent (nil: top-level).
func (p *Page) siteSettings(u *url.URL, parent *docState) profile.Effective {
	top := u
	for d := parent; d != nil; d = d.parent {
		top = d.url
	}
	eff := profile.Effective{JavaScript: true, JSTier: profile.JSAllowed, Images: true, Zoom: 1}
	if p.cfg.Profile != nil {
		eff = p.cfg.Profile.Prefs().For(top)
	}
	if top != nil {
		done := false
		if f := p.cfg.SiteJSTier; f != nil {
			var t profile.JSTier
			if t, done = f(top); done {
				eff.JSTier = t
			}
		}
		if f := p.cfg.SiteJavaScript; f != nil && !done {
			if allow, ok := f(top); ok {
				eff.JSTier = profile.JSBlocked
				if allow {
					eff.JSTier = profile.JSAllowed
				}
			}
		}
		if eff.JSTier > profile.JSAllowed {
			eff.JSTier = profile.JSBlocked
		}
		eff.JavaScript = eff.JSTier != profile.JSBlocked
	}
	return eff
}

// jsSiteOf is the site a document at u counts as for the first-party
// tier: its SiteKey (a blob: URL's creator origin), "file:" for local
// files; URLs without one (about:blank, srcdoc, data:) take the site of
// inherit, the document that made them (their creator or parent).
func jsSiteOf(u *url.URL, inherit *docState) string {
	if u != nil {
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "blob":
			return profile.SiteKey(u)
		case "file":
			return "file:"
		}
	}
	if inherit != nil {
		return inherit.jsSite
	}
	return ""
}

// docJSTier works out a new document's JavaScript tier state: its own
// site (docState.jsSite) and whether it is a third-party frame of a
// first-party-only page (no realm, its scripts counted as blocked).
func docJSTier(site profile.Effective, u *url.URL, parent, creator *docState) (jsSite string, thirdFrame bool) {
	inherit := creator
	if inherit == nil {
		inherit = parent
	}
	jsSite = jsSiteOf(u, inherit)
	if site.JSTier == profile.JSFirstParty && parent != nil {
		top := parent.topDoc()
		thirdFrame = jsSite == "" || jsSite != top.jsSite
	}
	return jsSite, thirdFrame
}

// scriptURLOnSite reports whether a script at u may run on a first-party
// -only page whose site is site.
func scriptURLOnSite(u *url.URL, site string) bool {
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "data":
		return true // inline content the page wrote itself
	case "file":
		return site == "file:"
	}
	return site != "" && profile.SiteKey(u) == site
}

// scriptURLAdmitted reports whether ds may fetch and run a script at u
// under the page's JavaScript tier: never while scripts are off for the
// document (not even a <link rel=preload as=script> fetch), always when
// allowed, on the page's site when first-party only. The engine's
// script fetches check it (startPreload, fetchSubPrio, fetchCORSPolicy,
// prepareScript).
func (ds *docState) scriptURLAdmitted(u *url.URL) bool {
	if !ds.scripting {
		return false
	}
	if !ds.fpOnly {
		return true
	}
	return scriptURLOnSite(u, ds.topDoc().jsSite)
}

// scriptResponseAdmitted reports whether a fetched script may run: on a
// first-party-only page every URL of its redirect chain must be on the
// page's site.
func (ds *docState) scriptResponseAdmitted(resp *netload.Response) bool {
	if !ds.fpOnly || resp == nil {
		return true
	}
	site := ds.topDoc().jsSite
	for _, u := range resp.URLList {
		if !scriptURLOnSite(u, site) {
			return false
		}
	}
	return resp.URL == nil || scriptURLOnSite(resp.URL, site)
}

// fpScriptBlockedError is returned by fpScriptRedirectHook when a script
// fetch redirects off the page's site under the first-party-only tier.
type fpScriptBlockedError struct{ u *url.URL }

func (e *fpScriptBlockedError) Error() string { return "blocked by first-party-only JavaScript tier" }

// fpScriptRedirectHook returns a CheckRedirect hook that refuses any
// redirect hop of a script fetch leaving the top-level page's site under
// the first-party-only tier before the third-party host is contacted.
// Goroutine-safe (reads only values fixed when ds was created).
func (ds *docState) fpScriptRedirectHook() func(*netload.RedirectHop) error {
	if ds == nil || !ds.fpOnly {
		return nil
	}
	site := ds.topDoc().jsSite
	return func(h *netload.RedirectHop) error {
		if h == nil || h.URL == nil || h.Index > 32 {
			return nil
		}
		if scriptURLOnSite(h.URL, site) {
			return nil
		}
		u := h.URL
		ds.post("scripting", func() { ds.noteThirdPartyScript(u) })
		return &fpScriptBlockedError{u: u}
	}
}

// scriptURLGate is webapi.Options.ScriptURLAllowed for ds's window: nil
// unless first-party only; refusals are counted for the toolbar. Safe on
// any goroutine (it reads only values fixed when ds was made).
func (ds *docState) scriptURLGate() func(*url.URL) bool {
	if !ds.fpOnly {
		return nil
	}
	site := ds.topDoc().jsSite
	return func(u *url.URL) bool {
		if scriptURLOnSite(u, site) {
			return true
		}
		ds.post("scripting", func() { ds.noteThirdPartyScript(u) })
		return false
	}
}

// limitPageScripts hands the first-party rule of a top-level document to
// its content-blocking page, which applies it to every script fetch hop
// of the page (module imports, importScripts, redirects), counting the
// refusals for the toolbar.
func (ds *docState) limitPageScripts() {
	if !ds.fpOnly || ds.parent != nil || ds.cb.page == nil {
		return
	}
	site := ds.jsSite
	ds.cb.page.LimitScripts(func(u *url.URL) bool { return scriptURLOnSite(u, site) },
		func(*url.URL) { ds.post("scripting", ds.countBlockedScript) })
}

// imagesBlocked reports whether the user turned images off for this
// document's page: no image is fetched (img, picture, CSS images, SVG
// image, preloads); images show their alt text.
func (ds *docState) imagesBlocked() bool { return ds.noImages }

// topDoc returns the top-level document of ds's page.
func (ds *docState) topDoc() *docState {
	for i := 0; ds.parent != nil && i < 64; i++ {
		ds = ds.parent
	}
	return ds
}

// noteBlockedScript counts a script element of ds that did not run
// because the user blocks scripts on the page (loop goroutine).
func (ds *docState) noteBlockedScript(el *dom.Node) {
	if !ds.jsBlocked || el == nil {
		return
	}
	ds.topDoc().countBlockedScript()
}

// noteThirdPartyScript counts a script refused by the first-party tier
// and tells the page why (loop goroutine).
func (ds *docState) noteThirdPartyScript(u *url.URL) {
	ds.p.console("warn", "Script from '"+redactURL(u)+"' blocked: JavaScript is set to first-party only for this site")
	ds.topDoc().countBlockedScript()
}

// countBlockedScript adds one to the top-level document's count of
// scripts that did not run and notifies the UI (loop goroutine).
func (ds *docState) countBlockedScript() {
	top := ds
	top.scriptsBlocked.Add(1)
	p := top.p
	if p == nil || p.cfg.OnScriptsBlocked == nil || top.scriptsNotify {
		return
	}
	top.scriptsNotify = true
	top.post("scripting", func() {
		top.scriptsNotify = false
		if p.cur == top {
			p.cfg.OnScriptsBlocked(int(top.scriptsBlocked.Load()))
		}
	})
}

// JavaScriptState reports the JavaScript state of the current page for
// the toolbar: blocked is true when the user's setting (profile or
// Config.SiteJavaScript) keeps its scripts from running, scripts counts
// the script elements that did not run because of it, known is false
// before a document committed and for internal pages and pages without
// scripting at all (Config.ScriptingEnabled false). Goroutine-safe.
func (p *Page) JavaScriptState() (blocked bool, scripts int, known bool) {
	ds := p.running.Load()
	if ds == nil || !ds.jsKnown {
		return false, 0, false
	}
	return ds.jsBlocked, int(ds.scriptsBlocked.Load()), true
}

// JavaScriptTier reports the JavaScript state of the current page for
// the toolbar: the tier the page was loaded with (profile, else
// Config.SiteJSTier), the number of scripts it did not run because of it
// (every script element while blocked; scripts from other sites and
// those of third-party frames while first-party only), and known false
// before a document committed, for internal pages and for pages without
// scripting at all. Goroutine-safe.
func (p *Page) JavaScriptTier() (tier profile.JSTier, scripts int, known bool) {
	ds := p.running.Load()
	if ds == nil || !ds.jsKnown {
		return profile.JSBlocked, 0, false
	}
	return ds.jsTier, int(ds.scriptsBlocked.Load()), true
}
