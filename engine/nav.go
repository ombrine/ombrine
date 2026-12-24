package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"weak"

	"browser/dom"
	"browser/internal/origin"
	"browser/netload"
)

// navRequest describes a navigation.
type navRequest struct {
	url         string
	method      string // "" = GET
	body        []byte
	contentType string
	replace     bool
	traversal   bool // history traversal to entry histIdx
	histIdx     int
	initiator   *url.URL
	// source is the initiating document (nil for browser-initiated
	// navigations: address bar, history traversal, reload). Its
	// effective origin authorizes javascript: URLs and is inherited by
	// about:blank documents (navsec.go).
	source     *docState
	srcdoc     *string // iframe srcdoc navigation
	userTyped  bool
	reload     bool
	viewSource bool
	reader     *readerReq // the reader view of the URL (reader.go)
	// pageInit marks a page-initiated navigation without a source
	// document (history.back(), location.reload() of the top level).
	pageInit bool
	// openerTab is the first navigation of a tab opened by a page
	// (Page.NavigateFrom): page-initiated, but shown while pending.
	openerTab bool
	// unloadAsked: beforeunload already ran for this navigation (a
	// history traversal asks before choosing the back/forward cache)
	unloadAsked bool
	// formSubmit: a form submission (CSP form-action also applies to
	// its redirects, cspFormRedirectsAllowed)
	formSubmit bool
	// refPolicy: the initiating element's referrer policy ("" = the
	// source document's; referrer.go referrerPolicy)
	refPolicy string
}

type pendingNav struct {
	req    navRequest
	u      *url.URL
	ctx    context.Context
	cancel context.CancelFunc
	perf   *navPerf // navigation timing (perftiming.go)
	// stream is the rest of a streamed HTML response (streamparse.go),
	// set when the navigation completes; commit hands it to the document
	stream *netload.Stream
	// swReg is the service worker registry the request may go through
	// (serviceworker.go)
	swReg swRegPtr
}

// histEntry is one session history entry.
type histEntry struct {
	url         *url.URL
	title       string
	state       any // pushState state (a js.Value of the entry's document)
	hasState    bool
	docGen      uint64 // document that owns the entry (same-document traversal)
	scrollX     float64
	scrollY     float64
	scrollSaved bool // scrollX/Y hold a persisted position (saveScroll)
	emptyFrag   bool // url has an empty fragment (a bare trailing "#")
	method      string
	body        []byte
	contentType string
	// initiator is the URL of the document that submitted the POST of
	// a POST entry: a confirmed resubmission is sent as that document
	// sent it (Sec-Fetch-Site, SameSite cookies, private network
	// access), never upgraded to a browser-initiated request.
	initiator *url.URL
	initial   bool // the initial about:blank
	reader    bool // the entry shows the reader view (reader.go)
	size      int  // approximate retained bytes (pushHist, setHist)
	// bfReasons is why the entry's document was not kept in (or was
	// evicted from) the back/forward cache: notRestoredReasons (bfcache.go)
	bfReasons []string
}

// Session history bounds: at most maxHistEntries entries and about
// maxHistBytes of URLs, titles and POST bodies; the oldest entries go
// first (never the current one).
const maxHistEntries = 200

var maxHistBytes = 64 << 20 // a variable for tests

func histEntrySize(e *histEntry) int {
	n := 256 + len(e.title) + len(e.body) + len(e.contentType)
	if e.url != nil {
		n += len(e.url.String())
	}
	return n
}

// pushHist appends e after the current entry (dropping the forward
// entries) and makes it current.
func (p *Page) pushHist(e *histEntry) {
	e.size = histEntrySize(e)
	if p.histIdx+1 < len(p.hist) {
		clear(p.hist[p.histIdx+1:])
		p.hist = p.hist[:p.histIdx+1]
	}
	p.hist = append(p.hist, e)
	p.histIdx = len(p.hist) - 1
	p.trimHist()
}

// setHist replaces the entry at idx.
func (p *Page) setHist(idx int, e *histEntry) {
	e.size = histEntrySize(e)
	p.hist[idx] = e
	p.trimHist()
}

// trimHist enforces maxHistEntries and maxHistBytes.
func (p *Page) trimHist() {
	total := 0
	for _, e := range p.hist {
		total += e.size
	}
	drop := 0
	for drop < p.histIdx && (len(p.hist)-drop > maxHistEntries || total > maxHistBytes) {
		total -= p.hist[drop].size
		drop++
	}
	if drop > 0 {
		p.hist = append([]*histEntry(nil), p.hist[drop:]...)
		p.histIdx -= drop
	}
	if len(p.bf.entries) > 0 {
		p.bfPrune() // documents whose entries were dropped (bfcache.go)
	}
}

// FixupURL turns user input into an absolute URL: local paths become file:
// URLs, host names get https://. It returns "" if s looks like search terms.
func FixupURL(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "~/") {
		p := s
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		if u := netload.FilePathToURL(p); u != "" {
			return u
		}
	}
	if fixupGOOS == "windows" && isWindowsPathInput(s) {
		// before the scheme rule: "C:" looks like a scheme
		if u := netload.FilePathToURL(s); u != "" {
			return u
		}
	}
	if i := strings.Index(s, ":"); i > 0 {
		scheme := strings.ToLower(s[:i])
		switch scheme {
		case "http", "https", "file", "data", "about", "javascript", "view-source", "blob":
			return s
		}
		// host:port
		if rest := s[i+1:]; len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' && !strings.Contains(s, " ") {
			return "http://" + s
		}
	}
	if strings.Contains(s, " ") {
		return ""
	}
	// existing local file without ./
	if st, err := os.Stat(s); err == nil && !st.IsDir() {
		if u := netload.FilePathToURL(s); u != "" {
			return u
		}
	}
	host := s
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if host == "localhost" || strings.HasPrefix(host, "localhost:") {
		return "http://" + s
	}
	if strings.Contains(host, ".") && !strings.HasSuffix(host, ".") {
		return "https://" + s
	}
	return ""
}

// fixupGOOS is runtime.GOOS (a variable for tests).
var fixupGOOS = runtime.GOOS

// isWindowsPathInput reports a Windows drive path ("C:\", "C:/"), UNC
// path ("\\server\share") or ".\" / "..\" relative path.
func isWindowsPathInput(s string) bool {
	if len(s) >= 3 && (s[0]|0x20 >= 'a' && s[0]|0x20 <= 'z') && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return len(s) > 2 && strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `.\`) || strings.HasPrefix(s, `..\`)
}

func (p *Page) setLoading(v bool) {
	if p.loading == v {
		return
	}
	p.loading = v
	gcBoost(v) // gcboost.go
	if p.cfg.OnLoading != nil {
		p.cfg.OnLoading(v)
	}
}

// setURL records the committed URL of the top-level document and tells
// the UI what to show (navui.go notifyURL).
func (p *Page) setURL(s string) {
	p.urlStr = s
	p.notifyURL(false)
	p.agentURLChanged(s) // agentapi.go
	p.relURL()           // popup.go
}

// notifyHistory reports the Back/Forward state (Config.OnHistory) when it
// changed: a page calling history.replaceState in a loop must not flood
// the UI.
func (p *Page) notifyHistory() {
	p.histSnap.dirty.Store(true) // published by the loop (sessionhist.go)
	bk, fw := p.histIdx > 0, p.histIdx >= 0 && p.histIdx < len(p.hist)-1
	if p.sec.histSet && bk == p.sec.histBack && fw == p.sec.histFwd {
		return
	}
	p.sec.histSet, p.sec.histBack, p.sec.histFwd = true, bk, fw
	if p.cfg.OnHistory != nil {
		p.cfg.OnHistory(bk, fw)
	}
}

func (p *Page) loadBlank() {
	u, _ := url.Parse("about:blank")
	ds := p.newDoc(u)
	p.install(ds)
	p.hist = []*histEntry{{url: u, docGen: ds.gen, initial: true}}
	p.histIdx = 0
	ds.loadString("", u)
	p.notifyHistory()
}

// install makes ds the current document.
func (p *Page) install(ds *docState) {
	p.comp.invalidate()
	p.cur = ds
	p.running.Store(ds)
	p.pdfSyncTop()                          // pdfzoom.go: restore page DPR / PDF viewer state on document swap
	p.unloadHint.Store(ds.stickyActivation) // beforeunload.go
	p.urlStr = ds.url.String()
	p.notifyURL(true) // a new document: always correct the address bar
	p.setStatus("")
	p.agentCommitted(ds) // agentapi.go
	p.relInstalled(ds)   // popup.go
	p.readerNotify()     // reader.go
	p.invalidate()
}

// navigate starts a navigation (loop goroutine).
func (p *Page) navigate(req navRequest) {
	navStart := time.Now() // the new document's time origin (perftiming.go)
	raw := req.url
	if req.userTyped {
		if f := FixupURL(raw); f != "" {
			raw = f
		}
	}
	var u *url.URL
	var err error
	if p.cur != nil && !req.userTyped {
		u, err = netload.Resolve(p.cur.baseURL(), raw)
	} else {
		u, err = netload.ParseURL(raw)
	}
	// fail shows an error page for a browser-initiated navigation; a page
	// cannot commit an error page (with text it chose) by navigating to a
	// bad URL, which would also bypass pageNavBlocked
	fail := func(err error) {
		if !req.browserInitiated() {
			p.console("error", "Navigation failed: "+err.Error())
			return
		}
		p.showError(raw, err)
	}
	if err != nil || u == nil {
		fail(fmt.Errorf("invalid address %q", truncateUTF8(raw, 256)))
		return
	}
	if aboutName(u) == "resubmit" {
		p.resubmitAction(req, u) // "Continue" on the form resubmission interstitial
		return
	}
	if aboutName(u) == "cbproceed" {
		p.cbProceed(req, u) // "Proceed" on the content-blocking block page
		return
	}
	if aboutName(u) == "httpsonlyproceed" {
		p.httpsOnlyProceed(req, u) // "Continue to HTTP site" (httpsonly.go)
		return
	}
	if aboutName(u) == "securednsaction" {
		p.secureDNSAction(req, u) // the secure DNS error page's links (securedns_errpage.go)
		return
	}
	if err := navigationAllowed(req.initiator, u, true); err != nil {
		p.console("error", err.Error()+": "+redactURL(u))
		return
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		// opening a site opens a new profile's first-run network gate
		// (firstrun.go; no page that could script this loads before)
		FirstRunUserNavigated()
	}
	switch u.Scheme {
	case "javascript":
		// runs in the active document only if the initiator is same
		// origin-domain with it (checked now, when it would run)
		if p.cur != nil && p.cur.scripting {
			if !jsURLAllowed(req, p.cur) {
				p.console("error", "Unsafe attempt to run a javascript: URL in a document of another origin was blocked")
				return
			}
			if !cspJSURLAllowed(req.source, u.String()) { // csp.go
				return
			}
			src, _ := url.PathUnescape(strings.TrimPrefix(u.String(), "javascript:"))
			src, ok := p.cur.ttJavaScriptURL(src, req.source != nil) // trustedtypes.go
			if !ok {
				return
			}
			p.cur.runScript(nil, src, "javascript:", false)
		}
		return
	case "view-source":
		inner := strings.TrimPrefix(u.String(), "view-source:")
		iu, err := netload.ParseURL(inner)
		if err != nil {
			fail(err)
			return
		}
		req.viewSource = true
		u = iu
	case "http", "https", "file", "data", "about":
	default:
		fail(fmt.Errorf("unsupported URL scheme %q", truncateUTF8(u.Scheme, 64)))
		return
	}
	if p.sameURLReplaces(&req, u) {
		req.replace = true
	}
	u = p.archiveLocalURL(u) // a link to the archived page itself (mhtmlview.go)
	// same-document fragment navigation
	if !req.reload && !req.viewSource && !req.traversal && (req.method == "" || req.method == "GET") &&
		p.cur != nil && strings.Contains(raw, "#") && sameDocURL(p.cur.url, u) && !p.cur.viewSource &&
		(p.cur.rd.req == nil || !req.browserInitiated()) { // leaving the reader view (reader.go) is a new document
		p.fragmentNavigate(u, req.replace, emptyFragment(raw))
		return
	}
	// a page-initiated navigation never cancels the user's pending one
	if p.pageNavBlocked(req, u) {
		return
	}
	if !p.agentAllowNav(&req, u) { // agentapi_guard.go: consent for an AI assistant action
		return
	}
	if p.cur != nil && !req.unloadAsked {
		// beforeunload, and the "Leave site?" prompt (beforeunload.go)
		if !p.confirmUnload(req.reload) {
			return
		}
		if p.pageNavBlocked(req, u) { // the user navigated meanwhile
			return
		}
	}
	p.cancelNav()
	if req.browserInitiated() {
		p.httpAuth.userNavigated() // its sign-in prompt may show again (httpauth.go)
	}
	ctx, cancel := context.WithCancel(agentContext(p)) // agentapi.go: PageFromContext
	nav := &pendingNav{req: req, u: u, ctx: ctx, cancel: cancel, perf: newNavPerfAt(navStart)}
	nav.swReg = p.swRegistry() // serviceworker.go
	p.mu.Lock()
	p.nav = nav
	p.mu.Unlock()
	p.notifyURL(false) // shows the URL of a browser-initiated navigation
	p.setLoading(true)
	if aboutName(u) == "search" {
		go p.fetchSearch(nav)
		return
	}
	if u.Scheme == "about" {
		p.mu.Lock()
		p.nav = nil
		p.mu.Unlock()
		resp := &netload.Response{URL: u, Status: 200, ContentType: "text/html"}
		trusted := req.initiator != nil && isInternalPage(req.initiator) && (req.source == nil || req.source.parent == nil)
		body, ok := p.newTabPage(u) // newtabpage.go
		if !ok {
			body, ok = p.internalPage(u, nav, trusted) // internalpages_passwords.go
		}
		if ok {
			resp.Charset = "utf-8"
			resp.Header = http.Header{"Content-Type": {"text/html; charset=utf-8"}}
			resp.Body = []byte(body)
		}
		p.commit(nav, resp, nil)
		return
	}
	u = cspUpgradeNavigation(req, u) // upgrade-insecure-requests (csp.go)
	nreq := netload.Request{URL: u, Method: req.method, Body: req.body, Dest: netload.DestDocument, Initiator: req.initiator,
		InitiatorAddressSpace: req.source.initiatorSpace()}
	req.refApply(&nreq) // referrer policy and source (referrer.go)
	if u.Scheme == "file" && req.initiator != nil && isInternalPage(req.initiator) && (req.source == nil || req.source.parent == nil) {
		// a top-level file: navigation the policy allowed from an internal
		// page (history, bookmarks, a download's folder) is the browser's
		// own: netload's file: check treats it as browser-initiated
		nreq.Initiator = nil
	}
	if req.reload {
		nreq.Cache = netload.CacheNoCache
	}
	nreq.UpgradeHTTP = p.httpsOnlyHook()           // HTTPS-Only mode (httpsonly.go)
	nreq.CheckRedirect = cspFormActionHook(req, u) // csp.go
	if req.contentType != "" {
		nreq.Header = http.Header{"Content-Type": {req.contentType}}
	}
	loader := p.loader
	// a download response never renders, also without a download manager
	// (headless, embedders): navDownload refuses it then, like Chromium's
	// headless default download behaviour "deny" (fable-sec3 DL-7)
	downloads := !req.viewSource
	go func() {
		defer func() {
			if r := recover(); r != nil {
				p.post("networking", func() { p.navDone(nav, nil, fmt.Errorf("internal error: %v", r)) })
			}
		}()
		resp, st, err := p.swNavFetch(nav, loader, ctx, nreq) // through a service worker (serviceworker.go)
		if err == nil && downloads && mustDownload(resp) {
			// a download: the response continues there (downloads.go)
			if !p.post("networking", func() { p.navDownload(nav, resp, st) }) && st != nil {
				st.Close()
			}
			return
		}
		if st != nil && (resp.ContentType != "text/html" || req.viewSource || req.reader != nil) {
			// only HTML documents are parsed as they arrive
			rest, rerr := st.ReadAll()
			resp.Body = append(resp.Body, rest...)
			if rerr != nil {
				resp, err = nil, rerr
			}
			st = nil
		}
		if !p.post("networking", func() { nav.stream = st; p.navDone(nav, resp, err) }) && st != nil {
			st.Close()
		}
	}()
}

func (p *Page) cancelNav() {
	p.mu.Lock()
	nav := p.nav
	p.nav = nil
	p.mu.Unlock()
	if nav != nil {
		nav.cancel()
		p.notifyURL(false) // back to the committed URL
	}
}

func (p *Page) navDone(nav *pendingNav, resp *netload.Response, err error) {
	p.mu.Lock()
	current := p.nav == nav
	if current {
		p.nav = nil
	}
	p.mu.Unlock()
	if !current {
		if nav.stream != nil {
			nav.stream.Close()
		}
		return
	}
	if errors.Is(err, context.Canceled) {
		p.notifyURL(false)
		p.setLoading(false)
		return
	}
	if errors.Is(err, errCSPBlocked) || err == nil && !cspFormRedirectsAllowed(nav.req, resp) {
		// CSP form-action refused a redirect of the submission (before
		// following it: cspFormActionHook): the navigation is cancelled
		// (csp.go)
		if nav.stream != nil {
			nav.stream.Close()
		}
		nav.cancel()
		p.notifyURL(false)
		p.setLoading(false)
		return
	}
	p.commit(nav, resp, err)
}

func sameDocURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	x, y := *a, *b
	x.Fragment, y.Fragment = "", ""
	x.RawFragment, y.RawFragment = "", ""
	return x.String() == y.String()
}

// sameURLReplaces reports whether a navigation to u replaces the current
// session history entry because u is the active document's URL (HTML
// navigate: "auto" history handling to the document's own URL by the user
// or a same-origin initiator becomes "replace"; location.href =
// location.href reloads without a new entry). Like Chromium, a POST to the
// same URL still adds an entry.
func (p *Page) sameURLReplaces(req *navRequest, u *url.URL) bool {
	if req.replace || req.reload || req.traversal || req.viewSource || req.srcdoc != nil ||
		(req.method != "" && req.method != "GET") || p.cur == nil || p.cur.viewSource || p.cur.url == nil ||
		p.histIdx < 0 || p.cur.url.String() != u.String() {
		return false
	}
	switch {
	case req.source != nil:
		return req.source.org.SameOrigin(p.cur.org)
	case req.initiator != nil:
		return origin.SameOriginURL(p.cur.org, req.initiator)
	}
	return true
}

// commit replaces the current document with the navigation response.
func (p *Page) commit(nav *pendingNav, resp *netload.Response, err error) {
	streamed := false // the document took over the fetch (streamparse.go)
	defer func() {
		if !streamed {
			if nav.stream != nil {
				nav.stream.Close()
			}
			nav.cancel()
		}
	}()
	req := nav.req
	finalURL := nav.u
	if resp != nil && resp.URL != nil {
		finalURL = resp.URL
	}
	if finalURL != nil && finalURL.User != nil {
		// credentials in the URL are used, never shown: error and block
		// pages (no response) commit the requested URL without them too
		c := *finalURL
		c.User = nil
		finalURL = &c
	}
	if old := p.cur; old != nil {
		p.saveScroll()
		p.whileLeaving(func() { // req.histIdx stays valid (bfcache.go)
			if !p.bfStore(old, req) { // kept in the back/forward cache (bfcache.go)?
				nav.perf.unload(old, finalURL) // old.unload(), timed
			}
		})
	}
	// about:blank inherits the initiator's origin; error pages are opaque
	p.perfNext = nav.perf.timing(req, resp, finalURL) // read by newDocIn (perftiming.go)
	p.bfNotRestored(req)
	sb := sandboxFlags{}
	if err == nil && isMHTMLFile(resp) { // a saved page archive (mhtmlview.go)
		if p.archiveNext = openArchive(resp); p.archiveNext != nil {
			sb = archiveSandbox
		}
	}
	if err == nil {
		p.cspNext = cspForCommit(resp, finalURL, req.viewSource) // csp.go
		err = p.coiPrepareTop(resp, finalURL, sb)                // coi.go: COOP/COEP
	}
	ds := p.newDocIn(finalURL, nil, nil, sb, req.source, err != nil)
	ds.carryActivation(p.cur)     // autoplay after a same-origin navigation (activation.go)
	ds.refCommit(&req, resp, err) // referrer policy, document.referrer (referrer.go)
	if err == nil && resp != nil {
		ds.csp.status = uint16(resp.Status)
		ds.cspHeaderWarnings()
	}
	p.bfCommitted(ds, resp, err)
	ds.adoptResponseAddrSpace(resp, err)
	ds.viewSource = req.viewSource
	ds.rd.req = req.reader     // reader.go
	p.relCommit(ds, resp, err) // popup.go: Cross-Origin-Opener-Policy
	p.install(ds)
	entry := &histEntry{url: finalURL, docGen: ds.gen, reader: req.reader != nil}
	// A POST entry records the POST as it reached finalURL: a POST that
	// a 301/302/303 redirect turned into a GET leaves a GET entry (its
	// body was never sent to finalURL, so it is never resubmitted there).
	post := req.method == "POST" && (resp == nil || !resp.Redirected || resp.Method == "POST")
	if post {
		entry.method, entry.body, entry.contentType, entry.initiator = req.method, req.body, req.contentType, req.initiator
	}
	// a resubmitted POST (reload, traversal) that ended as a GET makes
	// the entry a GET entry
	demote := func(e *histEntry) {
		if req.method == "POST" && !post && err == nil {
			e.method, e.body, e.contentType, e.initiator = "", nil, "", nil
		}
	}
	switch {
	case req.traversal && req.histIdx < len(p.hist):
		old := p.hist[req.histIdx]
		old.docGen = ds.gen
		old.url = finalURL
		old.hasState, old.state = false, nil
		old.reader = req.reader != nil
		demote(old)
		old.size = histEntrySize(old)
		p.histIdx = req.histIdx
		ds.restoreScroll = &[2]float64{old.scrollX, old.scrollY}
	case req.reload && p.histIdx >= 0 && p.histIdx < len(p.hist):
		old := p.hist[p.histIdx]
		old.docGen = ds.gen
		old.url = finalURL
		old.reader = req.reader != nil
		demote(old)
		old.size = histEntrySize(old)
		ds.restoreScroll = &[2]float64{old.scrollX, old.scrollY}
	case (req.replace || (p.histIdx >= 0 && p.hist[p.histIdx].initial)) && p.histIdx >= 0:
		p.setHist(p.histIdx, entry)
	default:
		p.pushHist(entry)
	}
	if len(p.bf.entries) > 0 {
		p.bfPrune()
	}
	p.notifyHistory()
	if errors.Is(err, errConfirmResubmit) {
		ds.loadString(p.resubmitPageHTML(ds, finalURL), finalURL)
		return
	}
	if isBlockedByClient(err) {
		// a $document rule (contentblock.go)
		ds.loadString(p.cbBlockPageHTML(ds, finalURL, req.initiator, err), finalURL)
		return
	}
	if errors.Is(err, netload.ErrHTTPSOnly) {
		ds.loadString(p.httpsOnlyPageHTML(ds, req, err), finalURL) // httpsonly.go
		return
	}
	if h, ok := p.secureDNSPageHTML(ds, req, finalURL, err); ok {
		ds.loadString(h, finalURL) // securedns_errpage.go
		return
	}
	if err != nil {
		ds.loadString(errorPageHTML(finalURL.String(), err), finalURL)
		return
	}
	p.recordVisit(req, nav.u, finalURL)
	if ds.rd.req != nil && ds.loadReader(resp) { // reader.go
		return
	}
	ds.navStream, ds.navCancel = nav.stream, nav.cancel
	ds.loadResponse(resp)
	streamed = ds.stream != nil
	ds.navStream, ds.navCancel = nil, nil
}

// recordVisit adds a successful top-level navigation to the profile's
// browsing history (not history traversals, reloads, internal pages or
// view-source). from is the requested URL: when server redirects led to
// u, the history carries a typed mark of from over to u (Chromium's
// redirect chains: typing "wikipedia.org" counts for www.wikipedia.org).
func (p *Page) recordVisit(req navRequest, from, u *url.URL) {
	if p.cfg.Profile == nil || req.traversal || req.reload || req.viewSource || req.reader != nil || u == nil {
		return
	}
	switch u.Scheme {
	case "http", "https", "file":
		src := ""
		if from != nil && (from.Scheme == "http" || from.Scheme == "https") {
			f := *from
			f.Fragment, f.RawFragment = "", ""
			if f.Path == "" && f.Host != "" {
				f.Path = "/"
			}
			src = f.String()
		}
		p.cfg.Profile.History().AddRedirected(src, u.String(), "", time.Now())
	}
}

// showError commits an error page for a browser-initiated navigation to
// raw (replacing any pending navigation).
func (p *Page) showError(raw string, err error) {
	p.cancelNav()
	u, _ := url.Parse("about:error")
	nav := &pendingNav{req: navRequest{url: raw}, u: u, cancel: func() {}}
	p.commit(nav, nil, err)
}

func errorPageHTML(u string, err error) string {
	if h, ok := secureDNSErrorPageHTML(u, err); ok { // securedns_errpage.go
		return h
	}
	return netErrorPageHTML(u, err) // neterror.go: translated, titled by error type
}

// fragmentNavigate scrolls to a fragment without reloading.
// emptyFrag marks a URL ending in a bare "#" (an empty fragment: the top
// of the document).
func (p *Page) fragmentNavigate(u *url.URL, replace, emptyFrag bool) {
	ds := p.cur
	old, oldEmpty, oldStr := ds.url, ds.emptyFrag, ds.urlString()
	if old != nil && old.String() == u.String() && oldEmpty == emptyFrag {
		replace = true // to the document's own URL (sameURLReplaces)
	}
	p.saveScroll()
	ds.setURLFrag(u, emptyFrag)
	entry := &histEntry{url: u, docGen: ds.gen, emptyFrag: ds.emptyFrag}
	if replace && p.histIdx >= 0 {
		p.setHist(p.histIdx, entry)
	} else {
		p.pushHist(entry) // bounded like every other history append
	}
	p.notifyHistory()
	// HTML "navigate to a fragment": popstate (state null), scroll to
	// the fragment, then hashchange as a task, as in Chromium and Firefox
	if ps, ok := ds.win.(interface{ FirePopStateURL(state any, url string) }); ok {
		ps.FirePopStateURL(nil, ds.urlString())
	}
	ds.scrollToFragment()
	if old.Fragment != u.Fragment || oldEmpty != ds.emptyFrag {
		ds.fireHashChange(oldStr, ds.urlString())
	}
	if ds.ipage != nil {
		ds.ipageFragment() // about:settings#clear-data (internalchannel.go)
	}
}

func (p *Page) saveScroll() {
	if p.cur != nil && p.histIdx >= 0 && p.histIdx < len(p.hist) {
		e := p.hist[p.histIdx]
		if e.docGen == p.cur.gen {
			e.scrollX, e.scrollY = p.cur.scrollX, p.cur.scrollY
			e.scrollSaved = true
		}
	}
}

func (p *Page) historyGo(delta int) { p.historyGoFrom(delta, false) }

// historyGoFrom traverses the session history; pageInit marks a
// traversal started by page script (history.back()).
func (p *Page) historyGoFrom(delta int, pageInit bool) {
	if delta == 0 {
		p.reloadFrom(pageInit)
		return
	}
	idx := p.histIdx + delta
	if idx < 0 || idx >= len(p.hist) {
		return
	}
	e := p.hist[idx]
	p.saveScroll()
	if ds := p.cur; ds != nil && e.docGen == ds.gen {
		if !pageInit {
			// the user's Back/Forward replaces the user's pending
			// navigation, as a cross-document traversal would
			p.cancelNav()
			if ds.loadFired {
				p.setLoading(false)
			}
		}
		oldURL, oldEmpty := ds.url, ds.emptyFrag
		p.histIdx = idx
		ds.setURLFrag(e.url, e.emptyFrag)
		p.notifyHistory()
		ds.fireTraversal(e, oldURL, oldEmpty)
		return
	}
	// beforeunload and its prompt (beforeunload.go) before leaving the
	// document, also for the back/forward cache
	if !p.pageNavBlocked(navRequest{traversal: true, histIdx: idx, pageInit: pageInit}, e.url) {
		if !p.confirmUnload(false) {
			return
		}
		if idx >= len(p.hist) || p.hist[idx] != e {
			return // the handlers changed the history
		}
	}
	if p.bfRestore(idx, pageInit) { // back/forward cache (bfcache.go)
		return
	}
	if e.method == "POST" {
		p.confirmResubmit(idx, true, pageInit) // never re-POST without confirmation
		return
	}
	p.navigate(navRequest{url: e.url.String(), method: e.method, body: e.body, contentType: e.contentType, histIdx: idx, traversal: true, pageInit: pageInit,
		unloadAsked: true, reader: readerReqFor(e)})
}

func (p *Page) reload() { p.reloadFrom(false) }

// reloadFrom reloads the current entry; pageInit marks location.reload().
func (p *Page) reloadFrom(pageInit bool) {
	if p.histIdx < 0 || p.histIdx >= len(p.hist) {
		return
	}
	e := p.hist[p.histIdx]
	vs := p.cur != nil && p.cur.viewSource
	if e.method == "POST" && !vs {
		if !p.confirmUnload(true) { // beforeunload.go
			return
		}
		p.confirmResubmit(p.histIdx, false, pageInit)
		return
	}
	u := e.url.String()
	if vs {
		u = "view-source:" + u
	}
	method, body := e.method, e.body
	if vs {
		method, body = "", nil // view-source of a POST result: GET, never re-POST
	}
	// location.reload() is initiated by the document (Fetch Metadata
	// Sec-Fetch-Site: same-origin, no Sec-Fetch-User, the document as
	// Referer, as in Chromium); the reload button is the browser's
	// (Sec-Fetch-Site: none, Sec-Fetch-User: ?1).
	var init *url.URL
	if pageInit && p.cur != nil && p.cur.url != nil && !vs && (e.url.Scheme == "https" || e.url.Scheme == "http") &&
		origin.SameOriginURL(p.cur.org, e.url) {
		init = p.cur.url
	}
	p.navigate(navRequest{url: u, method: method, body: body, contentType: e.contentType, reload: true, pageInit: pageInit,
		initiator: init, reader: readerReqFor(e)})
}

func (p *Page) stop() {
	p.cancelNav()
	if ds := p.cur; ds != nil {
		ds.stopLoading()
		ds.abortParsing()
	}
	p.setLoading(false)
}

// pushState implements history.pushState/replaceState.
func (p *Page) pushState(state any, title, rawURL string, replace bool) error {
	ds := p.cur
	if ds == nil {
		return errors.New("no document")
	}
	if p.bf.leaving > 0 {
		// pagehide/unload of a document being navigated away from: the
		// navigation's history index is already computed (Chromium drops
		// such updates of a document it has left)
		return nil
	}
	u, emptyFrag := ds.url, ds.emptyFrag
	if rawURL != "" {
		emptyFrag = emptyFragment(rawURL)
		nu, err := netload.Resolve(ds.baseURL(), rawURL)
		if err != nil {
			return &dom.DOMException{Name: "SecurityError", Message: "invalid URL"}
		}
		if !canRewriteDocURL(ds, nu) {
			return &dom.DOMException{Name: "SecurityError", Message: "pushState to a different origin"}
		}
		u = nu
	}
	p.saveScroll()
	entry := &histEntry{url: u, state: state, hasState: true, docGen: ds.gen, title: title, emptyFrag: emptyFrag && u.Fragment == ""}
	if replace && p.histIdx >= 0 {
		old := p.hist[p.histIdx]
		entry.scrollX, entry.scrollY, entry.scrollSaved = old.scrollX, old.scrollY, old.scrollSaved
		entry.method, entry.body, entry.contentType, entry.initiator = old.method, old.body, old.contentType, old.initiator
		p.setHist(p.histIdx, entry)
	} else {
		p.pushHist(entry)
	}
	ds.setURLFrag(u, emptyFrag)
	p.notifyHistory()
	return nil
}

// historyState returns the state of the current entry.
func (p *Page) historyState() (any, bool) {
	if p.histIdx >= 0 && p.histIdx < len(p.hist) {
		e := p.hist[p.histIdx]
		return e.state, e.hasState
	}
	return nil, false
}

// metaRefresh handles <meta http-equiv=refresh content="N; url=...">.
func (ds *docState) metaRefresh(n *dom.Node) {
	if ds.refreshScheduled || ds.archived() { // an opened archive stays a snapshot (mhtmlview.go)
		return
	}
	c, _ := n.GetAttribute("content")
	c = strings.TrimSpace(c)
	secStr := c
	target := ""
	if i := strings.IndexAny(c, ";,"); i >= 0 {
		secStr = strings.TrimSpace(c[:i])
		rest := strings.TrimSpace(c[i+1:])
		if len(rest) > 4 && strings.EqualFold(rest[:3], "url") {
			rest = strings.TrimSpace(rest[3:])
			rest = strings.TrimPrefix(rest, "=")
			rest = strings.Trim(strings.TrimSpace(rest), `"'`)
		}
		target = rest
	}
	var sec float64
	if _, err := fmt.Sscanf(secStr, "%g", &sec); err != nil || sec < 0 || sec > 86400 {
		return
	}
	ds.refreshScheduled = true
	if target == "" {
		target = ds.url.String()
	}
	gen := ds.gen
	// (a weak reference: a pending refresh, up to a day away, must not
	// keep a closed page or a document navigated away from alive)
	wds := weak.Make(ds)
	time.AfterFunc(time.Duration(sec*float64(time.Second)), func() {
		ds := wds.Value()
		if ds == nil {
			return
		}
		ds.p.postGen("navigation", gen, func() {
			// a frame's refresh navigates the frame, not the page
			ds.navigate(navRequest{url: target, replace: sec < 1, initiator: ds.url, source: ds})
		})
	})
}
