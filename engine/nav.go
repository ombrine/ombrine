package engine

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"browser/dom"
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
	// pageInit marks a page-initiated navigation without a source
	// document (history.back(), location.reload() of the top level).
	pageInit bool
	// openerTab is the first navigation of a tab opened by a page
	// (Page.NavigateFrom): page-initiated, but shown while pending.
	openerTab bool
}

type pendingNav struct {
	req    navRequest
	u      *url.URL
	ctx    context.Context
	cancel context.CancelFunc
	perf   *navPerf // navigation timing (perftiming.go)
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
	method      string
	body        []byte
	contentType string
	initial     bool // the initial about:blank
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
	if p.cfg.OnLoading != nil {
		p.cfg.OnLoading(v)
	}
}

// setURL records the committed URL of the top-level document and tells
// the UI what to show (navui.go notifyURL).
func (p *Page) setURL(s string) {
	p.urlStr = s
	p.notifyURL(false)
}

func (p *Page) notifyHistory() {
	if p.cfg.OnHistory != nil {
		p.cfg.OnHistory(p.histIdx > 0, p.histIdx >= 0 && p.histIdx < len(p.hist)-1)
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
	p.cur = ds
	p.running.Store(ds)
	p.urlStr = ds.url.String()
	p.notifyURL(true) // a new document: always correct the address bar
	p.setStatus("")
	p.invalidate()
}

// navigate starts a navigation (loop goroutine).
func (p *Page) navigate(req navRequest) {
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
	if err != nil || u == nil {
		p.showError(raw, fmt.Errorf("invalid address %q", raw))
		return
	}
	if aboutName(u) == "resubmit" {
		p.resubmitAction(req, u) // "Continue" on the form resubmission interstitial
		return
	}
	if err := navigationAllowed(req.initiator, u, true); err != nil {
		p.console("error", err.Error()+": "+redactURL(u))
		return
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
			src, _ := url.PathUnescape(strings.TrimPrefix(u.String(), "javascript:"))
			p.cur.runScript(nil, src, "javascript:", false)
		}
		return
	case "view-source":
		inner := strings.TrimPrefix(u.String(), "view-source:")
		iu, err := netload.ParseURL(inner)
		if err != nil {
			p.showError(raw, err)
			return
		}
		req.viewSource = true
		u = iu
	case "http", "https", "file", "data", "about":
	default:
		p.showError(raw, fmt.Errorf("unsupported URL scheme %q", u.Scheme))
		return
	}
	// same-document fragment navigation
	if !req.reload && !req.viewSource && !req.traversal && (req.method == "" || req.method == "GET") &&
		p.cur != nil && strings.Contains(raw, "#") && sameDocURL(p.cur.url, u) && !p.cur.viewSource {
		p.fragmentNavigate(u, req.replace)
		return
	}
	// a page-initiated navigation never cancels the user's pending one
	if p.pageNavBlocked(req, u) {
		return
	}
	if p.cur != nil && !req.reload && !req.traversal {
		p.cur.fireBeforeUnload()
		if p.pageNavBlocked(req, u) { // the user navigated meanwhile
			return
		}
	}
	p.cancelNav()
	ctx, cancel := context.WithCancel(context.Background())
	nav := &pendingNav{req: req, u: u, ctx: ctx, cancel: cancel, perf: newNavPerf()}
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
		if body, ok := p.internalPageHTML(u, trusted); ok {
			resp.Charset = "utf-8"
			resp.Header = http.Header{"Content-Type": {"text/html; charset=utf-8"}}
			resp.Body = []byte(body)
		}
		p.commit(nav, resp, nil)
		return
	}
	nreq := netload.Request{URL: u, Method: req.method, Body: req.body, Dest: netload.DestDocument, Initiator: req.initiator}
	if req.reload {
		nreq.Cache = netload.CacheNoCache
	}
	if req.contentType != "" {
		nreq.Header = http.Header{"Content-Type": {req.contentType}}
	}
	loader := p.loader
	go func() {
		defer func() {
			if r := recover(); r != nil {
				p.post("networking", func() { p.navDone(nav, nil, fmt.Errorf("internal error: %v", r)) })
			}
		}()
		resp, err := nav.perf.fetch(loader, ctx, nreq)
		p.post("networking", func() { p.navDone(nav, resp, err) })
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
		return
	}
	if errors.Is(err, context.Canceled) {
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

// commit replaces the current document with the navigation response.
func (p *Page) commit(nav *pendingNav, resp *netload.Response, err error) {
	defer nav.cancel()
	req := nav.req
	finalURL := nav.u
	if resp != nil && resp.URL != nil {
		finalURL = resp.URL
	}
	if old := p.cur; old != nil {
		p.saveScroll()
		nav.perf.unload(old, finalURL) // old.unload(), timed
	}
	// about:blank inherits the initiator's origin; error pages are opaque
	p.perfNext = nav.perf.timing(req, resp, finalURL) // read by newDocIn (perftiming.go)
	ds := p.newDocIn(finalURL, nil, nil, sandboxFlags{}, req.source, err != nil)
	ds.viewSource = req.viewSource
	p.install(ds)
	entry := &histEntry{url: finalURL, docGen: ds.gen}
	if req.method == "POST" {
		entry.method, entry.body, entry.contentType = req.method, req.body, req.contentType
	}
	switch {
	case req.traversal && req.histIdx < len(p.hist):
		old := p.hist[req.histIdx]
		old.docGen = ds.gen
		old.url = finalURL
		old.hasState, old.state = false, nil
		p.histIdx = req.histIdx
		ds.restoreScroll = &[2]float64{old.scrollX, old.scrollY}
	case req.reload && p.histIdx >= 0 && p.histIdx < len(p.hist):
		old := p.hist[p.histIdx]
		old.docGen = ds.gen
		old.url = finalURL
		ds.restoreScroll = &[2]float64{old.scrollX, old.scrollY}
	case (req.replace || (p.histIdx >= 0 && p.hist[p.histIdx].initial)) && p.histIdx >= 0:
		p.hist[p.histIdx] = entry
	default:
		if p.histIdx+1 < len(p.hist) {
			p.hist = p.hist[:p.histIdx+1]
		}
		p.hist = append(p.hist, entry)
		if len(p.hist) > 200 {
			p.hist = p.hist[len(p.hist)-200:]
		}
		p.histIdx = len(p.hist) - 1
	}
	p.notifyHistory()
	if errors.Is(err, errConfirmResubmit) {
		ds.loadString(p.resubmitPageHTML(ds, finalURL), finalURL)
		return
	}
	if err != nil {
		ds.loadString(errorPageHTML(finalURL.String(), err), finalURL)
		return
	}
	p.recordVisit(req, finalURL)
	ds.loadResponse(resp)
}

// recordVisit adds a successful top-level navigation to the profile's
// browsing history (not history traversals, reloads, internal pages or
// view-source).
func (p *Page) recordVisit(req navRequest, u *url.URL) {
	if p.cfg.Profile == nil || req.traversal || req.reload || req.viewSource || u == nil {
		return
	}
	switch u.Scheme {
	case "http", "https", "file":
		p.cfg.Profile.History().Add(u.String(), "", time.Now())
	}
}

func (p *Page) showError(raw string, err error) {
	u, _ := url.Parse("about:error")
	nav := &pendingNav{req: navRequest{url: raw}, u: u, cancel: func() {}}
	p.commit(nav, nil, err)
}

func errorPageHTML(u string, err error) string {
	title := "Unable to load page"
	msg := err.Error()
	var uerr x509.UnknownAuthorityError
	var herr x509.HostnameError
	var cerr x509.CertificateInvalidError
	switch {
	case errors.As(err, &uerr) || errors.As(err, &herr) || errors.As(err, &cerr) || strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:"):
		title = "Secure connection failed"
	case strings.Contains(msg, "no such host"):
		title = "Server not found"
	case strings.Contains(msg, "connection refused"):
		title = "Unable to connect"
	case strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "timeout"):
		title = "The connection timed out"
	}
	return `<!DOCTYPE html><html><head><title>` + html.EscapeString(title) + `</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15)}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555}
</style></head><body><div class="box"><h1>` + html.EscapeString(title) + `</h1><p><code>` + html.EscapeString(u) +
		`</code></p><p>` + html.EscapeString(msg) + `</p></div></body></html>`
}

// fragmentNavigate scrolls to a fragment without reloading.
func (p *Page) fragmentNavigate(u *url.URL, replace bool) {
	ds := p.cur
	old := ds.url
	p.saveScroll()
	ds.setURL(u)
	entry := &histEntry{url: u, docGen: ds.gen}
	if replace && p.histIdx >= 0 {
		p.hist[p.histIdx] = entry
	} else {
		if p.histIdx+1 < len(p.hist) {
			p.hist = p.hist[:p.histIdx+1]
		}
		p.hist = append(p.hist, entry)
		p.histIdx = len(p.hist) - 1
	}
	p.notifyHistory()
	ds.scrollToFragment()
	if old.Fragment != u.Fragment {
		ds.fireHashChange(old.String(), u.String())
	}
}

func (p *Page) saveScroll() {
	if p.cur != nil && p.histIdx >= 0 && p.histIdx < len(p.hist) {
		e := p.hist[p.histIdx]
		if e.docGen == p.cur.gen {
			e.scrollX, e.scrollY = p.cur.scrollX, p.cur.scrollY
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
		oldURL := ds.url
		p.histIdx = idx
		ds.setURL(e.url)
		p.notifyHistory()
		ds.fireTraversal(e, oldURL)
		return
	}
	if e.method == "POST" {
		p.confirmResubmit(idx, true, pageInit) // never re-POST without confirmation
		return
	}
	p.navigate(navRequest{url: e.url.String(), method: e.method, body: e.body, contentType: e.contentType, histIdx: idx, traversal: true, pageInit: pageInit})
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
	p.navigate(navRequest{url: u, method: method, body: body, contentType: e.contentType, reload: true, pageInit: pageInit})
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
	u := ds.url
	if rawURL != "" {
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
	entry := &histEntry{url: u, state: state, hasState: true, docGen: ds.gen, title: title}
	if replace && p.histIdx >= 0 {
		old := p.hist[p.histIdx]
		entry.scrollX, entry.scrollY = old.scrollX, old.scrollY
		entry.method, entry.body, entry.contentType = old.method, old.body, old.contentType
		p.hist[p.histIdx] = entry
	} else {
		if p.histIdx+1 < len(p.hist) {
			p.hist = p.hist[:p.histIdx+1]
		}
		p.hist = append(p.hist, entry)
		if len(p.hist) > 200 {
			p.hist = p.hist[len(p.hist)-200:]
		}
		p.histIdx = len(p.hist) - 1
	}
	ds.setURL(u)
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
	if ds.refreshScheduled {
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
	p := ds.p
	time.AfterFunc(time.Duration(sec*float64(time.Second)), func() {
		p.postGen("navigation", gen, func() {
			// a frame's refresh navigates the frame, not the page
			ds.navigate(navRequest{url: target, replace: sec < 1, initiator: ds.url, source: ds})
		})
	})
}
