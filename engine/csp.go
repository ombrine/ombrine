package engine

// Content Security Policy (CSP3) of documents: storage, delivery,
// inheritance and the engine's enforcement points. Parsing and matching
// live in internal/csp; webapi enforces what runs inside the script
// window (connect-src, eval, string timers, Wasm, event handler content
// attributes, workers) through webapi.CSPHost. See SECURITY.md "Content
// Security Policy".
//
// Delivery: the Content-Security-Policy and -Report-Only headers of the
// document's response (Page.commit, commitFrame: p.cspNext, read by
// newDocIn) and <meta http-equiv=content-security-policy> elements
// inserted into the head (cspMeta). Local-scheme documents (about:blank,
// about:srcdoc, blob:, data:) inherit a copy of their creator's list
// (HTML "determining navigation params policy container"). The sandbox
// directive of enforced header policies is merged into the document's
// sandboxing flags before its origin and scripting are decided.
//
// Lists are immutable (csp.List.With), held in an atomic pointer so fetch
// workers can read them; violations found off the loop are posted to it.

import (
	"context"
	"net/url"
	"strings"
	"sync/atomic"
	"weak"

	"browser/dom"
	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/webapi"
)

// docCSP is the CSP state of a document.
type docCSP struct {
	list   atomic.Pointer[csp.List]
	status uint16 // HTTP status of the document's response (violation events)
	// metaSeen: <meta> elements already applied (a policy applies once)
	metaSeen map[*dom.Node]bool
	// styleAttr / style: the decision made for an element's style
	// attribute value / <style> text (decided once per value: the
	// resolver asks on every rebuild; values present when a meta policy
	// arrives, and values the CSSOM wrote, are decided "allowed")
	styleAttr map[*dom.Node]styleDecision
	style     map[*dom.Node]styleDecision
	// baseReported: the last <base href> URL reported as blocked
	baseReported string
	// precursor: the creator's or parent's 'self' for a local-scheme
	// document (cspSelf)
	precursor csp.Self
	// stylePending: parser-inserted <style> elements not yet decided
	// (cspStyleNoted)
	stylePending []*dom.Node
}

type styleDecision struct {
	text    string
	blocked bool
}

// maxStyleDecisions bounds the decision maps (cleared when full).
const maxStyleDecisions = 1 << 16

// cspList returns the document's current CSP list (nil: none).
// Goroutine-safe.
func (ds *docState) cspList() *csp.List {
	if ds == nil {
		return nil
	}
	return ds.csp.list.Load()
}

// cspSet replaces the document's list.
func (ds *docState) cspSet(l *csp.List) {
	if l.Empty() {
		ds.csp.list.Store(nil)
		return
	}
	ds.csp.list.Store(l)
}

// cspFromResponse parses the CSP headers of a document response whose
// final URL is u.
func cspFromResponse(resp *netload.Response, u *url.URL) *csp.List {
	if resp == nil || resp.Header == nil {
		return nil
	}
	self := csp.SelfOf(u)
	var ps []*csp.Policy
	for _, hv := range resp.Header.Values("Content-Security-Policy") {
		ps = append(ps, csp.ParseHeader(hv, csp.Enforce, self)...)
	}
	for _, hv := range resp.Header.Values("Content-Security-Policy-Report-Only") {
		ps = append(ps, csp.ParseHeader(hv, csp.Report, self)...)
	}
	if len(ps) == 0 {
		return nil
	}
	return csp.NewList(ps...)
}

// cspForCommit returns the CSP list a committing document gets from its
// response: only documents rendered from the response's own markup
// (HTML, XML) carry it; the engine's synthesized pages for images, text,
// PDFs and view-source do not (their own markup would be blocked).
func cspForCommit(resp *netload.Response, u *url.URL, viewSource bool) *csp.List {
	if resp == nil || viewSource {
		return nil
	}
	ct := resp.ContentType
	if !(ct == "" || ct == "text/html" || isXMLDocMIME(ct)) {
		return nil
	}
	return cspFromResponse(resp, u)
}

// cspInherits reports whether a document at u takes its creator's policy
// list (local schemes: about:, blob:, data:).
func cspInherits(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "about", "blob", "data":
		return true
	}
	return false
}

// cspSandbox merges the sandbox directives of l's enforced header
// policies into sb (each directive turns sandboxing on; allow-* flags are
// intersected, as with nested sandboxed frames).
func cspSandbox(sb sandboxFlags, l *csp.List) sandboxFlags {
	for _, toks := range l.SandboxTokens() {
		f := parseSandboxTokens(strings.Join(toks, " "))
		sb = combineSandbox(sb, f)
	}
	return sb
}

// combineSandbox returns flags at least as restrictive as both a and b.
func combineSandbox(a, b sandboxFlags) sandboxFlags {
	if !a.on {
		return b
	}
	if !b.on {
		return a
	}
	return inheritSandbox(a, b)
}

// cspReport reports violations of this document: console errors and
// securitypolicyviolation events through the script window, console only
// when the document has none. Loop goroutine.
func (ds *docState) cspReport(vs []csp.Violation, el *dom.Node) {
	if len(vs) == 0 || ds == nil || ds.unloaded {
		return
	}
	if w, ok := ds.win.(*webWindow); ok && w.Window != nil {
		w.ReportCSP(vs, el, "", 0, 0)
		return
	}
	for i := range vs {
		ds.h.Console("error", vs[i].ConsoleMessage())
	}
}

// cspReportLater posts cspReport to the loop (any goroutine).
func (ds *docState) cspReportLater(vs []csp.Violation) {
	if len(vs) == 0 {
		return
	}
	ds.post("csp", func() { ds.cspReport(vs, nil) })
}

// CSPList implements webapi.CSPHost.
func (h webHost) CSPList() *csp.List { return h.ds.cspList() }

// DocumentStatusCode implements webapi.CSPStatusHost.
func (h webHost) DocumentStatusCode() uint16 { return h.ds.csp.status }

// ---------------------------------------------------------------------------
// Fetch gate: every request of the engine's fetcher is checked against
// the CSP list of the document whose context it carries.

type cspDocKey struct{}
type cspReqKey struct{}

// cspReq is per-request CSP information carried in the fetch context.
type cspReq struct {
	nonce, integrity string
	parserInserted   bool
	speculative      bool // preload scanner: blocked silently
	skip             bool // browser-initiated (favicon), not subject to CSP
	// directive overrides the destination's directive (object-src for
	// <object>/<embed> documents, which load as frames)
	directive string
	// checked: cspPrecheck checked and reported the request on the loop;
	// the gate re-enforces it silently (redirect hops are still reported)
	checked bool
}

// withCSPDoc tags ctx with its document. The value is a weak reference,
// as are the page's (agentContext, authContext): a timer on a context
// derived from it (a fetch timeout, context.WithTimeout) stays in the
// runtime's timer heap after it was stopped, until its deadline, and
// must not keep a closed page or a document navigated away from alive
// that long. A document in use is reachable from its page.
func withCSPDoc(ctx context.Context, ds *docState) context.Context {
	return context.WithValue(ctx, cspDocKey{}, weak.Make(ds))
}

// cspDocOf returns the document ctx was tagged with (withCSPDoc), or nil
// (none, or collected: the caller drops the work).
func cspDocOf(ctx context.Context) *docState {
	ds, _ := cspDocRef(ctx)
	return ds
}

// cspDocRef is cspDocOf, also reporting whether ctx was tagged at all.
// The fetch gates refuse a fetch whose document was collected (tagged,
// ds nil) rather than let it through unchecked.
func cspDocRef(ctx context.Context) (ds *docState, tagged bool) {
	w, tagged := ctx.Value(cspDocKey{}).(weak.Pointer[docState])
	return w.Value(), tagged
}

func withCSPReq(ctx context.Context, r cspReq) context.Context {
	return context.WithValue(ctx, cspReqKey{}, r)
}

// errCSPBlocked is the error of a fetch a Content Security Policy blocked.
type cspError struct{}

func (cspError) Error() string { return "blocked by Content Security Policy" }

var errCSPBlocked error = cspError{}

// cspDirectiveForDest maps an engine fetch destination to its effective
// directive ("" for top-level navigations).
func cspDirectiveForDest(d netload.Destination) string {
	switch d {
	case netload.DestDocument:
		return ""
	case netload.DestIframe:
		return csp.FrameSrc
	case netload.DestStyle:
		return csp.StyleSrcElem
	case netload.DestScript:
		return csp.ScriptSrcElem
	case netload.DestImage:
		return csp.ImgSrc
	case netload.DestFont:
		return csp.FontSrc
	case netload.DestMedia:
		return csp.MediaSrc
	case netload.DestObject:
		return csp.ObjectSrc
	}
	return csp.ConnectSrc
}

// cspGate checks a fetch before it starts (fetcher.run, worker
// goroutine). It returns errCSPBlocked when an enforced policy of the
// requesting document blocks it, and reports the violations (not for
// speculative fetches). It also applies upgrade-insecure-requests.
func cspGate(ctx context.Context, req *netload.Request) error {
	ds, tagged := cspDocRef(ctx)
	if ds == nil {
		if tagged {
			return context.Canceled // the document is gone
		}
		return nil
	}
	l := ds.cspList()
	if l.Empty() {
		return nil
	}
	ri, _ := ctx.Value(cspReqKey{}).(cspReq)
	if ri.skip {
		return nil
	}
	if l.UpgradeInsecureRequests() && req.Dest != netload.DestDocument && req.UpgradeHTTP == nil {
		req.UpgradeHTTP = func(*url.URL) bool { return true }
		req.URL = cspUpgraded(l, req.URL)
	}
	dir := cspDirectiveForDest(req.Dest)
	if ri.directive != "" {
		dir = ri.directive
	}
	if dir == "" || req.URL == nil {
		return nil
	}
	r := l.CheckRequest(csp.Request{Directive: dir, URL: req.URL, Nonce: ri.nonce, Integrity: ri.integrity, ParserInserted: ri.parserInserted})
	if !ri.speculative && !ri.checked {
		ds.cspReportLater(r.Violations)
	}
	if !r.Allowed {
		return errCSPBlocked
	}
	req.CheckRedirect = chainRedirectCheck(req.CheckRedirect, cspRedirectHook(ds, l, dir, ri))
	return nil
}

// cspRedirectHook returns the netload.Request.CheckRedirect of a request
// checked against directive dir: every redirect is checked (host-source
// paths ignored, after upgrade-insecure-requests) before it is followed,
// as in Chromium. Goroutine-safe.
func cspRedirectHook(ds *docState, l *csp.List, dir string, ri cspReq) func(*netload.RedirectHop) error {
	return func(h *netload.RedirectHop) error {
		if h == nil || h.URL == nil || h.Index > 32 {
			return nil
		}
		r := l.CheckRequest(csp.Request{Directive: dir, URL: cspUpgraded(l, h.URL), Redirected: true,
			Nonce: ri.nonce, Integrity: ri.integrity, ParserInserted: ri.parserInserted})
		// reported also for a speculative fetch (preload scanner): its
		// consumer takes the failed result and checks nothing again
		ds.cspReportLater(r.Violations)
		if !r.Allowed {
			return errCSPBlocked
		}
		return nil
	}
}

// chainRedirectCheck runs a, then b.
func chainRedirectCheck(a, b func(*netload.RedirectHop) error) func(*netload.RedirectHop) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return func(h *netload.RedirectHop) error {
		if err := a(h); err != nil {
			return err
		}
		return b(h)
	}
}

// cspSecfetch applies the requesting document's CSP to a fetch an engine
// job makes through secfetch itself (fetcher.startFunc; ctx is the job's
// context): upgrade-insecure-requests, and the redirect check of
// directive for dest. The request itself was checked by cspGate.
func cspSecfetch(ctx context.Context, req *secfetch.Request) {
	ds := cspDocOf(ctx)
	if ds == nil || req == nil {
		return
	}
	l := ds.cspList()
	if l.Empty() {
		return
	}
	ri, _ := ctx.Value(cspReqKey{}).(cspReq)
	if ri.skip {
		return
	}
	if l.UpgradeInsecureRequests() && req.UpgradeHTTP == nil {
		req.UpgradeHTTP = func(*url.URL) bool { return true }
		req.URL = cspUpgraded(l, req.URL)
	}
	dir := cspDirectiveForDest(req.Dest)
	if ri.directive != "" {
		dir = ri.directive
	}
	if dir != "" {
		req.CheckRedirect = chainRedirectCheck(req.CheckRedirect, cspRedirectHook(ds, l, dir, ri))
	}
}

// cspGateResponse checks the redirect hops of a response (every URL
// after the first; host-source paths ignored) after the fact: defence in
// depth for jobs that fetch by other means than the loader with the
// request's CheckRedirect (cspRedirectHook stops a blocked hop before it
// is requested). Content-blocker stand-ins ($redirect) answer the
// original URL itself, which cspGate already checked: a request CSP
// blocks never reaches the blocker, and one the blocker refuses stays
// refused.
func cspGateResponse(ctx context.Context, req *netload.Request, resp *netload.Response) error {
	if resp == nil || len(resp.URLList) < 2 {
		return nil
	}
	ds, tagged := cspDocRef(ctx)
	if ds == nil {
		if tagged {
			return context.Canceled // the document is gone
		}
		return nil
	}
	l := ds.cspList()
	if l.Empty() {
		return nil
	}
	ri, _ := ctx.Value(cspReqKey{}).(cspReq)
	if ri.skip {
		return nil
	}
	dir := cspDirectiveForDest(req.Dest)
	if ri.directive != "" {
		dir = ri.directive
	}
	if dir == "" {
		return nil
	}
	for i, u := range resp.URLList {
		if i == 0 || u == nil || i > 32 {
			continue
		}
		// silent: the redirect hook reported when it ran
		r := l.CheckRequest(csp.Request{Directive: dir, URL: cspUpgraded(l, u), Redirected: true, Nonce: ri.nonce, Integrity: ri.integrity, ParserInserted: ri.parserInserted})
		if !r.Allowed {
			return errCSPBlocked
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Loop-side checks (with reporting) of element-initiated fetches.

// cspNonce returns el's nonce if el is nonceable (HTML "is element
// nonceable": no attribute name or value containing "<script" or
// "<style"), else "".
func cspNonce(el *dom.Node) string {
	if el == nil {
		return ""
	}
	// the [[CryptographicNonce]] slot (webapi: IDL writes, hidden
	// header-policy nonces), else the content attribute
	n := webapi.ElementNonce(el)
	if n == "" {
		return ""
	}
	for _, a := range el.Attrs {
		ln, lv := strings.ToLower(a.Name), strings.ToLower(a.Value)
		if strings.Contains(ln, "<script") || strings.Contains(ln, "<style") ||
			strings.Contains(lv, "<script") || strings.Contains(lv, "<style") {
			return ""
		}
	}
	return n
}

// withFetchCSP runs fn (which starts one fetch through fetchSubPrio or
// fetchCORSPolicy) with ri as that fetch's CSP request information.
func (ds *docState) withFetchCSP(ri cspReq, fn func()) {
	old := ds.cspNextReq
	ds.cspNextReq = &ri
	defer func() { ds.cspNextReq = old }()
	fn()
}

// takeCSPReq returns (and clears) the request information withFetchCSP
// set.
func (ds *docState) takeCSPReq() cspReq {
	if r := ds.cspNextReq; r != nil {
		ds.cspNextReq = nil
		return *r
	}
	return cspReq{}
}

// cspUpgraded returns u upgraded to https when the document's policy has
// upgrade-insecure-requests (the URL CSP must check, CSP3 "main fetch"
// upgrades before the CSP check).
func cspUpgraded(l *csp.List, u *url.URL) *url.URL {
	// potentially trustworthy URLs (localhost, loopback) are left alone,
	// as in Chromium; redirect hops are upgraded by netload's UpgradeHTTP
	// hook, which also leaves private and .test hosts alone
	if u == nil || !strings.EqualFold(u.Scheme, "http") || !l.UpgradeInsecureRequests() || netload.IsPotentiallyTrustworthy(u) {
		return u
	}
	c := *u
	c.Scheme = "https"
	if c.Port() == "80" {
		c.Host = c.Hostname()
	}
	return &c
}

// cspPrecheck checks a subresource fetch on the loop before it is
// started (reporting unless speculative) and marks ri as checked, so the
// fetcher's gate re-enforces it without reporting again. It returns
// whether the fetch may start.
func (ds *docState) cspPrecheck(dest netload.Destination, u *url.URL, ri *cspReq) bool {
	if ri.skip || ri.checked {
		return true
	}
	ri.checked = true
	l := ds.cspList()
	dir := cspDirectiveForDest(dest)
	if l.Empty() || dir == "" || u == nil {
		return true
	}
	r := l.CheckRequest(csp.Request{Directive: dir, URL: cspUpgraded(l, u), Nonce: ri.nonce, Integrity: ri.integrity, ParserInserted: ri.parserInserted})
	if !ri.speculative {
		ds.cspReport(r.Violations, nil)
	}
	return r.Allowed
}

// cspFetchCtx is the fetch context of a checked request.
func (ds *docState) cspFetchCtx(ri cspReq) context.Context {
	if ri == (cspReq{}) {
		return ds.ctx
	}
	return withCSPReq(ds.ctx, ri)
}

// cspBlockedFuture returns a future failed with errCSPBlocked.
func cspBlockedFuture(u *url.URL) *future {
	f := newFuture(u.String())
	f.resolve(nil, errCSPBlocked)
	return f
}

// cspInlineAllowed checks an inline script, style or style attribute of
// el (CSP3 §6.7.3.3) and reports violations at el.
func (ds *docState) cspInlineAllowed(kind csp.InlineKind, el *dom.Node, source string) bool {
	l := ds.cspList()
	if l.Empty() {
		return true
	}
	nonce := ""
	if kind == csp.InlineScript || kind == csp.InlineStyle {
		nonce = cspNonce(el)
	}
	r := l.CheckInline(kind, nonce, source)
	ds.cspReport(r.Violations, el)
	return r.Allowed
}

// cspInlineScriptAllowed checks an inline script element; a script that
// is not parser-inserted is also allowed by 'strict-dynamic'.
func (ds *docState) cspInlineScriptAllowed(el *dom.Node, source string, parserInserted bool) bool {
	l := ds.cspList()
	if l.Empty() {
		return true
	}
	r := l.CheckInlineScript(cspNonce(el), source, parserInserted)
	ds.cspReport(r.Violations, el)
	return r.Allowed
}

// cspSelf is the origin 'self' means in the document's own policies: its
// effective origin when that is a tuple (about:srcdoc and about:blank
// inherit their creator's), else its URL's origin (a sandboxed document
// keeps matching its URL's origin, as in Chromium).
func (ds *docState) cspSelf() csp.Self {
	if !ds.org.IsOpaque() && ds.org.Scheme() != "" {
		return csp.Self{Scheme: ds.org.Scheme(), Host: ds.org.Host(), Port: ds.org.Port()}
	}
	// opaque (sandboxed) origin: Chromium uses the precursor origin, the
	// URL's for a network document, the creator's for about:srcdoc,
	// about:blank and the like
	if s := csp.SelfOf(ds.url); s.Scheme != "" {
		return s
	}
	return ds.csp.precursor
}

// cspMeta applies a <meta http-equiv=content-security-policy> element
// once it is inserted (CSP3 §3.3, HTML "Content security policy state"):
// only a child of <head>, only once per element, an enforced policy from
// then on (earlier requests and scripts are not affected).
func (ds *docState) cspMeta(n *dom.Node) {
	if ds.csp.metaSeen[n] || ds.unloaded {
		return
	}
	content, ok := n.GetAttribute("content")
	content = strings.TrimSpace(content)
	if !ok || content == "" {
		return
	}
	if ds.csp.metaSeen == nil {
		ds.csp.metaSeen = map[*dom.Node]bool{}
	}
	if len(ds.csp.metaSeen) >= csp.MaxPolicies {
		return
	}
	ds.csp.metaSeen[n] = true
	if p := n.Parent; p == nil || !p.IsHTMLElement("head") {
		ds.h.Console("error", "The Content Security Policy '"+clipStr(content, 256)+"' was delivered via a <meta> element outside the document's <head>, which is disallowed. The policy has been ignored.")
		return
	}
	ps := csp.ParseMeta(content, ds.cspSelf())
	ds.cspFreezeStyles()
	for _, p := range ps {
		for _, w := range p.Warnings {
			ds.h.Console("error", w)
		}
	}
	ds.cspSet(ds.cspList().With(ps...))
}

func clipStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// cspInstallStyleHooks connects the resolver's style-src hooks.
func (ds *docState) cspInstallStyleHooks() {
	ds.res.StyleBlocked = func(n *dom.Node, text string) bool {
		return ds.cspStyleDecide(&ds.csp.style, csp.InlineStyle, n, text)
	}
	ds.res.StyleAttrBlocked = func(n *dom.Node, value string) bool {
		return ds.cspStyleDecide(&ds.csp.styleAttr, csp.InlineStyleAttr, n, value)
	}
}

// cspStyleDecide decides (once per element and text) whether an inline
// style must be blocked, reporting the violations when first decided.
func (ds *docState) cspStyleDecide(m *map[*dom.Node]styleDecision, kind csp.InlineKind, n *dom.Node, text string) bool {
	if d, ok := (*m)[n]; ok && d.text == text {
		return d.blocked
	}
	l := ds.cspList()
	if l.Empty() {
		return false
	}
	blocked := !ds.cspInlineAllowed(kind, n, text)
	if *m == nil || len(*m) >= maxStyleDecisions {
		*m = map[*dom.Node]styleDecision{}
	}
	(*m)[n] = styleDecision{text: text, blocked: blocked}
	return blocked
}

// cspStyleNoted is called when a <style> element is inserted or its
// children change: Chromium checks an inline style when the element is
// processed, so the violation is reported in document order with the
// other violations rather than at the next style resolution. While the
// parser runs, the element may still be receiving text: it is decided
// when the parser inserts the next element (cspFlushStyles).
func (ds *docState) cspStyleNoted(n *dom.Node) {
	if ds.cspList().Empty() || n == nil || !n.IsConnected() {
		return
	}
	if ds.parsing {
		for _, p := range ds.csp.stylePending {
			if p == n {
				return
			}
		}
		if len(ds.csp.stylePending) < 64 {
			ds.csp.stylePending = append(ds.csp.stylePending, n)
			return
		}
		ds.cspFlushStyles()
	}
	ds.cspStyleDecideNow(n)
}

// cspFlushStyles decides the <style> elements cspStyleNoted deferred.
func (ds *docState) cspFlushStyles() {
	p := ds.csp.stylePending
	if len(p) == 0 {
		return
	}
	ds.csp.stylePending = nil
	for _, n := range p {
		if n.IsConnected() {
			ds.cspStyleDecideNow(n)
		}
	}
}

func (ds *docState) cspStyleDecideNow(n *dom.Node) {
	if t, ok := n.GetAttribute("type"); ok && t != "" && !strings.EqualFold(strings.TrimSpace(t), "text/css") {
		return // not a style sheet (style.Resolver ignores it too)
	}
	ds.cspStyleDecide(&ds.csp.style, csp.InlineStyle, n, n.TextContent())
}

// cspStyleAllowed records value as an allowed style attribute of el (a
// CSSOM write, webapi Window.OnCSSOMStyleWrite).
func (ds *docState) cspStyleAllowed(el *dom.Node, value string) {
	if ds.cspList().Empty() || el == nil {
		return
	}
	if ds.csp.styleAttr == nil || len(ds.csp.styleAttr) >= maxStyleDecisions {
		ds.csp.styleAttr = map[*dom.Node]styleDecision{}
	}
	ds.csp.styleAttr[el] = styleDecision{text: value}
}

// cspFreezeStyles decides the inline styles present before a new meta
// policy under the policies in force so far: an inline style processed
// before the policy is not affected by it (Chromium checks inline styles
// when they are processed).
func (ds *docState) cspFreezeStyles() {
	if ds.doc == nil {
		return
	}
	l := ds.cspList()
	count := 0
	ds.doc.Walk(func(n *dom.Node) bool {
		if count++; count > 100000 {
			return false
		}
		if n.Type != dom.ElementNode {
			return true
		}
		if v, ok := n.GetAttribute("style"); ok && v != "" {
			if _, seen := ds.csp.styleAttr[n]; !seen && (l.Empty() || l.CheckInline(csp.InlineStyleAttr, "", v).Allowed) {
				ds.cspStyleAllowedForce(&ds.csp.styleAttr, n, v)
			}
		}
		if n.LocalName == "style" && (n.Namespace == dom.NamespaceHTML || n.Namespace == dom.NamespaceSVG) {
			t := n.TextContent()
			if _, seen := ds.csp.style[n]; !seen && (l.Empty() || l.CheckInline(csp.InlineStyle, cspNonce(n), t).Allowed) {
				ds.cspStyleAllowedForce(&ds.csp.style, n, t)
			}
		}
		return true
	})
}

func (ds *docState) cspStyleAllowedForce(m *map[*dom.Node]styleDecision, n *dom.Node, text string) {
	if *m == nil || len(*m) >= maxStyleDecisions {
		*m = map[*dom.Node]styleDecision{}
	}
	(*m)[n] = styleDecision{text: text}
}

// cspBaseAllowed is the document's dom.Document.BaseAllowed: base-uri
// (no default-src fallback). A refused URL is reported once.
func (ds *docState) cspBaseAllowed(u *url.URL) bool {
	l := ds.cspList()
	if l.Empty() {
		return true
	}
	r := l.CheckRequest(csp.Request{Directive: csp.BaseURI, URL: u})
	if len(r.Violations) > 0 && ds.csp.baseReported != u.String() {
		ds.csp.baseReported = u.String()
		ds.cspReport(r.Violations, nil)
	}
	return r.Allowed
}

// cspInstallWindowHooks connects the script window's CSP hooks (CSSOM
// style writes).
func (ds *docState) cspInstallWindowHooks(w *webapi.Window) {
	w.OnCSSOMStyleWrite = func(el *dom.Node, value string) { ds.cspStyleAllowed(el, value) }
	w.OnNodeCloned = ds.cspNodeCloned
}

// cspNodeCloned gives the style attributes of a clone the decisions of
// the source elements (deciding a source first if needed), walking both
// trees in step (bounded).
func (ds *docState) cspNodeCloned(src, clone *dom.Node) {
	if ds.cspList().Empty() || src == nil || clone == nil {
		return
	}
	budget := 100000
	var walk func(a, b *dom.Node, depth int)
	walk = func(a, b *dom.Node, depth int) {
		if budget--; budget < 0 || depth > 512 || a.Type != b.Type {
			return
		}
		if a.Type == dom.ElementNode {
			if v, ok := a.GetAttribute("style"); ok && v != "" {
				if bv, _ := b.GetAttribute("style"); bv == v {
					blocked := ds.cspStyleDecide(&ds.csp.styleAttr, csp.InlineStyleAttr, a, v)
					if ds.csp.styleAttr == nil || len(ds.csp.styleAttr) >= maxStyleDecisions {
						ds.csp.styleAttr = map[*dom.Node]styleDecision{}
					}
					ds.csp.styleAttr[b] = styleDecision{text: v, blocked: blocked}
				}
			}
		}
		ca, cb := a.FirstChild, b.FirstChild
		for ca != nil && cb != nil {
			walk(ca, cb, depth+1)
			ca, cb = ca.NextSibling, cb.NextSibling
		}
	}
	walk(src, clone, 0)
}

// cspJSURLAllowed checks a javascript: navigation against the
// initiating document's policies (HTML "navigate", CSP3 §4.2.4 with type
// "navigation": script-src-elem, 'unsafe-inline' or 'unsafe-hashes' with
// a hash of the whole URL) and reports violations there.
// Browser-initiated runs (no source) are not subject to page policies.
func cspJSURLAllowed(source *docState, rawURL string) bool {
	if source == nil {
		return true
	}
	l := source.cspList()
	if l.Empty() {
		return true
	}
	r := l.CheckInline(csp.InlineNavigation, "", rawURL)
	source.cspReport(r.Violations, nil)
	return r.Allowed
}

// cspHeaderWarnings logs the parse diagnostics of the document's header
// policies (Chromium logs them as console errors when the document
// commits).
func (ds *docState) cspHeaderWarnings() {
	n := 0
	for _, p := range ds.cspList().Policies() {
		if p.Origin != csp.FromHeader {
			continue
		}
		for _, w := range p.Warnings {
			if n++; n > 32 {
				return
			}
			ds.h.Console("error", w)
		}
		if p.Disposition == csp.Report {
			if _, ok := p.Directive(csp.Sandbox); ok {
				ds.h.Console("error", "The Content Security Policy directive 'sandbox' is ignored when delivered in a report-only policy.")
			}
			if _, ok := p.Directive(csp.UpgradeInsec); ok {
				ds.h.Console("error", "The Content Security Policy directive 'upgrade-insecure-requests' is ignored when delivered in a report-only policy.")
			}
		}
	}
}

// cspFormRedirectsAllowed checks the redirect hops of a form submission's
// navigation response against the submitting document's form-action
// (CSP3 §6.4.1: the directive applies to redirects; netload follows them
// itself, so the hops are checked once the response is in, before it
// commits). Violations name the URL the form was sent to, as Chromium's
// do.
// cspFormActionHook returns the netload.Request.CheckRedirect of a form
// submission navigation (nil if none applies): each redirect is checked
// against the submitting document's form-action before it is followed;
// the violation names the form's action URL, as in Chromium.
// Goroutine-safe (the document's list is read once, here).
func cspFormActionHook(req navRequest, action *url.URL) func(*netload.RedirectHop) error {
	if !req.formSubmit || req.source == nil {
		return nil
	}
	ds := req.source
	l := ds.cspList()
	if l.Empty() || !l.Has(csp.FormAction) {
		return nil
	}
	return func(h *netload.RedirectHop) error {
		if h == nil || h.URL == nil || h.Index > 32 {
			return nil
		}
		r := l.CheckRequest(csp.Request{Directive: csp.FormAction, URL: h.URL, Redirected: true})
		if len(r.Violations) > 0 {
			for j := range r.Violations {
				r.Violations[j].URL = action
				r.Violations[j].BlockedURI = csp.StripURL(action)
			}
			ds.cspReportLater(r.Violations)
		}
		if !r.Allowed {
			return errCSPBlocked
		}
		return nil
	}
}

func cspFormRedirectsAllowed(req navRequest, resp *netload.Response) bool {
	if !req.formSubmit || req.source == nil || resp == nil || len(resp.URLList) < 2 {
		return true
	}
	l := req.source.cspList()
	if l.Empty() {
		return true
	}
	for i, u := range resp.URLList {
		if i == 0 || u == nil || i > 32 {
			continue
		}
		// silent: cspFormActionHook reported before the hop was followed
		r := l.CheckRequest(csp.Request{Directive: csp.FormAction, URL: u, Redirected: true})
		if !r.Allowed {
			return false
		}
	}
	return true
}

// privilegedRunner is implemented by webapi.Window: an embedder
// evaluation (Page.Eval) whose string compilation CSP does not restrict.
type privilegedRunner interface {
	ExecuteScriptPrivileged(src, url string)
}

// cspPopupInit returns the opener's CSP list and 'self' for the first
// document of a page opened by window.open (ok false otherwise, or once
// the popup committed a document). Loop goroutine.
func (p *Page) cspPopupInit() (*csp.List, csp.Self, bool) {
	s := p.rel.snap.Load()
	if s == nil {
		return nil, csp.Self{}, false
	}
	s.mu.Lock()
	first := s.page == p && !s.navigated && s.scriptOpened
	s.mu.Unlock()
	if !first {
		return nil, csp.Self{}, false
	}
	return s.initCSP, s.initSelf, true
}

// cspUpgradeNavigation applies upgrade-insecure-requests to a top-level
// navigation (UIR §4.1 "upgrade insecure navigations set"): a page whose
// enforced policy has the directive upgrades its navigations to http URLs
// of its own host (Chromium keys the set by host). Frame navigations are
// upgraded whatever their host (cspGate). Browser-initiated navigations
// are not affected.
func cspUpgradeNavigation(req navRequest, u *url.URL) *url.URL {
	ds := req.source
	if ds == nil || u == nil || !strings.EqualFold(u.Scheme, "http") {
		return u
	}
	l := ds.cspList()
	if !l.UpgradeInsecureRequests() || !strings.EqualFold(u.Hostname(), ds.cspSelf().Host) {
		return u
	}
	return cspUpgraded(l, u)
}
