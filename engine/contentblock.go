package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html"
	"net/url"
	"strings"
	"sync/atomic"

	"browser/contentblock"
	"browser/css"
	"browser/dom"
	"browser/netload"
)

// Content blocking (package contentblock): the network part runs in
// netload (Loader.Blocker refuses requests before they are dialled); the
// engine gives every top-level document a contentblock.Page (carried by
// the document's context, so its requests and its frames' are judged and
// counted for it), injects the cosmetic hiding sheets as user-origin
// sheets, keeps them up to date as elements with keyed classes and ids
// appear, and shows a block page for navigations stopped by a $document
// rule.

// pageCB is the page-level content-blocking state (Page.cb).
type pageCB struct {
	notify atomic.Bool // an OnContentBlocked task is queued
	// block page (cbBlockPageHTML / cbProceed)
	blockDoc   *docState
	blockToken string
	blockURL   *url.URL
	blockInit  *url.URL
}

// docCB is the per-document state (docState.cb).
type docCB struct {
	page        *contentblock.Page
	cosm        *contentblock.Cosmetic
	pending     []*dom.Node // elements whose keyed selectors are not injected yet
	pendingAll  bool        // too many: restyle everything at the flush
	sheetsSet   bool        // user sheets installed at least once
	textSheet   *css.Stylesheet
	cosmSheets  []*css.Stylesheet
	frameParent *url.URL
}

const maxCBPending = 2048

// contentBlocker returns the loader's content blocker, if it is ours.
func (p *Page) contentBlocker() *contentblock.Service {
	s, _ := p.loader.Blocker.(*contentblock.Service)
	return s
}

// cbDocContext attaches the content-blocking page of a new document to
// its context: a top-level document gets a new Page, frames share their
// parent's.
func (p *Page) cbDocContext(ctx context.Context, u *url.URL, parent *docState, internal bool) (context.Context, *contentblock.Page) {
	if internal {
		return ctx, nil
	}
	if parent != nil {
		return ctx, parent.cb.page // the parent's ctx already carries it
	}
	svc := p.contentBlocker()
	if svc == nil {
		return ctx, nil
	}
	pg := svc.NewPage(u, p.cbBlockedNotify)
	return contentblock.WithPage(ctx, pg), pg
}

// cbBlockedNotify runs on network goroutines after a blocked request.
func (p *Page) cbBlockedNotify() {
	if p.cfg.OnContentBlocked == nil || p.cb.notify.Swap(true) {
		return
	}
	p.post("contentblock", func() {
		p.cb.notify.Store(false)
		if ds := p.cur; ds != nil && ds.cb.page != nil {
			p.cfg.OnContentBlocked(int(ds.cb.page.Blocked()))
		}
	})
}

// ContentBlocking reports the content-blocking state of the current
// document for the toolbar shield: the number of requests blocked, and
// whether blocking applies to it (active is false without a blocker and
// for internal pages). Goroutine-safe.
func (p *Page) ContentBlocking() (blocked int, enabled, active bool) {
	ds := p.running.Load()
	if ds == nil || ds.cb.page == nil {
		return 0, false, false
	}
	return int(ds.cb.page.Blocked()), ds.cb.page.Enabled(), true
}

// cbInit sets up cosmetic filtering for a new document (before parsing).
func (ds *docState) cbInit(parent *docState) {
	if ds.cb.page == nil || ds.url == nil {
		return
	}
	u := ds.url
	var pu *url.URL
	if parent != nil {
		pu = parent.url
		if u.Scheme == "about" || u.Scheme == "data" || u.Scheme == "blob" {
			// about:blank, srcdoc and friends (ad slots written by
			// script): filtered as their parent
			u = parent.url
			pu = nil
			if parent.parent != nil {
				pu = parent.parent.url
			}
		}
	}
	ds.cb.cosm = ds.cb.page.Cosmetic(u, pu)
	if ds.cb.cosm != nil {
		ds.applyUserSheets()
	}
}

// applyUserSheets installs the document's user-origin sheets: the
// text-mode sheet (textgrid.go) and the content-blocking hiding sheets.
func (ds *docState) applyUserSheets() {
	var sheets []*css.Stylesheet
	if ds.textMode {
		if ds.cb.textSheet == nil {
			ds.cb.textSheet = css.ParseStylesheet(textModeCSS, "", css.OriginUser)
		}
		sheets = append(sheets, ds.cb.textSheet)
	}
	if ds.cb.cosm != nil {
		ds.cb.cosmSheets = ds.cb.cosm.Sheets()
		sheets = append(sheets, ds.cb.cosmSheets...)
	}
	if len(sheets) == 0 && !ds.cb.sheetsSet {
		return
	}
	ds.cb.sheetsSet = true
	ds.res.Engine.SetUserSheets(sheets)
}

// cbMutation notes the classes and ids of inserted elements and the
// attribute changes that injected selectors depend on.
func (ds *docState) cbMutation(m dom.MutationRecord) {
	c := ds.cb.cosm
	if c == nil {
		return
	}
	switch m.Type {
	case dom.MutationChildList:
		for _, n := range m.AddedNodes {
			if n.Type == dom.ElementNode && n.FirstChild == nil {
				ds.cbNote(n) // the common case while parsing
				continue
			}
			n.Walk(func(e *dom.Node) bool {
				if e.Type == dom.ElementNode {
					ds.cbNote(e)
				}
				return true
			})
		}
	case dom.MutationAttributes:
		t := m.Target
		if t == nil || t.Type != dom.ElementNode || m.AttributeNamespace != "" {
			return
		}
		name := m.AttributeName
		nv, has := t.GetAttribute(name)
		if has {
			ds.cbNote(t) // the attribute may activate keyed selectors
		}
		if c.AttrMatters(name, m.OldValue, nv, m.HasOldValue, has) {
			// the document's style invalidation does not know our user
			// sheets: restyle what they may now (un)match
			ds.res.InvalidateElements([]*dom.Node{t})
		}
	}
}

func (ds *docState) cbNote(e *dom.Node) {
	var cls, id string
	found := false
	for i := range e.Attrs {
		a := &e.Attrs[i]
		if a.Namespace != "" {
			continue
		}
		switch a.Name {
		case "class":
			cls = a.Value
		case "id":
			id = a.Value
		default:
			// attribute-keyed generic selectors (href hosts, rare attributes)
			if ds.cb.cosm.NoteAttr(a.Name, a.Value) {
				found = true
			}
		}
	}
	if cls != "" || id != "" {
		found = ds.cb.cosm.NoteElement(cls, id) || found
	}
	if found {
		if len(ds.cb.pending) < maxCBPending {
			ds.cb.pending = append(ds.cb.pending, e)
		} else {
			ds.cb.pendingAll = true
		}
	}
}

// cbFlush injects the keyed selectors activated since the last flush
// (before style is computed: layoutTree).
func (ds *docState) cbFlush() {
	c := ds.cb.cosm
	if c == nil || !c.Pending() {
		return
	}
	ds.applyUserSheets()
	if ds.cb.pendingAll {
		ds.res.InvalidateStyles()
	} else {
		var live []*dom.Node
		for _, n := range ds.cb.pending {
			if n.IsConnected() {
				live = append(live, n)
			}
		}
		if len(live) > 0 {
			ds.res.InvalidateElements(live)
		}
	}
	ds.cb.pending, ds.cb.pendingAll = ds.cb.pending[:0], false
	ds.p.dirty = true
}

// ---------------------------------------------------------------------------
// Block page ($document rules)

// cbBlockPageHTML builds the page shown instead of a document blocked by
// a $document rule (like uBlock Origin's strict blocking page) and arms
// the single-use token of its "Proceed" link (cbProceed).
func (p *Page) cbBlockPageHTML(ds *docState, u *url.URL, initiator *url.URL) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return errorPageHTML(u.String(), netload.ErrBlockedByClient)
	}
	p.cb.blockDoc, p.cb.blockToken, p.cb.blockURL, p.cb.blockInit = ds, hex.EncodeToString(b[:]), u, initiator
	filter := ""
	if svc := p.contentBlocker(); svc != nil {
		filter = svc.DocumentFilter(u)
	}
	var fl string
	if filter != "" {
		fl = `<p>Matching filter: <code>` + html.EscapeString(truncateUTF8(filter, 200)) + `</code></p>`
	}
	return `<!DOCTYPE html><html><head><title>Page blocked</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15)}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555}
a.btn{display:inline-block;margin-top:12px;padding:8px 18px;background:#1a73e8;color:#fff;border-radius:4px;text-decoration:none}
a.back{margin-left:16px;color:#1a73e8}
` + internalDarkCSS + `</style></head><body><div class="box"><h1>Page blocked</h1>
<p>The content blocker prevented this page from loading: one of your filter lists marks it as an ad, tracking or malicious site.</p>
<p><code>` + html.EscapeString(truncateUTF8(u.Redacted(), 512)) + `</code></p>` + fl + `
<p><a class="btn" href="about:cbproceed?token=` + p.cb.blockToken + `">Proceed anyway</a></p></div></body></html>`
}

// cbProceed handles the block page's "Proceed" link: only the block page
// itself, while current, with transient user activation from input made
// after its input delay (activationAfterShown: no double-click
// clickjacking) and the unused token, may let the navigation through
// (for the rest of the session).
func (p *Page) cbProceed(req navRequest, u *url.URL) {
	ds := req.source
	ok := ds != nil && ds == p.cur && ds == p.cb.blockDoc && p.cb.blockToken != "" &&
		u.Query().Get("token") == p.cb.blockToken && ds.activationAfterShown() && p.cb.blockURL != nil
	svc := p.contentBlocker()
	if !ok || svc == nil {
		p.console("error", "not allowed to bypass the content blocker: "+redactURL(u))
		return
	}
	p.cb.blockToken = ""
	ds.consumeActivation()
	target := p.cb.blockURL
	svc.AllowDocument(target.Hostname())
	init := p.cb.blockInit
	req2 := navRequest{url: target.String(), replace: true}
	if init != nil {
		req2.initiator = init // the navigation keeps its original initiator
	}
	p.navigate(req2)
	p.notifyURL(false)
}

// isBlockedByClient reports a content-blocking error.
func isBlockedByClient(err error) bool {
	return err != nil && (errors.Is(err, netload.ErrBlockedByClient) || strings.Contains(err.Error(), netload.ErrBlockedByClient.Error()))
}
