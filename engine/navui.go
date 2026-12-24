package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html"
	"net/url"
	"sync/atomic"
	"time"

	"browser/internal/i18n"
	"browser/js"
	"browser/netload"
)

// Browser-UI integrity: what the address bar shows, who may cancel a
// pending navigation, tabs opened by pages, form resubmission on history
// traversal and reload, JavaScript dialogs and fullscreen re-entry. See
// engine/SECURITY.md, "Browser UI integrity".

// pageSec is the page-level state of this file (Page.sec).
type pageSec struct {
	// address bar (notifyURL)
	shownURL string
	shownSet bool
	shownSec PageSecurity // sent with shownURL (Config.OnSecurity)

	// Back/Forward state last reported (notifyHistory)
	histSet           bool
	histBack, histFwd bool

	// JavaScript dialogs (jsDialog), per top-level document
	dlgDoc        *docState
	dlgCount      int
	dlgSuppressed bool
	inDialog      atomic.Bool  // the loop is blocked in a dialog (Busy reports idle)
	stops         atomic.Int64 // StopScript calls (dialog time-limit handling)
	intrs         atomic.Int64 // engine interrupts (docState.interrupt: Stop, close, abort)

	// fullscreen re-entry after the user left fullscreen
	fsUserExit  time.Time
	fsExitStart time.Time // start of the window counting fsExits
	fsExits     int

	// form resubmission interstitial (confirmResubmit)
	resubDoc   *docState
	resubToken string

	// the beforeunload prompt is up (beforeunload.go)
	inUnloadPrompt bool
}

// ---------------------------------------------------------------------------
// Address bar

// browserInitiated reports a navigation started by the user through the
// browser UI (address bar, Back/Forward/Reload buttons, the resubmission
// interstitial), as opposed to one started by page content.
func (r *navRequest) browserInitiated() bool {
	return r.source == nil && r.initiator == nil && !r.pageInit && !r.openerTab
}

// shownWhilePending reports whether the address bar shows the URL of this
// navigation while it is pending (Chrome's "pending entry" rule): only
// browser-initiated navigations and the first navigation of a tab opened
// by a page are shown; a page-initiated navigation shows its URL only
// once it commits. A tab opened by window.open whose opener holds its
// window (opener != nil: popup.go) is page-initiated too: the opener can
// write into its initial document while the address bar would show the
// pending URL (Chromium stops showing it once the initial document is
// accessed; we never show it then).
func (n *pendingNav) shownWhilePending(opener bool) bool {
	return n != nil && n.u != nil && (n.req.browserInitiated() || n.req.openerTab && !opener)
}

func (n *pendingNav) displayURL() string {
	u := *n.u
	u.User = nil // credentials in the URL are used, never shown (httpauth.go)
	if n.req.viewSource {
		return "view-source:" + u.String()
	}
	return u.String()
}

// notifyURL tells the UI (Config.OnURL) the URL it must show: the URL of
// a pending browser-initiated navigation while there is one, else the
// committed URL of the current document. force re-sends an unchanged URL
// (after every commit and every Navigate call, so a URL the UI showed
// optimistically is always corrected). Config.OnSecurity gets the state
// of what is shown: for a pending URL, PageSecurity.Pending with the
// committed document's state (engine/SECURITY.md "Browser UI
// integrity").
func (p *Page) notifyURL(force bool) {
	s := p.urlStr
	if p.cur != nil && p.cur.viewSource && s != "" {
		s = "view-source:" + s // as Chrome shows a committed source view
	}
	p.mu.Lock()
	nav := p.nav
	p.mu.Unlock()
	var ps PageSecurity
	if p.cur != nil {
		ps = p.cur.bf.sec // the committed document (bfcache.go, neterror.go)
	}
	if nav.shownWhilePending(p.rel.snap.Load() != nil) {
		// nothing delivered yet: the security state is that of the
		// document on screen, which is still running
		ps = PageSecurity{Pending: true, Committed: CommittedDoc{URL: s, ErrorPage: ps.ErrorPage, CertError: ps.CertError}}
		if p.histIdx >= 0 && p.histIdx < len(p.hist) && p.hist[p.histIdx].initial {
			ps.Committed = CommittedDoc{} // a new tab's initial empty document: nothing on screen
		}
		s = nav.displayURL()
	}
	if !force && p.sec.shownSet && s == p.sec.shownURL && ps == p.sec.shownSec {
		return
	}
	p.sec.shownURL, p.sec.shownSet, p.sec.shownSec = s, true, ps
	if p.cfg.OnSecurity != nil {
		p.cfg.OnSecurity(s, ps)
	}
	if p.cfg.OnURL != nil {
		p.cfg.OnURL(s)
	}
}

// pageNavBlocked reports (and logs) a page-initiated navigation that
// would cancel a pending browser-initiated one: the user's navigation
// wins, so a page cannot replace the document the user asked for with
// its own while the address bar shows the user's URL.
func (p *Page) pageNavBlocked(req navRequest, u *url.URL) bool {
	if req.browserInitiated() {
		return false
	}
	p.mu.Lock()
	pend := p.nav
	p.mu.Unlock()
	if pend == nil || !pend.req.browserInitiated() {
		return false
	}
	p.console("warn", "Navigation to '"+redactURL(u)+"' was ignored: a navigation started by the user is pending")
	return true
}

// NavigateFrom starts the first navigation of a tab that another page
// opened (Config.OnNewTab): initiator is the opener document's URL, so the
// request is page-initiated (Sec-Fetch-Site, Referer and SameSite are
// computed against the opener, and the top-level navigation policy
// applies again). An unparsable initiator is treated as an opaque
// (cross-site) one.
func (p *Page) NavigateFrom(rawURL, initiator string) {
	p.navigateFromRef(rawURL, initiator, "")
}

// navigateFromRef is NavigateFrom with a referrer policy (referrer.go).
func (p *Page) navigateFromRef(rawURL, initiator, refPolicy string) {
	init, err := netload.ParseURL(initiator)
	if err != nil || init == nil {
		init, _ = url.Parse("about:blank")
	}
	p.post("navigation", func() {
		p.navigate(navRequest{url: rawURL, initiator: init, openerTab: true, refPolicy: refPolicy})
		p.notifyURL(true)
	})
}

// NewTabRequest is a new tab requested by a page (Config.OnNewTab).
type NewTabRequest struct {
	URL       string  // absolute URL that passed the top-level navigation policy
	Initiator string  // URL of the opener document (pass to Page.NavigateFrom)
	Sandbox   Sandbox // sandboxing flags the new top-level context inherits (On=false: none)
	// Popup is the browsing context window.open created (nil for links
	// and forms): start the tab with Page.NavigateNewTab (popup.go).
	Popup *PopupLink
	// ReferrerPolicy is the referrer policy of the navigation (the
	// link's referrerpolicy or rel=noreferrer, else the opener
	// document's); Page.NavigateNewTab applies it.
	ReferrerPolicy string
}

func (p *Page) canOpenTabs() bool {
	return p.cfg.OnNewTab != nil || p.cfg.OnOpenTab != nil || p.cfg.OnOpenSandboxedTab != nil
}

// ---------------------------------------------------------------------------
// Form resubmission

var errConfirmResubmit = errors.New("confirm form resubmission")

// confirmResubmit replaces a history traversal to (or a reload of) an
// entry created by a POST with an interstitial: the POST body is never
// sent again without the user's confirmation (Chrome's "Confirm Form
// Resubmission" page). The interstitial commits at the entry (its URL is
// the entry URL) in an opaque origin, with a single-use token for its
// "Continue" link (resubmitAction).
func (p *Page) confirmResubmit(idx int, traversal, pageInit bool) {
	if idx < 0 || idx >= len(p.hist) {
		return
	}
	e := p.hist[idx]
	req := navRequest{url: e.url.String(), traversal: traversal, histIdx: idx, reload: !traversal, pageInit: pageInit}
	if p.pageNavBlocked(req, e.url) {
		return
	}
	p.cancelNav()
	nav := &pendingNav{req: req, u: e.url, cancel: func() {}}
	p.commit(nav, nil, errConfirmResubmit)
}

// resubmitPageHTML builds the interstitial for ds (the committed
// interstitial document) and arms its token.
func (p *Page) resubmitPageHTML(ds *docState, u *url.URL) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return errorPageHTML(u.String(), errConfirmResubmit)
	}
	p.sec.resubDoc, p.sec.resubToken = ds, hex.EncodeToString(b[:])
	title := html.EscapeString(i18n.T("navui.resubmit_title", "Confirm Form Resubmission"))
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><title>` + title + `</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15)}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555}
a.btn{display:inline-block;margin-top:12px;padding:8px 18px;background:#1a73e8;color:#fff;border-radius:4px;text-decoration:none}
` + internalDarkCSS + `</style></head><body><div class="box"><h1>` + title + `</h1>
<p>` + html.EscapeString(i18n.T("navui.resubmit_text", "This page needs data that you entered earlier. You can send this data again, but by doing so you will repeat any action this page previously performed.")) + `</p>
<p><code>` + html.EscapeString(u.Redacted()) + `</code></p>
<p><a class="btn" href="about:resubmit?token=` + p.sec.resubToken + `">` + html.EscapeString(i18n.T("common.continue", "Continue")) + `</a></p></div></body></html>`
}

// interstitialInputDelay is the input protection of the browser's own
// interstitial pages (the content-blocking block page, form
// resubmission): their action needs a user activation made at least
// this long after the page was first shown, so the second click of a
// double click, or a click timed by the page that caused the
// interstitial, cannot land on its button (like Chromium's
// InputEventActivationProtector, 500 ms, on prompts and bubbles).
const interstitialInputDelay = 500 * time.Millisecond

// activationAfterShown reports whether ds has transient activation from
// an input event that came interstitialInputDelay or more after ds was
// first shown.
func (ds *docState) activationAfterShown() bool {
	return ds != nil && !ds.shownAt.IsZero() && ds.hasTransientActivation() &&
		ds.lastActivation.Sub(ds.shownAt) >= interstitialInputDelay
}

// resubmitAction handles the interstitial's "Continue" link: only the
// interstitial document itself, while it is current, with transient user
// activation (activationAfterShown) and the unused token may trigger the POST, which then runs
// as a reload of the entry initiated by the document that first sent it.
func (p *Page) resubmitAction(req navRequest, u *url.URL) {
	ds := req.source
	ok := ds != nil && ds == p.cur && ds == p.sec.resubDoc && p.sec.resubToken != "" &&
		u.Query().Get("token") == p.sec.resubToken && ds.activationAfterShown() &&
		p.histIdx >= 0 && p.histIdx < len(p.hist) && p.hist[p.histIdx].docGen == ds.gen &&
		p.hist[p.histIdx].method == "POST"
	if !ok {
		p.console("error", "not allowed to resubmit a form: "+redactURL(u))
		return
	}
	p.sec.resubToken = ""
	ds.consumeActivation()
	e := p.hist[p.histIdx]
	// The POST is sent again as its document sent it: with the original
	// initiator (an opaque one if unknown), so the user's confirmation
	// never upgrades a cross-site POST to a browser-initiated request
	// (Sec-Fetch-Site: none, SameSite=Strict cookies, no private
	// network checks).
	init := e.initiator
	if init == nil {
		init, _ = url.Parse("about:blank")
	}
	p.navigate(navRequest{url: e.url.String(), method: "POST", body: e.body, contentType: e.contentType, reload: true, initiator: init})
	p.notifyURL(false)
}

// ---------------------------------------------------------------------------
// JavaScript dialogs

// DialogRequest is an alert/confirm/prompt shown by a page
// (Config.OnJSDialog). The handler runs on the page's event loop, which
// stays blocked (as in browsers) until it returns.
type DialogRequest struct {
	// Kind is "alert", "confirm", "prompt" or "beforeunload" (the
	// browser's "Leave site?" prompt, beforeunload.go: no page text; OK
	// leaves, Cancel stays).
	Kind    string
	Message string // page text (untrusted; at most maxDialogText bytes)
	Default string // prompt default value
	// Reload: a beforeunload prompt for a reload ("Reload site?").
	Reload bool
	// Origin is the serialized origin of the document ("null" for opaque
	// origins); the UI shows "<origin> says".
	Origin string
	// OfferSuppress asks the UI to offer "Prevent this page from creating
	// additional dialogs" (this page already showed a dialog).
	OfferSuppress bool
	// Closed is closed when the page closes: the handler must then
	// return at once.
	Closed <-chan struct{}
}

// DialogResult answers a DialogRequest.
type DialogResult struct {
	OK       bool   // OK (true) or Cancel/dismissed (false)
	Value    string // prompt text
	Suppress bool   // the user chose to block further dialogs of this page
	// Abort means the UI dismissed the dialog because the user navigated,
	// reloaded, stopped or closed the tab: the script is terminated and
	// further dialogs of the document are suppressed, so the user's action
	// can run.
	Abort bool
}

const maxDialogText = 16 << 10

// jsDialog implements alert/confirm/prompt for ds (host.Dialog).
//
// Abuse protections, as in Chrome: dialogs from cross-origin subframes
// and from sandboxed documents without allow-modals are ignored; once
// the page has shown a dialog the UI may offer to suppress further ones
// (until the next top-level document); a fullscreen page leaves
// fullscreen first. Without a UI handler (headless) the answer is
// negative: confirm() is false and prompt() is null.
func (p *Page) jsDialog(ds *docState, kind, msg, def string) (string, bool) {
	if ds == nil || ds.unloaded || p.cur == nil || ds.top() != p.cur {
		return "", false
	}
	// no dialogs while the document (or an ancestor) is being unloaded
	// (HTML "cannot show simple dialogs"; Chrome ignores them): the
	// departing page must not block the user's navigation, or show its
	// text under the URL the user is going to
	for d, i := ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		if d.unloading {
			p.console("warn", "Blocked "+kind+"() during beforeunload, pagehide or unload.")
			return "", false
		}
	}
	top := ds.top()
	if ds.parent != nil && !ds.org.SameOrigin(top.org) {
		p.console("warn", "A different origin subframe tried to create a JavaScript dialog ("+kind+"). This is not allowed.")
		return "", false
	}
	if ds.sandbox.on && !ds.sandbox.modals {
		p.console("warn", "Ignored call to '"+kind+"()'. The document is sandboxed, and the 'allow-modals' keyword is not set.")
		return "", false
	}
	if p.sec.dlgDoc != top {
		p.sec.dlgDoc, p.sec.dlgCount, p.sec.dlgSuppressed = top, 0, false
	}
	if p.sec.dlgSuppressed {
		return "", false
	}
	msg = truncateUTF8(msg, maxDialogText)
	def = truncateUTF8(def, maxDialogText)
	if p.cfg.OnJSDialog == nil && p.cfg.OnDialog == nil && !p.agentDialogsWanted() {
		p.console("info", "["+kind+"] "+msg)
		return "", kind == "alert"
	}
	p.exitFullscreen(true) // never a dialog over a fullscreen page
	p.sec.dlgCount++
	req := DialogRequest{Kind: kind, Message: msg, Default: def, Origin: ds.org.Serialize(),
		OfferSuppress: p.sec.dlgCount > 1, Closed: p.quit}
	start := time.Now()
	stops, intrs := p.sec.stops.Load(), p.sec.intrs.Load()
	p.sec.inDialog.Store(true)
	var r DialogResult
	func() {
		defer p.sec.inDialog.Store(false)
		if ar, ok := p.agentDialog(req); ok { // agentapi.go
			r = ar
			return
		}
		if p.cfg.OnJSDialog != nil {
			r = p.cfg.OnJSDialog(req)
			return
		}
		r.Value, r.OK = p.cfg.OnDialog(kind, msg, def)
	}()
	p.afterDialog(ds, start, stops, intrs, r.Abort)
	if r.Suppress || r.Abort {
		p.sec.dlgSuppressed = true
	}
	if !r.OK || r.Abort {
		return "", false
	}
	if kind != "prompt" {
		r.Value = ""
	}
	return r.Value, true
}

// afterDialog keeps the time the user spent on a dialog out of the
// script time limit and the unresponsive-page detection: the hang clock
// restarts, and a time-limit interrupt that fired while the dialog was
// open (the task started less than ScriptTimeLimit before the dialog) is
// cleared, unless the user stopped the script or the engine interrupted
// it for another reason (the page was closed) meanwhile: js.Runtime
// cannot clear one interrupt reason only, so any other interrupt keeps
// the pending one. abort terminates the script instead.
func (p *Page) afterDialog(ds *docState, start time.Time, stops, intrs int64, abort bool) {
	rt := scriptRuntime(ds)
	if abort {
		ds.interrupt("dialog dismissed by the user")
		return
	}
	waited := time.Since(start)
	busy := p.busySince.Load()
	if busy == 0 || waited < 50*time.Millisecond {
		return
	}
	taskStart := time.Unix(0, busy)
	limit := p.cfg.ScriptTimeLimit
	if rt != nil && p.sec.stops.Load() == stops && p.sec.intrs.Load() == intrs && start.Sub(taskStart) < limit && time.Since(taskStart) >= limit {
		rt.ClearInterrupt()
	}
	p.busySince.CompareAndSwap(busy, busy+int64(waited))
}

func scriptRuntime(ds *docState) *js.Runtime {
	if w, ok := ds.win.(interface{ Runtime() *js.Runtime }); ok {
		return w.Runtime()
	}
	return nil
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

// ---------------------------------------------------------------------------
// Fullscreen re-entry

// fsReentryDelay is the minimum time between the user leaving fullscreen
// (Escape, F11, the window manager) and a page entering it again; it
// doubles with every further user exit within fsExitWindow (up to 16x).
var (
	fsReentryDelay = time.Second
	fsExitWindow   = time.Minute
)

// noteUserFullscreenExit records that the user left fullscreen: the
// transient activation of every document is consumed (a gesture made
// before the exit cannot re-enter) and re-entry is rate-limited.
func (p *Page) noteUserFullscreenExit() {
	now := time.Now()
	if now.Sub(p.sec.fsExitStart) > fsExitWindow {
		p.sec.fsExitStart, p.sec.fsExits = now, 0
	}
	p.sec.fsExits++
	p.sec.fsUserExit = now
	if p.cur != nil {
		queue := []*docState{p.cur}
		for i := 0; i < len(queue) && i < 4*maxFramesPerPage; i++ {
			queue[i].lastActivation = time.Time{}
			queue = append(queue, queue[i].childFrames()...)
		}
	}
}

// fullscreenReentryBlocked reports whether a page may not enter
// fullscreen yet after a user exit.
func (p *Page) fullscreenReentryBlocked() bool {
	if p.sec.fsUserExit.IsZero() {
		return false
	}
	d := fsReentryDelay << min(max(p.sec.fsExits-1, 0), 4)
	return time.Since(p.sec.fsUserExit) < d
}
