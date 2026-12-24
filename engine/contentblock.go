package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"browser/contentblock"
	"browser/css"
	"browser/dom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/webapi"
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
	blockHost  string // the host the blocking rule matched (a redirect hop's)
	blockInit  *url.URL
	// blockThreat: the block page is the phishing/malware warning
	// (contentblock_threat.go): "continue" calls AllowThreat with
	// threatURL, the URL the threat list matched
	blockThreat bool
	threatURL   *url.URL
	pick        pickState // the element picker (contentblock_picker.go)
	// blockShown is the document showing the block page (the shield
	// reports blocking as active there: ContentBlocking)
	blockShown atomic.Pointer[docState]
	listening  atomic.Bool            // OnEngineChange registered
	unlisten   atomic.Pointer[func()] // its cancel (cbClose)
	engStale   atomic.Bool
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
	// eng is the engine cosm was built from: when the blocker installs
	// another (the user's filters changed, lists updated) cbFlush builds
	// the document's cosmetic state again
	eng *contentblock.Engine
	// hidden are elements the browser hides (cbHidden*): collapsed
	// blocked images and frames, zapped elements
	hidden map[*dom.Node]uint8
	// blockedImgs are image URLs the blocker refused (collapse)
	blockedImgs map[string]bool
	// previewSheet is the element picker's preview, pickSheets the
	// filters it created on this page (until the engine has them)
	previewSheet *css.Stylesheet
	pickSheets   []*css.Stylesheet
	// scrollUnlocked: the picker undid a modal's scroll lock on this
	// page (contentblock_picker.go)
	scrollUnlocked bool
	// flags are the document's page flags (frames inherit them) and proc
	// its procedural filtering (contentblock_proc.go)
	flags contentblock.PageFlags
	proc  cbProcState
	// styleSheet is the site's user style installed, styleGen the user
	// styles' generation it was taken at (userstyles.go)
	styleSheet *css.Stylesheet
	styleGen   uint64
}

// Reasons an element is hidden by the browser (docCB.hidden).
const (
	cbHiddenCollapsed = 1 << iota // a blocked image or frame (uBO's collapsing)
	cbHiddenZapped                // the element zapper
	cbHiddenProc                  // a procedural cosmetic rule (contentblock_proc.go)
)

const maxCBHidden = 4096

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
	if p.cb.listening.CompareAndSwap(false, true) {
		// the user's filters or the lists changed: open documents apply
		// the new engine's cosmetic filters at their next layout
		// (a weak reference: the service keeps the listener until the
		// next engine change, which may never come, and kept every page
		// that had loaded a document, with all a closed page still
		// references, for the rest of the run)
		wp := weak.Make(p)
		cancel := svc.OnEngineChange(func() bool {
			p := wp.Value()
			if p == nil {
				return false
			}
			if p.cb.engStale.Swap(true) {
				return true
			}
			return p.post("contentblock", func() {
				p.cb.engStale.Store(false)
				for _, ds := range p.allDocs() {
					ds.cbFlush()
				}
			})
		})
		p.cb.unlisten.Store(&cancel)
	}
	// (weak too: the service keeps its latest pages for the request log,
	// also once their documents and their tab are gone)
	wp := weak.Make(p)
	pg := svc.NewPage(u, func() {
		if p := wp.Value(); p != nil {
			p.cbBlockedNotify()
		}
	})
	return contentblock.WithPage(ctx, pg), pg
}

// cbClose removes the page's listener from the content blocker (Close,
// after the loop ended).
func (p *Page) cbClose() {
	if f := p.cb.unlisten.Swap(nil); f != nil {
		(*f)()
	}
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
		if ds != nil && p.cb.blockShown.Load() == ds {
			return 1, true, true // the block page: the document itself was blocked
		}
		return 0, false, false
	}
	return int(ds.cb.page.Blocked()), ds.cb.page.Enabled(), true
}

// cbInit sets up cosmetic filtering for a new document (before parsing).
func (ds *docState) cbInit(parent *docState) {
	if ds.cb.page == nil || ds.url == nil {
		return
	}
	if svc := ds.p.contentBlocker(); svc != nil {
		ds.cb.eng = svc.Engine()
	}
	// about:blank, srcdoc and friends (ad slots written by script) are
	// filtered as their nearest ancestor with a web URL
	ds.cb.cosm = ds.cbCosmetic(parent) // contentblock_proc.go
	ds.cbProcInit()
	if sh, _ := ds.userStyleSheet(); ds.cb.cosm != nil || sh != nil {
		ds.applyUserSheets()
	}
	// elements the browser hides (collapsed blocked images and frames,
	// zapped elements) get display: none after the cascade; nothing in
	// the DOM changes
	if ds.res != nil {
		prev := ds.res.Override
		ds.res.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
			if prev != nil {
				if o := prev(n, cs); o != nil {
					cs = o
				}
			}
			if len(ds.cb.hidden) == 0 || ds.cb.hidden[n] == 0 || cs == nil || cs.Display == css.DisplayNone {
				return cs
			}
			c := cs.Clone()
			c.Display = css.DisplayNone
			return c
		}
	}
}

// cbHide hides (on) or shows again element n for reason why.
func (ds *docState) cbHide(n *dom.Node, why uint8, on bool) {
	if n == nil || n.Type != dom.ElementNode || n == ds.doc.DocumentElement() || n == ds.doc.Body() {
		return
	}
	old := ds.cb.hidden[n]
	nv := old &^ why
	if on {
		if ds.cb.hidden == nil {
			ds.cb.hidden = map[*dom.Node]uint8{}
		}
		if old == 0 && len(ds.cb.hidden) >= maxCBHidden {
			return
		}
		nv = old | why
	}
	if nv == old {
		return
	}
	if nv == 0 {
		delete(ds.cb.hidden, n)
	} else {
		ds.cb.hidden[n] = nv
	}
	if (old == 0) != (nv == 0) {
		ds.res.InvalidateElements([]*dom.Node{n})
		ds.resGen++ // relayout (layoutTree)
		ds.p.dirty = true
	}
}

// cbCollapse hides the box of an element whose resource the blocker
// refused, as uBO collapses blocked images and frames: only <img>,
// <iframe>, <frame>, <embed> and <object> elements, only while blocking
// applies to the page.
func (ds *docState) cbCollapse(el *dom.Node) {
	if el == nil || ds.cb.page == nil || !ds.cb.page.Enabled() {
		return
	}
	switch {
	case el.IsHTMLElement("img"), el.IsHTMLElement("iframe"), el.IsHTMLElement("frame"),
		el.IsHTMLElement("embed"), el.IsHTMLElement("object"):
		ds.cbHide(el, cbHiddenCollapsed, true)
	}
}

// cbImagesFailed is called when the image at key failed to load for
// nodes: a blocked request collapses the <img> elements still showing
// it (images.go).
func (ds *docState) cbImagesFailed(key string, err error, nodes []*dom.Node) {
	if !errors.Is(err, netload.ErrBlockedByClient) {
		return
	}
	if ds.cb.blockedImgs == nil {
		ds.cb.blockedImgs = map[string]bool{}
	}
	if len(ds.cb.blockedImgs) < maxCBHidden {
		ds.cb.blockedImgs[key] = true
	}
	for _, n := range nodes {
		ds.cbImageBroken(n, key)
	}
}

// cbImageBroken collapses an <img> whose current request key is a
// blocked image (also when a later element reuses the failed entry).
func (ds *docState) cbImageBroken(n *dom.Node, key string) {
	if !ds.cb.blockedImgs[key] || !n.IsHTMLElement("img") {
		return
	}
	if cur, ok := ds.imgCurrent(n); ok && cur == key {
		ds.cbCollapse(n)
	}
}

// cbDrop removes the cosmetic filtering of a document the engine builds
// itself at a web URL (the PDF viewer): list rules must not hide its
// controls.
func (ds *docState) cbDrop() {
	if ds.cb.cosm == nil && ds.cb.previewSheet == nil && len(ds.cb.pickSheets) == 0 {
		return
	}
	ds.cb.cosm, ds.cb.previewSheet, ds.cb.pickSheets, ds.cb.page = nil, nil, nil, nil
	ds.applyUserSheets()
	ds.cbRestyle()
}

// cbRestyle recomputes every style and the layout (the cosmetic sheets
// changed outside layoutTree).
func (ds *docState) cbRestyle() {
	ds.res.InvalidateStyles()
	ds.resGen++
	ds.p.dirty = true
}

// cbRefresh builds the document's cosmetic state again from the
// blocker's current engine (the user's filters changed): the elements
// already in the document are noted again.
func (ds *docState) cbRefresh(eng *contentblock.Engine) {
	ds.cb.eng = eng
	if ds.cb.page == nil || ds.url == nil {
		return
	}
	ds.cb.cosm = ds.cbCosmetic(ds.parent) // contentblock_proc.go
	ds.cbProcInit()
	ds.cb.pending, ds.cb.pendingAll = ds.cb.pending[:0], false
	if ds.cb.cosm != nil && ds.doc != nil {
		n := 0
		ds.doc.Node.Walk(func(e *dom.Node) bool {
			if e.Type == dom.ElementNode {
				ds.cbNote(e)
			}
			n++
			return n < 1_000_000
		})
	}
	ds.cb.pending, ds.cb.pendingAll = ds.cb.pending[:0], false
	ds.applyUserSheets()
	ds.cbRestyle()
	ds.p.dirty = true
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
	ds.cb.styleSheet, ds.cb.styleGen = ds.userStyleSheet()
	if ds.cb.styleSheet != nil {
		sheets = append(sheets, ds.cb.styleSheet)
	}
	sheets = append(sheets, ds.cb.pickSheets...)
	if ds.cb.previewSheet != nil {
		sheets = append(sheets, ds.cb.previewSheet)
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
	if ds.cb.styleSheet != nil {
		ds.userStyleMutation(m)
	}
	c := ds.cb.cosm
	if c == nil {
		return
	}
	ds.cbProcMutation() // procedural rules (contentblock_proc.go)
	switch m.Type {
	case dom.MutationChildList:
		_, has := c.Relational()
		for _, n := range m.AddedNodes {
			if n.Type == dom.ElementNode && n.FirstChild == nil {
				ds.cbNote(n) // the common case while parsing
				if has && c.ElementMatters(n.GetAttr("class"), n.GetAttr("id")) {
					ds.cbRelational(n) // its ancestors may now match a :has() rule
				}
				continue
			}
			k, rel := 0, false
			n.Walk(func(e *dom.Node) bool {
				if e.Type == dom.ElementNode {
					ds.cbNote(e)
					if has && !rel && k < 256 {
						k++
						rel = c.ElementMatters(e.GetAttr("class"), e.GetAttr("id"))
					}
				}
				return true
			})
			if rel {
				ds.cbRelational(n)
			}
		}
		if has && m.Target != nil && m.Target.Type == dom.ElementNode {
			for _, n := range m.RemovedNodes {
				if n.Type == dom.ElementNode && c.ElementMatters(n.GetAttr("class"), n.GetAttr("id")) {
					ds.res.InvalidateElements([]*dom.Node{m.Target})
					ds.cbRelational(m.Target)
					break
				}
			}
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
			ds.cbRelational(t) // siblings, :has() ancestors (contentblock_proc.go)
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
	if ds.cb.eng != nil {
		if svc := ds.p.contentBlocker(); svc != nil {
			if e := svc.Engine(); e != ds.cb.eng {
				ds.cbRefresh(e)
				return
			}
		}
	}
	ds.userStylesFlush()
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
func (p *Page) cbBlockPageHTML(ds *docState, u *url.URL, initiator *url.URL, err error) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return errorPageHTML(u.String(), netload.ErrBlockedByClient)
	}
	// the URL the rule matched: a redirect hop's when the navigation was
	// redirected to a blocked site
	blocked := u
	var be *netload.BlockedError
	if errors.As(err, &be) && be.URL != nil {
		blocked = be.URL
	}
	p.cb.blockDoc, p.cb.blockToken, p.cb.blockURL, p.cb.blockInit = ds, hex.EncodeToString(b[:]), u, initiator
	p.cb.blockHost = blocked.Hostname()
	p.cb.blockShown.Store(ds)
	p.cb.blockThreat = false
	if page, ok := p.cbThreatPage(u, blocked); ok {
		return page // a phishing or malware list matched
	}
	// the list is named, never the rule's text (a list could write
	// anything in a regular expression)
	list := ""
	if svc := p.contentBlocker(); svc != nil {
		list = svc.DocumentList(blocked)
	}
	var fl string
	if list != "" {
		fl = `<p>` + html.EscapeString(i18n.T("contentblock.blocked_by", "Blocked by: {list}", "list", list)) + `</p>`
	}
	if blocked.String() != u.String() { // (BlockedError carries its own copy)
		fl = `<p>` + strings.Replace(html.EscapeString(i18n.T("contentblock.redirected", "The page redirected to {url}", "url", "\uE002")), "\uE002", `<code>`+html.EscapeString(truncateUTF8(blocked.Redacted(), 512))+`</code>`, 1) + `</p>` + fl
	}
	title := html.EscapeString(i18n.T("contentblock.blocked_title", "Page blocked"))
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><title>` + title + `</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15)}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555}
a.btn{display:inline-block;margin-top:12px;padding:8px 18px;background:#1a73e8;color:#fff;border-radius:4px;text-decoration:none}
a.back{margin-left:16px;color:#1a73e8}
` + internalDarkCSS + `</style></head><body><div class="box"><h1>` + title + `</h1>
<p>` + html.EscapeString(i18n.T("contentblock.blocked_text", "The content blocker prevented this page from loading: one of your filter lists marks it as an ad, tracking or malicious site.")) + `</p>
<p><code>` + html.EscapeString(truncateUTF8(u.Redacted(), 512)) + `</code></p>` + fl + `
<p><a class="btn" href="about:cbproceed?token=` + p.cb.blockToken + `">` + html.EscapeString(i18n.T("contentblock.proceed", "Proceed anyway")) + `</a></p></div></body></html>`
}

// cbProceed handles the block page's "Proceed" link: only the block page
// itself, while current, with transient user activation from input made
// after its input delay (activationAfterShown: no double-click
// clickjacking) and the unused token, may let the navigation through
// (for the rest of the session).
func (p *Page) cbProceed(req navRequest, u *url.URL) {
	ds := req.source
	if p.cbThreatBack(req, u) {
		return // the warning page's "Go back" (contentblock_threat.go)
	}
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
	host := p.cb.blockHost
	if host == "" {
		host = target.Hostname()
	}
	if p.cb.blockThreat {
		svc.AllowThreat(p.cb.threatURL) // that list entry only (a host, or a page of a shared host)
	} else {
		svc.AllowDocument(host)
	}
	init := p.cb.blockInit
	req2 := navRequest{url: target.String(), replace: true, viewSource: ds.viewSource} // view-source: stays source
	if init != nil {
		req2.initiator = init // the navigation keeps its original initiator
	}
	p.navigate(req2)
	p.notifyURL(false)
}

// isBlockedByClient reports a content-blocking error (errors.Is only: a
// server can put the error's text in a malformed Location header).
func isBlockedByClient(err error) bool {
	return err != nil && errors.Is(err, netload.ErrBlockedByClient)
}

// ---------------------------------------------------------------------------
// Scriptlets (contentblock.Engine.ScriptletsFor -> webapi.Options.Scriptlets)

// cbScriptletLogEntry tracks applied, unsupported-unknown,
// skipped-executable, and skipped-disallowed scriptlet counts per
// contentblock.Page ID for the request log panel (about:blocked).
type cbScriptletLogEntry struct {
	applied    int
	unknown    int
	skipped    int
	disallowed int
}

const maxCBScriptletLogPages = 64

var (
	cbScriptletLogMu sync.Mutex
	cbScriptletLog   = map[uint64]*cbScriptletLogEntry{}
)

func cbScriptletEntryLocked(pageID uint64) *cbScriptletLogEntry {
	if len(cbScriptletLog) >= maxCBScriptletLogPages {
		for id := range cbScriptletLog {
			if id+maxCBScriptletLogPages <= pageID {
				delete(cbScriptletLog, id)
			}
		}
		if len(cbScriptletLog) >= maxCBScriptletLogPages {
			clear(cbScriptletLog)
		}
	}
	e := cbScriptletLog[pageID]
	if e == nil {
		e = &cbScriptletLogEntry{}
		cbScriptletLog[pageID] = e
	}
	return e
}

func recordCBScriptletStats(pageID uint64, applied, unknown int) {
	if pageID == 0 || (applied == 0 && unknown == 0) {
		return
	}
	cbScriptletLogMu.Lock()
	defer cbScriptletLogMu.Unlock()
	e := cbScriptletEntryLocked(pageID)
	e.applied += applied
	e.unknown += unknown
}

func recordCBScriptletSkipped(pageID uint64) {
	if pageID == 0 {
		return
	}
	cbScriptletLogMu.Lock()
	defer cbScriptletLogMu.Unlock()
	e := cbScriptletEntryLocked(pageID)
	e.skipped++
}

func recordCBScriptletDisallowed(pageID uint64) {
	if pageID == 0 {
		return
	}
	cbScriptletLogMu.Lock()
	defer cbScriptletLogMu.Unlock()
	e := cbScriptletEntryLocked(pageID)
	e.disallowed++
}

func getCBScriptletStats(pageID uint64) (applied, unknown, skipped, disallowed int) {
	if pageID == 0 {
		return 0, 0, 0, 0
	}
	cbScriptletLogMu.Lock()
	defer cbScriptletLogMu.Unlock()
	if e := cbScriptletLog[pageID]; e != nil {
		return e.applied, e.unknown, e.skipped, e.disallowed
	}
	return 0, 0, 0, 0
}

// cbScriptlets selects the content-blocker scriptlets for ds. It returns
// nil whenever JavaScript is disabled for the document, blocking is off
// or paused for the site, or a $document exception applies ($elemhide,
// $generichide and $specifichide do not suppress scriptlets, matching uBO).
// Opaque-scheme frames (about:blank, about:srcdoc, data:, blob:) inherit
// their nearest ancestor with an http(s) URL, matching cbCosmetic.
func (ds *docState) cbScriptlets() []webapi.ScriptletCall {
	if !ds.scripting || ds.cb.page == nil || !ds.cb.page.Enabled() || ds.cb.eng == nil {
		return nil
	}
	if svc := ds.p.contentBlocker(); svc != nil {
		if paused, _ := svc.Paused(); paused {
			return nil
		}
	}
	if ds.cb.page.Flags().Document || ds.cb.flags.Document {
		return nil
	}
	u, anc := ds.url, ds.parent
	for cbOpaqueScheme(u) && anc != nil {
		u, anc = anc.url, anc.parent
	}
	if cbOpaqueScheme(u) {
		return nil
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return nil
	}
	raw := ds.cb.eng.ScriptletsFor(host)
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > webapi.MaxScriptlets {
		raw = raw[:webapi.MaxScriptlets]
	}
	out := make([]webapi.ScriptletCall, len(raw))
	for i, s := range raw {
		out[i] = webapi.ScriptletCall{
			Name:    s.Name,
			Args:    s.Args,
			Trusted: s.Trusted,
		}
	}
	return out
}
