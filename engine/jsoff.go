package engine

import (
	"bytes"
	"encoding/json"
	htmltemplate "html/template"
	"net/url"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	htmlp "browser/html"
	"browser/internal/i18n"
	"browser/profile"
)

// Script-free page fix-ups (the heuristics are in html/jsoff.go). They
// apply only to documents whose scripts the user blocks (ds.jsBlocked:
// the page's site setting, a temporary allow in the tab lifts it), never
// to pages that run scripts or to internal pages.
//
//   - Lazy images: an <img> (or a <picture>'s <source>) whose real URL is
//     in data-src, data-srcset, data-lazy-src, data-original, ... gets it
//     in src/srcset; an element with data-bg (and alikes) gets an inline
//     background-image. Only http(s) URLs are promoted, and the images are
//     then fetched like any other (content blocker, images setting, CSP,
//     the document's byte budget). An image followed by a <noscript> copy
//     (shown already, as <noscript> is markup without scripts) is left
//     alone. Candidates are queued as the parser inserts them and promoted
//     at the end of the parse step that moved past them (LazySettled), so
//     a <noscript> right after an image is seen first; all at the end of
//     parsing.
//   - Empty shells: at the end of parsing, a top-level document that looks
//     like it shows nothing without its scripts (html.Shell.Empty) sets
//     Page.JavaScriptNeeded, and so does one that looks empty at its load
//     event once display: none is taken into account. "Enable JavaScript"
//     walls and robot checks are recognized by their text. The UI offers
//     to allow scripts in a bar of its own (ui/jsinfobar.go), never in
//     the page.
//
// The DOM edits are ordinary attribute changes: no script runs to observe
// them, and they are what the page's own loader would have made.
//
// Both can be switched off in about:settings (the "jsOffFixups" extra
// prefs section). Without a profile both are on.

// jsoffPrefKey is the profile's extra prefs section of the fix-ups.
const jsoffPrefKey = "jsOffFixups"

// maxLazyPending bounds a document's queued lazy-image candidates (and
// promotions): a hostile page cannot make the engine queue without end.
const maxLazyPending = 20000

// JSOffPrefs are the fix-up switches.
type JSOffPrefs struct {
	LazyImages bool `json:"lazyImages"` // promote lazy-image attributes
	EmptyShell bool `json:"emptyShell"` // offer to allow scripts on empty pages
}

// DefaultJSOffPrefs: both on.
func DefaultJSOffPrefs() JSOffPrefs { return JSOffPrefs{LazyImages: true, EmptyShell: true} }

// ReadJSOffPrefs returns the fix-up switches of a pref store (defaults
// for nil or an unreadable section).
func ReadJSOffPrefs(ps *profile.PrefStore) JSOffPrefs {
	p := DefaultJSOffPrefs()
	if ps == nil {
		return p
	}
	if raw := ps.Extra(jsoffPrefKey); len(raw) > 0 {
		v := p
		if json.Unmarshal(raw, &v) == nil {
			p = v
		}
	}
	return p
}

// WriteJSOffPrefs saves the fix-up switches.
func WriteJSOffPrefs(ps *profile.PrefStore, p JSOffPrefs) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return ps.SetExtra(jsoffPrefKey, b)
}

// jsoffState is a document's fix-up state (loop goroutine, except
// needed).
type jsoffState struct {
	lazy     bool        // promote lazy images in this document
	shell    bool        // detect an empty shell (top-level documents)
	pending  []*dom.Node // candidates not promoted yet, in insertion order
	queued   int         // candidates queued so far (maxLazyPending)
	promoted int         // elements changed
	report   htmlp.Shell // the empty-shell measurements (top-level)
	needed   atomic.Bool // the document looks empty without scripts
}

// jsoffInit sets up the fix-ups of a new document (newDocIn).
func (ds *docState) jsoffInit() {
	if !ds.jsBlocked {
		return
	}
	var ps *profile.PrefStore
	if ds.p.cfg.Profile != nil {
		ps = ds.p.cfg.Profile.Prefs()
	}
	pr := ReadJSOffPrefs(ps)
	ds.jsoff.lazy = pr.LazyImages
	ds.jsoff.shell = pr.EmptyShell && ds.parent == nil
}

// jsoffNote queues element n if it carries lazy-loading attributes
// (nodeInserted; only while ds.jsoff.lazy).
func (ds *docState) jsoffNote(n *dom.Node) {
	if ds.jsoff.queued >= maxLazyPending || !htmlp.LazyCandidate(n) {
		return
	}
	ds.jsoff.queued++
	ds.jsoff.pending = append(ds.jsoff.pending, n)
	if !ds.parsing || ds.parseDone {
		// inserted after parsing: nothing more is coming
		ds.post("dom-manipulation", func() { ds.jsoffFlush(true) })
	}
}

// jsoffFlush promotes the queued candidates the parser has moved past
// (all of them when final).
func (ds *docState) jsoffFlush(final bool) {
	if len(ds.jsoff.pending) == 0 || ds.unloaded {
		return
	}
	keep := ds.jsoff.pending[:0]
	for i, n := range ds.jsoff.pending {
		if !final && !htmlp.LazySettled(n) {
			keep = append(keep, n)
			continue
		}
		ds.jsoff.pending[i] = nil
		ds.jsoffPromote(n)
	}
	clear(ds.jsoff.pending[len(keep):])
	ds.jsoff.pending = keep
	if len(keep) == 0 {
		ds.jsoff.pending = nil
	}
}

// jsoffPromote applies the lazy-image edits of n.
func (ds *docState) jsoffPromote(n *dom.Node) {
	if n == nil || !n.IsConnected() || n.OwnerDocument != ds.doc {
		return
	}
	if (n.IsHTMLElement("img") || n.IsHTMLElement("source")) && htmlp.HasNoscriptFallback(n) {
		return
	}
	edits := htmlp.LazyEdits(n)
	if len(edits) == 0 {
		return
	}
	ds.jsoff.promoted++
	for _, e := range edits {
		if e.Remove {
			n.RemoveAttribute(e.Name)
		} else {
			n.SetAttribute(e.Name, e.Value)
		}
	}
}

// jsoffParsed runs at the end of parsing (finishParsing): the remaining
// candidates are promoted and a top-level document is checked for an
// empty shell.
func (ds *docState) jsoffParsed() {
	if !ds.jsBlocked {
		return
	}
	ds.jsoffFlush(true)
	if !ds.jsoff.shell || ds.unloaded {
		return
	}
	ds.jsoff.report = htmlp.DetectShell(ds.doc)
	if !ds.jsoff.report.Empty() {
		return
	}
	ds.jsoffNeeded()
}

// jsoffLoaded checks a top-level document again at its load event, with
// its style sheets in: text and media the page keeps hidden (display:
// none, visibility: hidden, opacity: 0) until a script reveals them no
// longer count (checkLoad). It only
// adds a verdict, never withdraws the one made at the end of parsing.
func (ds *docState) jsoffLoaded() {
	if !ds.jsBlocked || !ds.jsoff.shell || ds.unloaded || ds.jsoff.needed.Load() {
		return
	}
	res := ds.res
	ds.jsoff.report = htmlp.DetectShellWith(ds.doc, func(n *dom.Node) bool {
		cs := res.Style(n)
		return cs != nil && (cs.Display.IsNone() || cs.Visibility != css.VisibilityVisible || cs.Opacity == 0)
	})
	if ds.jsoff.report.Empty() {
		ds.jsoffNeeded()
	}
}

// jsoffNeeded records the empty-shell verdict and wakes the UI.
func (ds *docState) jsoffNeeded() {
	ds.jsoff.needed.Store(true)
	if p := ds.p; p.cfg.OnScriptsBlocked != nil && p.cur == ds {
		p.cfg.OnScriptsBlocked(int(ds.scriptsBlocked.Load()))
	}
}

// JavaScriptNeeded reports whether the current page has its scripts
// blocked and looks empty without them (an application shell, a
// "please enable JavaScript" page): the UI may offer to allow scripts.
// Known at the end of parsing; Config.OnScriptsBlocked is called then.
// Goroutine-safe.
func (p *Page) JavaScriptNeeded() bool {
	ds := p.running.Load()
	return ds != nil && ds.jsBlocked && ds.jsoff.needed.Load()
}

// --- about:settings ---

var jsoffSettingsTmpl = htmltemplate.Must(htmltemplate.New("s-jsoff").Funcs(i18n.Funcs()).Parse(
	`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.jsoff.lazy" "Show lazy-loaded images"}}<div class="desc">{{T "settings.jsoff.lazy_desc" "Many pages load their images with a script. With scripts blocked, use the image addresses those scripts would have used (HTTP and HTTPS only; content blocking still applies)."}}</div></span><input type="checkbox" name="lazy"{{if .P.LazyImages}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.jsoff.shell" "Offer to allow JavaScript on empty pages"}}<div class="desc">{{T "settings.jsoff.shell_desc" "When a page shows almost nothing without its scripts, a bar under the toolbar offers to allow them."}}</div></span><input type="checkbox" name="shell"{{if .P.EmptyShell}} checked{{end}}></div>
</form>`))

func init() {
	RegisterSettingsSection(SettingsSection{ID: "jsoff", Title: "Pages with JavaScript blocked", TitleMsg: i18n.M("settings.section.jsoff", "Pages with JavaScript blocked"), Group: "Privacy and security", Order: 210,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			var buf bytes.Buffer
			if err := jsoffSettingsTmpl.Execute(&buf, map[string]any{"C": c, "P": ReadJSOffPrefs(c.Prefs)}); err != nil {
				return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
			}
			return htmltemplate.HTML(buf.String())
		},
		Action: func(c *SettingsContext, f url.Values) string {
			return savedMsg(WriteJSOffPrefs(c.Prefs, JSOffPrefs{LazyImages: f.Get("lazy") == "on", EmptyShell: f.Get("shell") == "on"}))
		}})
}
