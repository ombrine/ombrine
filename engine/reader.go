package engine

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"weak"

	"browser/css"
	"browser/dom"
	htmlp "browser/html"
	"browser/netload"
	"browser/reader"
)

// Reader view.
//
// After DOMContentLoaded and load (and once more a little later, for
// pages that build their content with script) the top-level document is
// probed for an article (reader.Probe); the UI shows its reader button
// while ReaderState().Available. ToggleReader extracts the article from
// the live DOM (reader.Extract: a sanitized, freshly built tree) and
// commits a new session history entry for the same URL whose document is
// the reader page:
//
//   - The reader document has no script window (as the PDF viewer and
//     internal pages): the page's scripts never run in it and it has no
//     script of its own. Its toolbar buttons (data-rdr) are handled by
//     the engine on trusted clicks only (readerClick); the article
//     content cannot contain buttons (allowlist).
//   - It has the page's URL, so relative links and fragment links work,
//     and its images load through the ordinary image pipeline as the
//     page's subresources (content blocking, mixed content, decode
//     limits).
//   - Back (or the reader button, or the page's close button) returns to
//     the original entry, usually from the back/forward cache. A
//     traversal or reload to a reader entry fetches the URL again and
//     extracts from the raw HTML (no scripts run); when no article is
//     found there the page shows normally.
//   - Printing prints whatever document is current, so the reader view
//     prints when it is shown (its print style hides the toolbar).
//
// Typography settings (theme, size, width, font) are kept in the
// profile's prefs as the "reader" section.

// ReaderState is the reader view state of a page's current document.
type ReaderState struct {
	Available bool // the document looks like an article
	Active    bool // the reader view is shown
}

// readerReq marks a navigation (and the document it commits) as the
// reader view.
type readerReq struct {
	html string // the built reader page; "" = extract from the response
	art  *reader.Article
}

// docReader is a document's reader state (loop goroutine).
type docReader struct {
	probe   int8       // 0 not probed, 1 article, -1 none
	reprobe bool       // a later probe is scheduled
	req     *readerReq // non-nil: this document is the reader view
}

// pageReader is the page's reader state.
type pageReader struct {
	state    atomic.Uint32 // bit 0 available, bit 1 active
	notified int32         // last state reported to OnReader, +1 (loop)
	opts     reader.PageOptions
	optsOK   bool
}

// readerPrefsKey is the profile prefs section of the reader settings.
const readerPrefsKey = "reader"

// readerReprobeDelay is when a document without an article at load is
// probed again (content built by script).
var readerReprobeDelay = 2500 * time.Millisecond // (a var for leak_test.go)

// ReaderState returns the reader state of the current document.
// Goroutine-safe.
func (p *Page) ReaderState() ReaderState {
	s := p.rdr.state.Load()
	return ReaderState{Available: s&1 != 0, Active: s&2 != 0}
}

// ToggleReader shows the reader view of the current document, or leaves
// it. Goroutine-safe.
func (p *Page) ToggleReader() {
	p.post("navigation", func() {
		if ds := p.cur; ds != nil && ds.rd.req != nil {
			p.exitReader()
		} else {
			p.enterReader(false)
		}
	})
}

// SetReader shows (on) or leaves the reader view, also of a page that
// does not look like an article (when an article can be extracted at
// all). Goroutine-safe.
func (p *Page) SetReader(on bool) {
	p.post("navigation", func() {
		ds := p.cur
		if ds == nil || (ds.rd.req != nil) == on {
			return
		}
		if on {
			p.enterReader(true)
		} else {
			p.exitReader()
		}
	})
}

// ReaderArticle returns the article of the current document: the one
// the reader view shows, else one extracted from the live DOM now
// (reader.ErrNoArticle when there is none). Page goroutine, inside Do.
func (d *Doc) ReaderArticle() (*reader.Article, error) {
	ds := d.ds
	if ds == nil || ds.doc == nil || ds.unloaded {
		return nil, reader.ErrNoArticle
	}
	if ds.rd.req != nil && ds.rd.req.art != nil {
		return ds.rd.req.art, nil
	}
	if !readerEligible(ds) {
		return nil, reader.ErrNoArticle
	}
	return ds.extractArticle()
}

// ReaderProbe reports whether the current document looks like an
// article (reader.Probe). Page goroutine, inside Do.
func (d *Doc) ReaderProbe() bool {
	ds := d.ds
	if ds == nil || ds.doc == nil {
		return false
	}
	if ds.rd.req != nil {
		return true
	}
	return readerEligible(ds) && reader.Probe(ds.doc, nil)
}

// readerEligible reports documents the reader view can be made of.
func readerEligible(ds *docState) bool {
	if ds.parent != nil || ds.ipage != nil || ds.pdf != nil || ds.viewSource || ds.url == nil || agentInternal(ds) {
		return false
	}
	switch ds.url.Scheme {
	case "http", "https", "file":
		return ds.doc != nil && ds.doc.IsHTML
	}
	return false
}

// extractArticle runs the extractor on the live DOM, with computed
// display: none, position: fixed/sticky and blockified inline styles.
func (ds *docState) extractArticle() (*reader.Article, error) {
	o := reader.Options{URL: ds.baseURL()}
	if res := ds.res; res != nil {
		o.Hidden = func(n *dom.Node) bool {
			cs := res.Style(n)
			return cs != nil && cs.Display.IsNone()
		}
		o.Fixed = func(n *dom.Node) bool {
			cs := res.Style(n)
			return cs != nil && (cs.Position == css.PositionFixed || cs.Position == css.PositionSticky)
		}
		o.Blockified = func(n *dom.Node) bool {
			cs := res.Style(n)
			if cs == nil {
				return false
			}
			if cs.Display.IsBlockLevel() {
				return true
			}
			if p := n.Parent; p != nil && p.Type == dom.ElementNode {
				if pcs := res.Style(p); pcs != nil && (pcs.Display.IsFlexContainer() || pcs.Display.IsGridContainer()) {
					return true
				}
			}
			return false
		}
	}
	a, err := reader.Extract(ds.doc, o)
	if err != nil {
		return nil, err
	}
	a.URL = readerPageURL(ds.url)
	return a, nil
}

func readerPageURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	c.User = nil
	return c.String()
}

// readerProbe probes the top-level document for an article (after
// DOMContentLoaded and load).
func (ds *docState) readerProbe() {
	if ds.unloaded || ds.rd.req != nil || ds.rd.probe == 1 || !readerEligible(ds) {
		return
	}
	if reader.Probe(ds.doc, nil) {
		ds.rd.probe = 1
	} else {
		ds.rd.probe = -1
		if ds.loadFired && !ds.rd.reprobe {
			ds.rd.reprobe = true
			// (a weak reference: the pending probe must not keep a closed
			// page or a document navigated away from alive)
			wds := weak.Make(ds)
			time.AfterFunc(readerReprobeDelay, func() {
				if ds := wds.Value(); ds != nil {
					ds.post("rendering", func() {
						if ds.current() {
							ds.readerProbe()
						}
					})
				}
			})
		}
	}
	if ds.p.cur == ds {
		ds.p.readerNotify()
	}
}

// readerNotify reports the current document's reader state to the UI
// when it changed (loop goroutine; also after a new document is
// installed).
func (p *Page) readerNotify() {
	var s uint32
	if ds := p.cur; ds != nil {
		if ds.rd.req != nil {
			s = 3
		} else if ds.rd.probe == 1 {
			s = 1
		}
	}
	p.rdr.state.Store(s)
	if int32(s)+1 == p.rdr.notified {
		return
	}
	p.rdr.notified = int32(s) + 1
	if f := p.cfg.OnReader; f != nil {
		st := ReaderState{Available: s&1 != 0, Active: s&2 != 0}
		p.safely("OnReader", func() { f(st) })
	}
}

// enterReader shows the reader view of the current document; unless
// forced, only of a document that looks like an article.
func (p *Page) enterReader(force bool) {
	ds := p.cur
	if ds == nil || ds.rd.req != nil || !readerEligible(ds) {
		return
	}
	if !force && ds.rd.probe != 1 && !reader.Probe(ds.doc, nil) {
		p.console("info", "Reader view: this page does not look like an article")
		return
	}
	a, err := ds.extractArticle()
	if err != nil {
		p.console("info", "Reader view: no article found on this page")
		ds.rd.probe = -1
		p.readerNotify()
		return
	}
	req := &readerReq{art: a, html: a.Page(p.readerOptions())}
	u := ds.url
	if !p.confirmUnload(false) || p.cur != ds { // beforeunload.go
		return
	}
	p.cancelNav()
	ctx, cancel := context.WithCancel(agentContext(p))
	nav := &pendingNav{req: navRequest{url: u.String(), reader: req}, u: u, ctx: ctx, cancel: cancel, perf: newNavPerf()}
	resp := &netload.Response{URL: u, Status: 200, ContentType: "text/html", Charset: "utf-8"}
	p.commit(nav, resp, nil)
}

// exitReader leaves the reader view: back to the original entry when it
// precedes this one, else a navigation to the URL replacing this entry.
func (p *Page) exitReader() {
	ds := p.cur
	if ds == nil || ds.rd.req == nil {
		return
	}
	if i := p.histIdx - 1; i >= 0 && i < len(p.hist) && p.histIdx < len(p.hist) {
		prev := p.hist[i]
		if !prev.reader && prev.method == "" && sameDocURL(prev.url, ds.url) {
			p.historyGo(-1)
			return
		}
	}
	p.navigate(navRequest{url: ds.url.String(), replace: true})
}

// readerReqFor returns the reader request of a history entry's
// navigation (traversal, reload).
func readerReqFor(e *histEntry) *readerReq {
	if e == nil || !e.reader {
		return nil
	}
	return &readerReq{}
}

// loadReader loads the reader page into ds (commit). For a traversal or
// reload the article comes from the response's HTML; false when it has
// none (the response then loads normally).
func (ds *docState) loadReader(resp *netload.Response) bool {
	req := ds.rd.req
	if req.html == "" {
		a := readerFromResponse(ds, resp)
		if a == nil {
			ds.rd.req = nil
			if e := ds.p.curEntry(); e != nil {
				e.reader = false
			}
			return false
		}
		req.art = a
		req.html = a.Page(ds.p.readerOptions())
	}
	// no script window: neither the page's scripts nor any other
	// document can script the reader view
	ds.scripting = false
	ds.doc.ScriptingEnabled = false
	if _, ok := ds.win.(nullWindow); !ok {
		ds.p.safely("window close", ds.win.Close)
		ds.win = nullWindow{doc: ds.doc}
	}
	ds.doc.CharacterSet = "UTF-8"
	ds.loadString(req.html, ds.url)
	req.html = "" // the document holds it now
	return true
}

// readerFromResponse extracts the article from a navigation response.
func readerFromResponse(ds *docState, resp *netload.Response) *reader.Article {
	if resp == nil || resp.Status >= 400 || (resp.ContentType != "" && resp.ContentType != "text/html") {
		return nil
	}
	src, _, err := netload.DecodeHTMLParent(resp.Body, resp.ContentTypeHeader(), "", ds.url.Scheme == "file")
	if err != nil {
		src = netload.DecodeUTF8(resp.Body)
	}
	doc := htmlp.ParseString(src, htmlp.ParseOptions{URL: ds.url.String()})
	base := ds.url
	if b := doc.BaseURL(); b != nil {
		base = b
	}
	a, err := reader.Extract(doc, reader.Options{URL: base})
	if err != nil {
		return nil
	}
	a.URL = readerPageURL(ds.url)
	return a
}

// curEntry returns the current session history entry.
func (p *Page) curEntry() *histEntry {
	if p.histIdx >= 0 && p.histIdx < len(p.hist) {
		return p.hist[p.histIdx]
	}
	return nil
}

// readerOptions returns the reader typography settings (profile prefs).
func (p *Page) readerOptions() reader.PageOptions {
	if !p.rdr.optsOK {
		p.rdr.opts = reader.DefaultPageOptions()
		if p.cfg.Profile != nil {
			if raw := p.cfg.Profile.Prefs().Extra(readerPrefsKey); len(raw) > 0 && len(raw) < 4096 {
				var o reader.PageOptions
				if json.Unmarshal(raw, &o) == nil {
					p.rdr.opts = o
				}
			}
		}
		p.rdr.optsOK = true
	}
	o := p.rdr.opts.Normalize()
	o.NoTools = p.cfg.TextMode
	return o
}

func (p *Page) setReaderOptions(o reader.PageOptions) {
	o = o.Normalize()
	o.NoTools = false
	p.rdr.opts, p.rdr.optsOK = o, true
	if p.cfg.Profile != nil {
		if raw, err := json.Marshal(o); err == nil {
			_ = p.cfg.Profile.Prefs().SetExtra(readerPrefsKey, raw)
		}
	}
}

// readerClick handles a trusted click on the reader page's toolbar.
func (ds *docState) readerClick(target *dom.Node) bool {
	el := target
	for i := 0; el != nil && i < 8; i, el = i+1, el.Parent {
		if el.IsHTMLElement("button") && el.HasAttribute("data-rdr") {
			break
		}
	}
	if el == nil || !inReaderBar(el) {
		return false
	}
	act := el.GetAttr("data-rdr")
	p := ds.p
	if act == reader.ActClose {
		p.post("navigation", func() {
			if p.cur == ds {
				p.exitReader()
			}
		})
		return true
	}
	o, ok := p.readerOptions().Apply(act)
	if !ok {
		return true
	}
	p.setReaderOptions(o)
	ds.readerApply(o)
	return true
}

func inReaderBar(n *dom.Node) bool {
	for p, i := n.Parent, 0; p != nil && i < 8; p, i = p.Parent, i+1 {
		if p.HasClass("rd-bar") {
			return p.Parent != nil && p.Parent.IsHTMLElement("body")
		}
	}
	return false
}

// readerApply updates the reader page for new settings: the root class
// (all styling hangs on it) and the toolbar's button states.
func (ds *docState) readerApply(o reader.PageOptions) {
	root := ds.doc.DocumentElement()
	if root == nil {
		return
	}
	root.SetAttribute("class", o.RootClass())
	body := ds.doc.Body()
	if body == nil {
		return
	}
	var bar *dom.Node
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if c.HasClass("rd-bar") {
			bar = c
			break
		}
	}
	if bar == nil {
		return
	}
	bar.Walk(func(n *dom.Node) bool {
		if !n.IsHTMLElement("button") {
			return true
		}
		act := n.GetAttr("data-rdr")
		st := o.ButtonState(act)
		n.SetBoolAttr("disabled", st.Disabled)
		if st.Pressed {
			n.SetAttribute("aria-pressed", "true")
			n.SetAttribute("class", "on")
		} else if n.HasAttribute("aria-pressed") {
			n.RemoveAttribute("aria-pressed")
			n.RemoveAttribute("class")
		}
		if st.Label != "" && strings.TrimSpace(n.TextContent()) != st.Label {
			n.SetTextContent(st.Label)
			n.SetAttribute("title", st.Title)
			n.SetAttribute("aria-label", st.Title)
		}
		return false
	})
}
