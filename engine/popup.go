package engine

// window.open WindowProxies and window.opener across pages.
//
// A tab opened by window.open is its own Page (own event loop goroutine,
// own JS runtime), so the opener and the popup see each other through the
// cross-origin WindowProxy of webapi/winproxy.go, backed here by a
// goroutine-safe snapshot of each related browsing context (bcSnap): the
// active document's script window (only used to queue tasks), committed
// URL and effective origin, closed state and opener. No page ever touches
// another page's documents or JS heap.
//
//   - window.open of a new tab creates the popup's bcSnap on the opener's
//     loop and hands it to the UI in NewTabRequest.Popup; the UI creates
//     the tab and calls Page.NavigateNewTab, which attaches it to the new
//     Page (same profile and loader only: private and normal windows never
//     relate). window.open returns a proxy right away (the tab may not
//     exist yet: messages to it are dropped until its first document).
//   - The opener side is the opener page's top-level context (it follows
//     the opener's navigations) or, when a frame called window.open, that
//     frame document's context (held weakly; closed when the document
//     goes away).
//   - A relationship is severed by bumping the snapshot's epoch: every
//     bcRef taken before then reads closed, and the popup's opener becomes
//     null. That happens when Cross-Origin-Opener-Policy requires a
//     browsing context group switch (relCommit) and when the page closes.
//   - Named popups (window.open(url, name)) are remembered by the opener
//     page and reused (navigated) while open.
//
// Bounds: postMessage queues per context (webapi.RemoteInbox) and the
// sender's page message budget; named popups, opened popups and frame
// contexts per page are capped; popups need transient user activation
// (openTab), as before.

import (
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"browser/internal/coi"
	"browser/internal/csp"
	"browser/internal/origin"
	"browser/netload"
	"browser/profile"
	"browser/webapi"
)

// PopupLink is the browsing context a window.open call created for a new
// tab (NewTabRequest.Popup): pass the request to Page.NavigateNewTab so
// the new page takes it over (window.opener, the opener's WindowProxy).
type PopupLink struct{ s *bcSnap }

// Discard tells the opener that the tab will not be created (the UI
// refused it): the WindowProxy reads closed.
func (l *PopupLink) Discard() {
	if l == nil || l.s == nil {
		return
	}
	l.s.mu.Lock()
	if !l.s.attached {
		l.s.attached, l.s.closed, l.s.opener = true, true, nil
	}
	l.s.mu.Unlock()
}

type namedPopup struct {
	ref bcRef
	org origin.Origin // origin of the document that opened the named popup
}

// relState is a page's part in window.open relationships. Fields other
// than snap are used on the page's loop goroutine only.
type relState struct {
	snap    atomic.Pointer[bcSnap] // this page's top-level context (nil until needed)
	pending *bcSnap                // the context window.open is creating (openTab takes it)
	named   map[string]namedPopup  // popups opened by name
	kids    []bcRef                // popups opened with an opener
	frames  map[uint64]*bcSnap     // contexts of frame documents (by docState.gen)
	coop    coi.OpenerPolicyValue  // Cross-Origin-Opener-Policy of the active top-level document (coi.go)
	coopOrg origin.Origin
}

const (
	maxNamedPopups = 64
	maxRelFrames   = 64
)

// bcSnap is the goroutine-safe snapshot of one browsing context.
type bcSnap struct {
	mu       sync.Mutex
	page     *Page          // owning page (nil before attach and after close)
	frame    bool           // a frame document's context (fwin), else a page's top level (win)
	win      *webapi.Window // script window of the active top-level document
	fwin     weak.Pointer[webapi.Window]
	url      *url.URL
	org      origin.Origin
	closed   bool
	attached bool // a page took the context over (or tried: NavigateNewTab)
	epoch    uint64
	opener   *bcRef
	// scriptOpened: created by window.open (window.close() may close it)
	scriptOpened bool
	// navigated: the popup committed its first document (before that
	// it is the initial about:blank, whose COOP is initCOOP/initOrg)
	navigated bool
	initCOOP  coi.OpenerPolicyValue
	initOrg   origin.Origin
	// isolated: the active document is cross-origin isolated (coi.go);
	// read through bcRef.CrossOriginIsolated
	isolated bool
	// initCSP / initSelf: the opener's CSP list and 'self', inherited by
	// the popup's first document if it is a local-scheme one
	// (Page.cspPopupInit); set at creation, never changed
	initCSP  *csp.List
	initSelf csp.Self
	profile  *profile.Profile
	loader   *netload.Loader
	inbox    webapi.RemoteInbox
	// early: a location assignment made before a page took the context
	// over (window.open('') then popup.location = url, as MSAL does); it
	// runs after the tab's first navigation starts
	early *navRequest
}

// bcRef is a reference to a browsing context taken at one epoch; it
// implements webapi.RemoteWindow and is its own (comparable) key.
type bcRef struct {
	s     *bcSnap
	epoch uint64
}

var _ webapi.RemoteWindow = bcRef{}

func (r bcRef) Key() any { return r }

// livePage returns the context's page if the reference is still valid.
func (r bcRef) livePage() *Page {
	if r.s == nil {
		return nil
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.closed || r.s.epoch != r.epoch {
		return nil
	}
	return r.s.page
}

func (r bcRef) Window() *webapi.Window {
	if r.s == nil {
		return nil
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.closed || r.s.epoch != r.epoch {
		return nil
	}
	if r.s.frame {
		return r.s.fwin.Value()
	}
	return r.s.win
}

func (r bcRef) Closed() bool {
	if r.s == nil {
		return true
	}
	r.s.mu.Lock()
	closed := r.s.closed || r.s.epoch != r.epoch
	frame := r.s.frame
	r.s.mu.Unlock()
	if !closed && frame {
		w := r.s.fwin.Value()
		closed = w == nil || w.Detached()
	}
	return closed
}

func (r bcRef) Location() (*url.URL, origin.Origin, bool) {
	if r.s == nil {
		return nil, origin.Origin{}, false
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return r.s.url, r.s.org, r.s.url != nil
}

func (r bcRef) Opener() webapi.RemoteWindow {
	if r.s == nil {
		return nil
	}
	r.s.mu.Lock()
	op := r.s.opener
	r.s.mu.Unlock()
	if op == nil {
		return nil
	}
	return *op
}

func (r bcRef) Inbox() *webapi.RemoteInbox { return &r.s.inbox }

// hostDoc returns the document of a webapi host of this engine.
func hostDoc(h webapi.Host) *docState {
	if wh, ok := h.(webHost); ok && wh.host != nil {
		return wh.ds
	}
	return nil
}

// openedBy reports whether src's browsing context is the context's
// opener (the opener may navigate and close its popup even when
// sandboxed: HTML "one permitted sandboxed navigator").
func (r bcRef) openedBy(src *docState) bool {
	op, ok := r.Opener().(bcRef)
	if !ok || op.Closed() {
		return false
	}
	return op == src.p.relSelf(src)
}

// familiarWith reports whether src may act on r (navigate or close):
// src opened r, src is same-origin with r's current document or opener,
// or r is the opener of src's top-level browsing context.
func (r bcRef) familiarWith(src *docState) bool {
	if r.openedBy(src) {
		return true
	}
	if _, org, ok := r.Location(); ok && src.org.SameOrigin(org) {
		return true
	}
	if op, ok := r.Opener().(bcRef); ok && !op.Closed() {
		if _, opOrg, ok := op.Location(); ok && src.org.SameOrigin(opOrg) {
			return true
		}
	}
	if top := src.top(); top != nil {
		if op, ok := src.p.relSelf(top).Opener().(bcRef); ok && !op.Closed() && op == r {
			return true
		}
	}
	return false
}

// Navigate implements webapi.RemoteWindow: a page-initiated top-level
// navigation of the context's page with src as initiator. Runs on src's
// loop.
func (r bcRef) Navigate(from webapi.Host, raw string, replace bool) {
	src := hostDoc(from)
	if src == nil || !src.current() || src.url == nil {
		return
	}
	u, err := netload.ParseURL(raw)
	if err != nil || u == nil || strings.EqualFold(u.Scheme, "javascript") {
		return
	}
	if err := navigationAllowed(src.url, u, true); err != nil {
		src.p.console("error", err.Error()+": "+redactURL(u))
		return
	}
	if src.sandbox.on && !r.openedBy(src) {
		src.p.console("error", "Unsafe attempt to navigate a window of another page from a sandboxed frame: "+redactURL(u))
		return
	}
	if !r.familiarWith(src) {
		src.p.console("error", "Unsafe attempt to navigate an unrelated window: "+redactURL(u))
		return
	}
	if r.s.frame {
		return // frame contexts of other pages are only messaged
	}
	p := r.livePage()
	init := *src.url
	target := u.String()
	pol := src.ref.policy // the source document's referrer policy (referrer.go)
	if p == nil && r.early(navRequest{url: target, initiator: &init, replace: replace, refPolicy: pol}) {
		return
	}
	if p == nil || p == src.p {
		return
	}
	p.post("navigation", func() {
		p.navigate(navRequest{url: target, initiator: &init, replace: replace, refPolicy: pol})
	})
}

// early keeps req for a context no page took over yet (the UI is still
// creating the tab); false if the context is attached or gone.
func (r bcRef) early(req navRequest) bool {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.attached || r.s.closed || r.s.epoch != r.epoch {
		return false
	}
	r.s.early = &req
	return true
}

// Close implements webapi.RemoteWindow (otherWindow.close()).
func (r bcRef) Close(from webapi.Host) {
	src := hostDoc(from)
	if src == nil || !src.current() || r.s.frame {
		return
	}
	if src.sandbox.on && !r.openedBy(src) {
		return
	}
	if !r.familiarWith(src) {
		return
	}
	r.s.mu.Lock()
	ok := r.s.scriptOpened
	r.s.mu.Unlock()
	if !ok {
		src.p.console("warn", "Scripts may close only the windows that were opened by them.")
		return
	}
	r.s.requestClose(r.epoch)
}

// Focus implements webapi.RemoteWindow: the UI shows the context's tab,
// only while the caller has transient user activation (no pop-unders).
func (r bcRef) Focus(from webapi.Host) {
	src := hostDoc(from)
	if src == nil || !src.current() || (src.sandbox.on && !r.openedBy(src)) || !r.familiarWith(src) {
		return
	}
	if !src.consumeActivation() {
		return
	}
	if p := r.livePage(); p != nil && p.cfg.OnScriptFocus != nil {
		p.cfg.OnScriptFocus()
	}
}

// requestClose asks the UI to close the context's tab
// (Config.OnScriptClose); the context reads closed from now on.
func (s *bcSnap) requestClose(epoch uint64) {
	s.mu.Lock()
	p := s.page
	if s.closed || s.epoch != epoch || p == nil || p.cfg.OnScriptClose == nil {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	p.cfg.OnScriptClose()
}

// relSelf returns ds's browsing context as other pages see it, creating
// its snapshot on first use. Loop goroutine.
func (p *Page) relSelf(ds *docState) bcRef {
	if ds.parent == nil {
		s := p.rel.snap.Load()
		if s == nil {
			s = &bcSnap{page: p, attached: true, navigated: true, profile: p.cfg.Profile, loader: p.loader, url: ds.url, org: ds.org,
				isolated: ds.coi.isolated}
			if w, ok := ds.win.(*webWindow); ok {
				s.win = w.Window
			}
			if !p.rel.snap.CompareAndSwap(nil, s) {
				s = p.rel.snap.Load()
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return bcRef{s: s, epoch: s.epoch}
	}
	if s := p.rel.frames[ds.gen]; s != nil {
		return bcRef{s: s}
	}
	if p.rel.frames == nil {
		p.rel.frames = map[uint64]*bcSnap{}
	}
	if len(p.rel.frames) >= maxRelFrames {
		for g, s := range p.rel.frames {
			if (bcRef{s: s}).Closed() {
				delete(p.rel.frames, g)
			}
		}
	}
	s := &bcSnap{page: p, frame: true, attached: true, navigated: true, profile: p.cfg.Profile, loader: p.loader, url: ds.url, org: ds.org,
		isolated: ds.coi.isolated}
	if w, ok := ds.win.(*webWindow); ok {
		s.fwin = weak.Make(w.Window)
	}
	if len(p.rel.frames) < 4*maxRelFrames {
		p.rel.frames[ds.gen] = s
	}
	return bcRef{s: s}
}

// newPopupSnap creates the context of a tab ds opens with window.open.
// Loop goroutine.
func (p *Page) newPopupSnap(ds *docState, noopener bool) *bcSnap {
	s := &bcSnap{scriptOpened: true, profile: p.cfg.Profile, loader: p.loader, org: ds.org}
	s.url, _ = url.Parse("about:blank")
	// the creator's policy container, also with noopener (HTML "create a
	// new top-level browsing context": the creator is the opener's document)
	s.initCSP, s.initSelf = ds.cspList(), ds.cspSelf()
	if !noopener {
		op := p.relSelf(ds)
		s.opener = &op
		// the popup's initial about:blank inherits the opener's top-level
		// COOP when the opener is same origin with its top level (HTML)
		if top := ds.top(); top != nil {
			s.initCOOP = coi.PopupInitialPolicy(p.rel.coop, ds.org.SameOrigin(top.org))
		}
		s.initOrg = ds.org
	}
	return s
}

// takePopupLink hands the context window.open is creating to the new tab
// request (policy.go openTab); nil for links and forms.
func (p *Page) takePopupLink() *PopupLink {
	s := p.rel.pending
	p.rel.pending = nil
	if s == nil {
		return nil
	}
	return &PopupLink{s: s}
}

// relNamed returns the open popup this page opened with name if ds is
// allowed to reuse it (same origin as the opener, or ds itself opened
// it; sandboxed frames cannot hijack another document's named popup).
func (p *Page) relNamed(ds *docState, name string) (bcRef, bool) {
	np, ok := p.rel.named[name]
	if !ok {
		return bcRef{}, false
	}
	if np.ref.Closed() {
		delete(p.rel.named, name)
		return bcRef{}, false
	}
	if ds == nil || (!np.ref.openedBy(ds) && (ds.sandbox.on || !ds.org.SameOrigin(np.org))) {
		return bcRef{}, false
	}
	return np.ref, true
}

// relOpened records a popup opened with an opener (named: also by name).
func (p *Page) relOpened(ds *docState, name string, r bcRef) {
	live := p.rel.kids[:0]
	for _, k := range p.rel.kids {
		if !k.Closed() {
			live = append(live, k)
		}
	}
	p.rel.kids = live
	if len(p.rel.kids) < maxNamedPopups {
		p.rel.kids = append(p.rel.kids, r)
	}
	if name == "" || strings.EqualFold(name, "_blank") {
		return
	}
	if p.rel.named == nil {
		p.rel.named = map[string]namedPopup{}
	}
	if len(p.rel.named) >= maxNamedPopups {
		for n, k := range p.rel.named {
			if k.ref.Closed() {
				delete(p.rel.named, n)
			}
		}
	}
	if len(p.rel.named) < maxNamedPopups {
		p.rel.named[name] = namedPopup{ref: r, org: ds.org}
	}
}

// NavigateNewTab starts a tab opened by a page (Config.OnNewTab): it
// takes over the request's window.open context, if any, then navigates
// like NavigateFrom. A context is taken only by a page of the opener's
// profile and loader; otherwise the opener sees it closed.
func (p *Page) NavigateNewTab(r NewTabRequest) {
	var early *navRequest
	if r.Popup != nil && r.Popup.s != nil {
		early = p.attachPopup(r.Popup.s)
	}
	p.navigateFromRef(r.URL, r.Initiator, r.ReferrerPolicy)
	if early != nil {
		req := *early
		p.post("navigation", func() { p.navigate(req) })
	}
}

// attachPopup makes s the page's top-level context; it returns the
// location assignment made before (nil if none).
func (p *Page) attachPopup(s *bcSnap) *navRequest {
	s.mu.Lock()
	if s.attached {
		s.mu.Unlock()
		return nil
	}
	s.attached = true
	early := s.early
	s.early = nil
	ok := !s.closed && s.profile == p.cfg.Profile && s.loader == p.loader && p.rel.snap.CompareAndSwap(nil, s)
	if ok {
		s.page = p
	} else {
		s.closed, s.opener, early = true, nil, nil
	}
	s.mu.Unlock()
	if ok {
		p.post("popup", func() { p.relInstalled(p.cur) })
	}
	return early
}

// relInstalled updates the snapshot when ds became the page's active
// top-level document (install). Loop goroutine.
func (p *Page) relInstalled(ds *docState) {
	s := p.rel.snap.Load()
	if s == nil || ds == nil {
		return
	}
	var w *webapi.Window
	if ww, ok := ds.win.(*webWindow); ok {
		w = ww.Window
	}
	s.mu.Lock()
	if s.page == p {
		s.win, s.url, s.org, s.isolated = w, ds.url, ds.org, ds.coi.isolated
	}
	s.mu.Unlock()
}

// relURL updates the snapshot's URL (setURL: pushState, fragment
// navigations). Loop goroutine.
func (p *Page) relURL() {
	s := p.rel.snap.Load()
	if s == nil || p.cur == nil {
		return
	}
	s.mu.Lock()
	if s.page == p {
		s.url = p.cur.url
	}
	s.mu.Unlock()
}

// relShutdown closes the page's contexts (Page shutdown, loop goroutine):
// proxies in other pages read closed and keep nothing of this page alive.
func (p *Page) relShutdown() {
	if s := p.rel.snap.Load(); s != nil {
		s.mu.Lock()
		s.closed, s.win, s.page, s.opener = true, nil, nil, nil
		s.mu.Unlock()
	}
	for _, s := range p.rel.frames {
		s.mu.Lock()
		s.closed, s.page = true, nil
		s.mu.Unlock()
	}
	p.rel.frames, p.rel.named, p.rel.kids, p.rel.pending = nil, nil, nil, nil
}

// relRelated reports whether the page has a live opener or opened popups
// that still have it as opener (back/forward cache blocker
// "related-active-contents", as in Chromium). Loop goroutine.
func (p *Page) relRelated() bool {
	s := p.rel.snap.Load()
	if s == nil {
		return false
	}
	s.mu.Lock()
	op, epoch := s.opener, s.epoch
	s.mu.Unlock()
	if op != nil && !op.Closed() {
		return true
	}
	self := bcRef{s: s, epoch: epoch}
	for _, k := range p.rel.kids {
		if k.Closed() {
			continue
		}
		if o, ok := k.Opener().(bcRef); ok && (o == self || o.s.frame && o.s.page == p) {
			return true
		}
	}
	return false
}

// relCommit runs when the top-level document ds commits from a navigation
// response (before install): it records the document's
// Cross-Origin-Opener-Policy (ds.coi.coop, coi.go: same-origin with a
// COEP compatible with isolation is same-origin-plus-COEP) and severs the
// page's relationships when the policies require a browsing context group
// switch (HTML "check if COOP values require a browsing context group
// switch"). Loop goroutine.
func (p *Page) relCommit(ds *docState, resp *netload.Response, err error) {
	v := coi.OpenerUnsafeNone
	if err == nil && resp != nil {
		v = ds.coi.coop.Value
	}
	cur, curOrg := p.rel.coop, p.rel.coopOrg
	initial := false
	s := p.rel.snap.Load()
	if s != nil {
		s.mu.Lock()
		if !s.navigated {
			if aboutName(ds.url) == "blank" {
				s.mu.Unlock()
				return // still the popup's initial about:blank
			}
			initial, cur, curOrg = true, s.initCOOP, s.initOrg
			s.navigated = true
		}
		s.mu.Unlock()
	}
	p.rel.coop, p.rel.coopOrg = v, ds.org
	// A cross-origin top-level navigation must not inherit the previous
	// origin's named popups.
	if !initial && !ds.org.SameOrigin(curOrg) {
		p.rel.named = nil
	}
	if s != nil && coi.RequiresBCGSwitch(initial, cur, curOrg, v, ds.org) {
		p.relSever(s)
	}
}

// relSever severs every relationship of the page: references taken
// before read closed, its window.opener becomes null.
func (p *Page) relSever(s *bcSnap) {
	s.mu.Lock()
	s.epoch++
	s.opener = nil
	s.mu.Unlock()
	p.rel.named, p.rel.kids = nil, nil
}

// parseCOOP returns the Cross-Origin-Opener-Policy value of a response's
// header fields (internal/coi; tests).
func parseCOOP(vals []string) string {
	v, _ := coi.ParseOpenerPolicyValue(vals)
	return v.String()
}

// CrossOriginIsolated reports whether the context's active document is
// cross-origin isolated (an optional RemoteWindow extension: SharedArrayBuffer
// may only be posted within an isolated browsing context group).
func (r bcRef) CrossOriginIsolated() bool {
	if r.s == nil {
		return false
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return r.s.isolated && !r.s.closed && r.s.epoch == r.epoch
}
