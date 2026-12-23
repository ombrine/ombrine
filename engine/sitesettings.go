package engine

import (
	"net/url"

	"browser/dom"
	"browser/profile"
)

// Per-site content settings (profile.PrefStore): JavaScript and images
// can be turned off globally or per site. Like Chromium's JavaScript
// content setting, the setting of the top-level document's site applies
// to the whole page: its frames (third-party ones included), the scripts
// it loads from other sites, its workers and service workers (a document
// without scripting gets no realm) and its event handler attributes and
// javascript: URLs. Config.SiteJavaScript lets the UI override the
// profile for one tab (a temporary allow). Without a profile, scripting
// follows Config.ScriptingEnabled and images load.
//
// With scripts blocked, <noscript> content is parsed and shown (the
// parser's scripting flag is off), meta refresh still works, and the
// script elements that did not run are counted for the toolbar
// (Page.JavaScriptState). Internal pages never run scripts and are not
// counted. A document cached in the back/forward cache under another
// setting is not restored (bfRestore: the page is loaded again).

// siteSettings returns the effective settings for a document at u nested
// in parent (nil: top-level).
func (p *Page) siteSettings(u *url.URL, parent *docState) profile.Effective {
	top := u
	for d := parent; d != nil; d = d.parent {
		top = d.url
	}
	eff := profile.Effective{JavaScript: true, Images: true, Zoom: 1}
	if p.cfg.Profile != nil {
		eff = p.cfg.Profile.Prefs().For(top)
	}
	if f := p.cfg.SiteJavaScript; f != nil && top != nil {
		if allow, ok := f(top); ok {
			eff.JavaScript = allow
		}
	}
	return eff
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
	top := ds.topDoc()
	top.scriptsBlocked.Add(1)
	p := ds.p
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
