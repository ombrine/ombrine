package webapi

// Content Security Policy enforcement in webapi (CSP3). Policies are
// parsed and matched by internal/csp; the engine stores a document's list
// (headers, <meta http-equiv>, inherited) and exposes it through CSPHost.
// A worker global keeps the list of its own script response (or its
// creator's for blob:/data: workers) in its worker host.
//
// ReportCSP is the single reporting path: every violation is logged to
// the console in Chromium's wording and fires a securitypolicyviolation
// event (ReportCSPViolation). Report delivery (report-uri, report-to) is
// not implemented.

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
)

// CSPHost is implemented by hosts whose document (or worker) has a
// Content Security Policy list. CSPList returns the current list (nil or
// empty: no policy); lists are immutable, so the result may be kept for
// the duration of a check. Goroutine-safe.
type CSPHost interface {
	CSPList() *csp.List
}

// CSPList returns the window's current CSP list (nil: no policy).
func (w *Window) CSPList() *csp.List {
	if w == nil || w.host == nil {
		return nil
	}
	if h, ok := w.host.(CSPHost); ok {
		return h.CSPList()
	}
	return nil
}

// ReportCSP reports the violations of a check: a console error per
// violation (Chromium's wording, "[Report Only] " for report-only
// policies) and a securitypolicyviolation event each. el is the element
// of an inline violation (nil for request, eval and navigation
// violations); sourceFile/line/col locate the script responsible, if
// known. Loop goroutine only (the console); the events are queued.
func (w *Window) ReportCSP(vs []csp.Violation, el *dom.Node, sourceFile string, line, col uint32) {
	if w == nil {
		return
	}
	for i := range vs {
		v := &vs[i]
		if v.Kind != csp.KindWasmEval || v.ReportOnly {
			// an enforced Wasm violation logs nothing in Chromium (the
			// CompileError says it all)
			w.consoleOut("error", v.ConsoleMessage())
		}
		raw := ""
		if v.Policy != nil {
			raw = v.Policy.Raw
		}
		w.ReportCSPViolation(CSPViolation{
			Element:            el,
			BlockedURI:         v.BlockedURI,
			EffectiveDirective: v.EffectiveDirective,
			ViolatedDirective:  v.EffectiveDirective,
			OriginalPolicy:     raw,
			SourceFile:         sourceFile,
			LineNumber:         line,
			ColumnNumber:       col,
			Sample:             v.Sample,
			ReportOnly:         v.ReportOnly,
			StatusCode:         w.cspStatusCode(),
		})
	}
}

// CSPStatusHost is implemented by hosts that know the HTTP status of the
// document's response (SecurityPolicyViolationEvent.statusCode).
type CSPStatusHost interface {
	DocumentStatusCode() uint16
}

func (w *Window) cspStatusCode() uint16 {
	if h, ok := w.host.(CSPStatusHost); ok {
		return h.DocumentStatusCode()
	}
	return 0
}

// cspAllowsRequest checks a request of this window against its CSP list
// (directive: csp.ConnectSrc, csp.WorkerSrc, ...), reports violations
// and returns whether the request may proceed. Loop goroutine.
func (w *Window) cspAllowsRequest(directive string, u *url.URL) bool {
	return w.cspCheckRequest(csp.Request{Directive: directive, URL: u})
}

// cspCheckRequest is cspAllowsRequest for a full csp.Request (nonce,
// parser-inserted flag, redirect). Loop goroutine.
func (w *Window) cspCheckRequest(r csp.Request) bool {
	l := w.CSPList()
	if l.Empty() || r.URL == nil {
		return true
	}
	res := l.CheckRequest(r)
	if len(res.Violations) > 0 {
		file, line, col := w.cspScriptLocation()
		w.ReportCSP(res.Violations, nil, file, line, col)
	}
	return res.Allowed
}

// cspSecfetch arms a secfetch request with CSP's per-redirect check
// (CSP3 §4.1.3, before each redirect is followed, as in Chromium) and
// upgrade-insecure-requests on every hop: base gives the directive and
// the nonce, integrity and parser metadata; report receives violations
// (from the fetching goroutine; nil: not reported). The request URL
// itself must have been checked (and upgraded) by the caller.
func cspSecfetch(sr *secfetch.Request, l *csp.List, base csp.Request, report func([]csp.Violation)) {
	if sr == nil || l.Empty() {
		return
	}
	uir := l.UpgradeInsecureRequests()
	if uir && sr.UpgradeHTTP == nil {
		sr.UpgradeHTTP = func(*url.URL) bool { return true }
	}
	sr.CheckRedirect = func(h *netload.RedirectHop) error {
		if h == nil || h.URL == nil || h.Index > 32 {
			return nil
		}
		r := base
		r.URL, r.Redirected = h.URL, true
		if uir {
			r.URL = cspUpgradeURL(h.URL)
		}
		res := l.CheckRequest(r)
		if len(res.Violations) > 0 && report != nil {
			report(res.Violations)
		}
		if !res.Allowed {
			return errCSPBlocked
		}
		return nil
	}
}

// cspCheckHops runs the per-redirect check (CSP3 §4.1.3) on the hops
// of a finished fetch: urls is the response's URL list, whose first
// entry is the request URL (checked before the request); base gives the
// directive and the nonce, integrity and parser metadata. Pure and
// goroutine-safe. Defence in depth after cspSecfetch's hook, which
// stopped (and reported) a blocked hop before it was requested.
func cspCheckHops(l *csp.List, base csp.Request, urls []*url.URL) csp.Result {
	res := csp.Result{Allowed: true}
	if l.Empty() || len(urls) < 2 {
		return res
	}
	for i, u := range urls[1:] {
		if i >= 32 || u == nil {
			break
		}
		r := base
		r.URL, r.Redirected = u, true
		hr := l.CheckRequest(r)
		res.Violations = append(res.Violations, hr.Violations...)
		if !hr.Allowed {
			res.Allowed = false
			break // the fetch stops at the first blocked hop
		}
	}
	return res
}

// cspPostReport reports violations found off the loop (a fetch
// goroutine) from a task. Goroutine-safe.
func (w *Window) cspPostReport(vs []csp.Violation) {
	if len(vs) == 0 {
		return
	}
	w.Post("csp-violation", func() { w.ReportCSP(vs, nil, "", 0, 0) })
}

// cspUpgrade applies upgrade-insecure-requests (CSP UIR §4.1, "Upgrade
// request to a potentially trustworthy URL"): with an enforced policy
// that has the directive, an http: URL becomes https: and a ws: URL
// wss: (port 80 becomes 443). u itself is not modified.
func (w *Window) cspUpgrade(u *url.URL) *url.URL {
	if u == nil || !w.CSPList().UpgradeInsecureRequests() {
		return u
	}
	return cspUpgradeURL(u)
}

func cspUpgradeURL(u *url.URL) *url.URL {
	var scheme string
	switch strings.ToLower(u.Scheme) {
	case "http":
		scheme = "https"
	case "ws":
		scheme = "wss"
	default:
		return u
	}
	c := *u
	c.Scheme = scheme
	if c.Port() == "80" {
		c.Host = strings.TrimSuffix(c.Host, ":80") + ":443"
	}
	return &c
}

// cspScriptLocation returns the location (URL, line, column) of the
// innermost script frame running, for a violation's sourceFile,
// lineNumber and columnNumber; "" when no script runs or the script is
// muted. Loop goroutine; it creates an error object, so call it only
// when there is a violation to report.
func (w *Window) cspScriptLocation() (string, uint32, uint32) {
	if w == nil || w.rt == nil {
		return "", 0, 0
	}
	e, ok := w.rt.NewError(js.GenericError, "").(*js.Exception)
	if !ok || e == nil {
		return "", 0, 0
	}
	st := e.Stack
	for n := 0; n < 16 && st != ""; n++ {
		line := st
		if i := strings.IndexByte(st, '\n'); i >= 0 {
			line, st = st[:i], st[i+1:]
		} else {
			st = ""
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "at ") {
			continue
		}
		m := stackLocRe.FindStringSubmatch(line)
		if m == nil {
			continue // a native frame
		}
		if w.mutedScript(m[1]) {
			return "", 0, 0
		}
		ln, _ := strconv.ParseUint(m[2], 10, 32)
		col, _ := strconv.ParseUint(m[3], 10, 32)
		return m[1], uint32(ln), uint32(col)
	}
	return "", 0, 0
}

// cspBlockedDirective returns the directive text of the first enforced
// violation (for exception messages).
func cspBlockedDirective(vs []csp.Violation) string {
	for i := range vs {
		if !vs[i].ReportOnly {
			return vs[i].DirectiveText
		}
	}
	return ""
}

// cspAllowsEval implements EnsureCSPDoesNotBlockStringCompilation for
// eval, the Function constructors and string timers: violations are
// reported (sample: the source, for 'report-sample'); blocked is the
// directive text of the enforced policy that blocks it ("" if allowed).
// Loop goroutine.
func (w *Window) cspAllowsEval(sample string) (blocked string) {
	l := w.CSPList()
	if l.Empty() {
		return ""
	}
	res := l.CheckEval(sample)
	if len(res.Violations) > 0 {
		file, line, col := w.cspScriptLocation()
		w.ReportCSP(res.Violations, nil, file, line, col)
	}
	if res.Allowed {
		return ""
	}
	if d := cspBlockedDirective(res.Violations); d != "" {
		return d
	}
	return "script-src"
}

// cspEvalErrorMessage is the message of the EvalError Chromium throws
// for a blocked eval or Function constructor (including its unbalanced
// closing quote).
func cspEvalErrorMessage(directive string) string {
	return "Evaluating a string as JavaScript violates the following Content Security Policy directive because 'unsafe-eval' is not an allowed source of script: " + directive + "\"."
}

// cspAllowsInline checks inline script of kind (csp.InlineScriptAttr for
// an event handler content attribute of el, csp.InlineNavigation for a
// javascript: URL, whose source is the whole URL) and reports
// violations, targeted at el. Loop goroutine.
func (w *Window) cspAllowsInline(kind csp.InlineKind, el *dom.Node, source string) bool {
	l := w.CSPList()
	if l.Empty() {
		return true
	}
	res := l.CheckInline(kind, "", source)
	if len(res.Violations) > 0 {
		file, line, col := w.cspScriptLocation()
		w.ReportCSP(res.Violations, el, file, line, col)
	}
	return res.Allowed
}

// cspListFromResponse returns the CSP list delivered with a worker
// script response (its Content-Security-Policy and
// Content-Security-Policy-Report-Only headers; nil if none). self is the
// response URL.
func cspListFromResponse(h http.Header, self *url.URL) *csp.List {
	var ps []*csp.Policy
	s := csp.SelfOf(self)
	for _, v := range h.Values("Content-Security-Policy") {
		ps = append(ps, csp.ParseHeader(v, csp.Enforce, s)...)
	}
	for _, v := range h.Values("Content-Security-Policy-Report-Only") {
		ps = append(ps, csp.ParseHeader(v, csp.Report, s)...)
	}
	if len(ps) == 0 {
		return nil
	}
	return csp.NewList(ps...)
}

// ---------------------------------------------------------------------------
// Script fetch options of module and classic scripts (CSP3 nonce and
// parser metadata of the module graph fetches webapi makes)

// cspScriptOpts are the CSP-relevant script fetch options of a script:
// its cryptographic nonce and parser metadata, which the module scripts
// it imports inherit (HTML "descendant script fetch options").
type cspScriptOpts struct {
	nonce  string
	parser bool // parser-inserted
	// refPolicy: the script element's referrer policy (referrer.go)
	refPolicy string
	// referrer: the importing module's URL (for static module imports)
	referrer string
}

// maxCSPScriptOpts bounds the remembered script fetch options per window.
const maxCSPScriptOpts = 4096

// elementNonce returns the element's [[CryptographicNonce]] (the nonce
// IDL slot if set, else the nonce content attribute).
// ElementNonce is el's [[CryptographicNonce]] (HTML "nonce attributes"):
// the slot set by the nonce IDL attribute or by nonce hiding, else the
// content attribute. Loop goroutine.
func ElementNonce(el *dom.Node) string { return elementNonce(el) }

// hideNonce implements the HTML "nonce attributes" insertion steps: when
// el becomes connected in a document whose CSP list has a header-delivered
// policy, its nonce moves to the slot and the content attribute is set to
// "" (so CSS attribute selectors cannot exfiltrate it).
func (w *Window) hideNonce(el *dom.Node) {
	v, ok := el.GetAttrNoNS("nonce")
	if !ok || v == "" || !(el.IsHTML() || el.IsSVG()) {
		return
	}
	if l := w.CSPList(); l.Empty() || !l.HeaderDelivered() {
		return
	}
	if s, ok := el.UserData(nonceSlotKey).(*string); ok && s != nil {
		v = *s
	}
	w.hidingNonce = true
	el.SetAttribute("nonce", "")
	w.hidingNonce = false
	el.SetUserData(nonceSlotKey, &v)
}

func elementNonce(el *dom.Node) string {
	if el == nil {
		return ""
	}
	if s, ok := el.UserData(nonceSlotKey).(*string); ok && s != nil {
		return *s
	}
	v, _ := el.GetAttrNoNS("nonce")
	return v
}

// noteScriptOpts remembers the fetch options of the script at url run
// for element el (ExecuteScript, ExecuteModule). Loop goroutine.
func (w *Window) noteScriptOpts(url string, el *dom.Node) {
	if el == nil || url == "" {
		return
	}
	w.setScriptOpts(url, cspScriptOpts{nonce: elementNonce(el), parser: el.ParserInserted(), refPolicy: elementReferrerPolicy(el)})
}

func (w *Window) setScriptOpts(url string, o cspScriptOpts) {
	if w.scriptOpts == nil {
		if o == (cspScriptOpts{}) {
			return
		}
		w.scriptOpts = map[string]cspScriptOpts{}
	}
	if _, ok := w.scriptOpts[url]; !ok && len(w.scriptOpts) >= maxCSPScriptOpts {
		return
	}
	w.scriptOpts[url] = o
}

// inheritScriptOpts records that the module at child is imported by the
// script at referrer (moduleLoader.ResolveModule). Loop goroutine.
func (w *Window) inheritScriptOpts(child, referrer string) {
	o := w.scriptOpts[referrer]
	if referrer != "" {
		o.referrer = referrer
	}
	if o != (cspScriptOpts{}) {
		w.setScriptOpts(child, o)
	}
}

// cspAllowsModule checks a module script fetch (static import, import(),
// import-map target) against script-src-elem with the options inherited
// from its importer; report: report violations (false for the
// speculative graph prefetch, which skips what the check would block and
// leaves it to LoadModule). Loop goroutine.
func (w *Window) cspAllowsModule(u *url.URL, report bool) bool {
	l := w.CSPList()
	if l.Empty() || u == nil {
		return true
	}
	o := w.scriptOpts[u.String()]
	r := csp.Request{Directive: csp.ScriptSrcElem, URL: u, Nonce: o.nonce, ParserInserted: o.parser}
	if !report {
		return l.CheckRequest(r).Allowed
	}
	return w.cspCheckRequest(r)
}

// cspAllowsScriptElement checks a script element webapi runs itself
// (runScriptElement: script-inserted scripts when the engine does not
// take them, and the parser of a document.open()ed document): an inline
// script (u nil) against script-src-elem's inline rules, an external one
// as a script-src-elem request, with the element's nonce and parser
// metadata. Violations are reported. Loop goroutine.
func (w *Window) cspAllowsScriptElement(el *dom.Node, u *url.URL) bool {
	if u == nil {
		if el == nil {
			return true
		}
		return w.cspAllowsInlineScriptElement(el, el.ChildTextContent())
	}
	l := w.CSPList()
	if l.Empty() || el == nil {
		return true
	}
	r := cspScriptElementRequest(el)
	r.URL = u
	return w.cspCheckRequest(r)
}

// cspAllowsInlineScriptElement checks an inline script element's final
// source text (after Trusted Types default-policy transformation) against
// script-src-elem inline rules.
func (w *Window) cspAllowsInlineScriptElement(el *dom.Node, text string) bool {
	l := w.CSPList()
	if l.Empty() || el == nil {
		return true
	}
	res := l.CheckInlineScript(elementNonce(el), text, el.ParserInserted())
	if len(res.Violations) > 0 {
		file, line, col := w.cspScriptLocation()
		w.ReportCSP(res.Violations, el, file, line, col)
	}
	return res.Allowed
}

// cspScriptElementRequest is the CSP request of a script element's fetch
// (URL unset).
func cspScriptElementRequest(el *dom.Node) csp.Request {
	integrity, _ := el.GetAttrNoNS("integrity")
	return csp.Request{Directive: csp.ScriptSrcElem, Nonce: elementNonce(el),
		Integrity: integrity, ParserInserted: el.ParserInserted()}
}

// cspConsoleURL is a URL as Chromium prints it in CSP console messages
// (without credentials).
func cspConsoleURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	c.User = nil
	return c.String()
}

// cspNetRequest makes doFetch check nr's redirect hops against the
// window's connect-src. Loop goroutine.
func (w *Window) cspNetRequest(nr *netRequest) {
	if l := w.CSPList(); !l.Empty() {
		nr.csp, nr.cspReport = l, w.cspPostReport
	}
}

// cspRedirectHopsAllowed checks the redirect hops of a response fetched
// for this window (its URL list) with base (directive, nonce, parser
// metadata), reporting violations. Loop goroutine.
func (w *Window) cspRedirectHopsAllowed(base csp.Request, urls []*url.URL) bool {
	l := w.CSPList()
	if l.Empty() || len(urls) < 2 {
		return true
	}
	res := cspCheckHops(l, base, urls)
	if len(res.Violations) > 0 {
		w.ReportCSP(res.Violations, nil, "", 0, 0)
	}
	return res.Allowed
}
