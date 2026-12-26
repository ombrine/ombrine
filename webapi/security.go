package webapi

// Security-aware script fetching (module graphs, script-inserted
// scripts), muted errors and URL-rewrite checks. Every decision is made
// against the window's effective origin (EffectiveOrigin), never the
// document URL's origin.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/coi"
	"browser/internal/csp"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/netload"
)

// CORSSetting is the state of a crossorigin content attribute.
type CORSSetting int

const (
	CORSNone           CORSSetting = iota // attribute absent: no-cors
	CORSAnonymous                         // "anonymous", "" or an invalid value
	CORSUseCredentials                    // "use-credentials"
)

// CrossOriginSetting returns the CORS settings attribute state of el.
func CrossOriginSetting(el *dom.Node) CORSSetting {
	v, ok := el.GetAttrNoNS("crossorigin")
	if !ok {
		return CORSNone
	}
	if strings.EqualFold(strings.TrimSpace(v), "use-credentials") {
		return CORSUseCredentials
	}
	return CORSAnonymous
}

// scriptFetch is the result of fetching a script.
type scriptFetch struct {
	text  string
	url   string // final response URL (request URL when muted)
	muted bool   // cross-origin classic script without CORS: errors are muted
}

// fetchScript fetches a script for this window. Module scripts (module)
// use CORS mode (credentials "same-origin" unless crossorigin is
// use-credentials), require a JavaScript MIME type and fail on opaque
// responses; classic scripts use no-cors unless crossorigin is set, and a
// cross-origin classic script fetched without CORS is "muted".
func (w *Window) fetchScript(ctx context.Context, u *url.URL, module bool, cors CORSSetting) (*scriptFetch, error) {
	return w.scriptFetcher(u, module, cors)(ctx)
}

// scriptFetcher reads what fetchScript needs from the window (on its
// goroutine) and returns the fetch itself, which may run on any
// goroutine.
func (w *Window) scriptFetcher(u *url.URL, module bool, cors CORSSetting) func(ctx context.Context) (*scriptFetch, error) {
	base := csp.Request{Directive: csp.ScriptSrcElem}
	if module && u != nil {
		o := w.scriptOpts[u.String()]
		base.Nonce, base.ParserInserted = o.nonce, o.parser
	}
	return w.scriptFetcherCSP(u, module, cors, base)
}

// scriptFetcherCSP is scriptFetcher with the CSP request (directive,
// nonce, parser metadata) its redirect hops are checked with.
func (w *Window) scriptFetcherCSP(u *url.URL, module bool, cors CORSSetting, base csp.Request) func(ctx context.Context) (*scriptFetch, error) {
	refURL, noRef := w.referrerSource()
	if module && u != nil && !noRef {
		if r := w.scriptOpts[u.String()].referrer; r != "" {
			if ru, err := netload.ParseURL(r); err == nil && (strings.EqualFold(ru.Scheme, "http") || strings.EqualFold(ru.Scheme, "https")) {
				refURL = ru
			}
		}
	}
	sc := scriptFetchCtx{ld: w.host.Loader(), org: w.effOrigin(), blob: w.blobClient(), initiator: w.docURL(), top: w.topDocURL(), space: w.addrSpace(),
		referrer: refURL, noReferrer: noRef,
		allow: w.opts.ScriptURLAllowed, crossSite: w.crossSiteAncestor(),
		coep: w.opts.EmbedderPolicy, coiReport: w.coiReporter()} // coi.go
	if u != nil { // the script element's referrer policy, inherited by imports (referrer.go)
		sc.refPolicy = w.refPolicyOr(w.scriptOpts[u.String()].refPolicy)
	}
	if l := w.CSPList(); !l.Empty() {
		sc.csp, sc.cspBase, sc.w = l, base, w
	}
	// Subresource Integrity (sri.go): the element's integrity metadata,
	// else (modules) the import map's entry for the URL
	sc.integrity = base.Integrity
	if sc.integrity == "" && module && u != nil {
		sc.integrity = w.ModuleIntegrity(u.String())
	}
	if sc.integrity != "" {
		sc.logErr = func(m string) { w.Post("networking", func() { w.consoleOut("error", m) }) }
	}
	return func(ctx context.Context) (*scriptFetch, error) { return sc.fetch(ctx, u, module, cors) }
}

// scriptFetchCtx is the window state a script fetch uses.
type scriptFetchCtx struct {
	ld             *netload.Loader
	org            origin.Origin
	blob           blobClient // the global's storage identity (blob: URLs, network_blob.go)
	initiator, top *url.URL
	referrer       *url.URL
	noReferrer     bool
	space          netload.AddressSpace
	allow          func(*url.URL) bool // Options.ScriptURLAllowed
	crossSite      bool                // netload.Request.CrossSiteAncestor (crosssite.go)
	refPolicy      string              // referrer policy (referrer.go)
	coep           coi.EmbedderPolicy  // the global's embedder policy (coi.go)
	coiReport      func(level, msg string)
	// csp checks the redirect hops (nil: no policy); violations are
	// reported to w from a task
	csp     *csp.List
	cspBase csp.Request
	w       *Window
	// integrity is the SRI metadata to check ("" none); logErr posts
	// its console errors to the window (goroutine-safe)
	integrity string
	logErr    func(string)
}

// errCSPBlocked is the error of a fetch a Content Security Policy
// blocked (the violation is reported separately).
var errCSPBlocked = errors.New("blocked by the page's Content Security Policy")

// errScriptRefused is the error of a script fetch the embedder refused
// (Options.ScriptURLAllowed).
var errScriptRefused = errors.New("blocked by the JavaScript setting of this site (first-party scripts only)")

// scriptURLsAllowed applies Options.ScriptURLAllowed to a request URL or
// to every URL of a response's redirect chain.
func scriptURLsAllowed(allow func(*url.URL) bool, urls ...*url.URL) bool {
	if allow == nil {
		return true
	}
	for _, u := range urls {
		if u != nil && !allow(u) {
			return false
		}
	}
	return true
}

// isBlockedClassicScriptMIME reports the MIME essences Chrome always
// blocks for classic scripts (image/*, audio/*, video/*, text/csv).
func isBlockedClassicScriptMIME(mime string) bool {
	return strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "audio/") ||
		strings.HasPrefix(mime, "video/") || mime == "text/csv"
}

// classicScriptMIMEBlocked mirrors engine/mimecheck.go scriptMIMEBlocked:
// image/*, audio/*, video/* and text/csv are always blocked; with
// X-Content-Type-Options: nosniff, any non-JavaScript MIME type is blocked.
func classicScriptMIMEBlocked(resp *netload.Response) (bool, string) {
	mime := ""
	if resp != nil && resp.Header != nil {
		vals := resp.Header.Values("Content-Type")
		empty := true
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				empty = false
				break
			}
		}
		if !empty {
			if mt, ok := netload.ExtractMIMEType(vals); ok {
				mime = strings.ToLower(mt.Essence())
			} else {
				mime = "invalid"
			}
		}
	}
	if isBlockedClassicScriptMIME(mime) {
		return true, mime
	}
	if resp != nil && resp.NoSniff && !secfetch.IsJavaScriptMIME(mime) {
		return true, mime
	}
	return false, mime
}

// blobClassicMIMEBlocked reports whether a blob's MIME type is blocked
// for a classic script.
func blobClassicMIMEBlocked(typ string) (bool, string) {
	if typ == "" {
		return false, ""
	}
	m, ok := netload.ParseMIMEType(typ)
	if !ok {
		return false, ""
	}
	mime := strings.ToLower(m.Essence())
	return isBlockedClassicScriptMIME(mime), mime
}

func (sc scriptFetchCtx) fetch(ctx context.Context, u *url.URL, module bool, cors CORSSetting) (*scriptFetch, error) {
	ld, org := sc.ld, sc.org
	if !scriptURLsAllowed(sc.allow, u) {
		return nil, errScriptRefused
	}
	if ld == nil {
		return nil, fmt.Errorf("no loader")
	}
	if strings.EqualFold(u.Scheme, "blob") {
		e := lookupBlobURLFor(u.String(), sc.blob)
		if e == nil {
			return nil, fmt.Errorf("blob URL not found")
		}
		if module {
			if m, ok := netload.ParseMIMEType(e.blob.typ); !ok || !secfetch.IsJavaScriptMIME(m.Essence()) {
				return nil, fmt.Errorf("Failed to load module script: The server responded with a non-JavaScript MIME type of %q.", e.blob.typ)
			}
		} else if blocked, mime := blobClassicMIMEBlocked(e.blob.typ); blocked {
			return nil, fmt.Errorf("Refused to execute script because its MIME type (%q) is not executable.", mime)
		}
		if err := checkIntegrity(sc.integrity, e.blob.data, true, u, sc.logErr); err != nil {
			sc.logErr(err.Error())
			return nil, err
		}
		text, err := netload.DecodeText(e.blob.data, "")
		return &scriptFetch{text: text, url: u.String()}, err
	}
	sr := secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.NoCORS, Origin: org,
		Initiator: sc.initiator, TopLevel: sc.top, InitiatorAddressSpace: sc.space, CrossSiteAncestor: sc.crossSite,
		Referrer: sc.referrer, ReferrerPolicy: sc.refPolicy, NoReferrer: sc.noReferrer || org.IsOpaque()}
	if module || cors != CORSNone {
		sr.Mode = secfetch.CORS
		if cors == CORSUseCredentials {
			sr.Credentials = secfetch.CredInclude
		}
	} else {
		sr.Credentials = secfetch.CredInclude
	}
	if sc.csp != nil {
		cspSecfetch(&sr, sc.csp, sc.cspBase, sc.w.cspPostReport) // each redirect, before it is followed
	}
	coiNoCORSRequest(sc.coep, &sr) // coi.go
	resp, err := secfetch.Fetch(ctx, ld, sr)
	if err != nil {
		return nil, err
	}
	if err := coiCheckResponse(sc.coep, org, sr, resp, sc.coiReport); err != nil {
		return nil, err // CORP / COEP (coi.go)
	}
	if !scriptURLsAllowed(sc.allow, resp.URLList...) || !scriptURLsAllowed(sc.allow, resp.URL) {
		return nil, errScriptRefused // redirected to a refused site
	}
	if sc.csp != nil {
		r := cspCheckHops(sc.csp, sc.cspBase, resp.URLList) // silent: the hook reported
		if !r.Allowed {
			return nil, errCSPBlocked
		}
	}
	if !resp.OK() {
		return nil, fmt.Errorf("%s: HTTP %d", redactForConsole(u), resp.Status)
	}
	if module {
		if !secfetch.ScriptMIMEOK(resp.Response) {
			return nil, fmt.Errorf("Failed to load module script: Expected a JavaScript module script but the server responded with a MIME type of %q. Strict MIME type checking is enforced for module scripts per HTML spec.", resp.Header.Get("Content-Type"))
		}
	} else if blocked, mime := classicScriptMIMEBlocked(resp.Response); blocked {
		return nil, fmt.Errorf("Refused to execute script because its MIME type (%q) is not executable.", mime)
	}
	if err := checkIntegrity(sc.integrity, resp.Body, resp.Tainting != secfetch.Opaque, resp.URL, sc.logErr); err != nil {
		sc.logErr(err.Error())
		return nil, err
	}
	text, err := netload.DecodeText(resp.Body, resp.Charset)
	if err != nil {
		text = netload.DecodeUTF8(resp.Body)
	}
	sf := &scriptFetch{text: text, url: resp.URL.String(), muted: resp.Tainting == secfetch.Opaque}
	if sf.muted {
		// HTML "create a classic script": a muted script is named by its
		// request URL, so that stack traces do not reveal where a
		// cross-origin redirect led
		sf.url = u.String()
	}
	return sf, nil
}

// errModuleFetch is the only error a failed module fetch exposes to
// script (import() rejection, module graph failures).
var errModuleFetch = errors.New("network error")

func redactForConsole(u *url.URL) string {
	c := *u
	c.User = nil
	c.RawQuery, c.ForceQuery = "", false
	return c.String()
}

// loadModuleSource implements moduleLoader.LoadModule: static imports,
// dynamic import() and import-map targets are fetched in CORS mode with
// the strict MIME type check.
func (w *Window) loadModuleSource(u string) (string, error) {
	pu, err := netload.ParseURL(u)
	if err != nil {
		return "", err
	}
	pu = w.cspUpgrade(pu)
	// CSP script-src-elem with the importer's nonce and parser metadata
	// (csp.go), also for a module the graph prefetch got (its check
	// reported nothing)
	if !w.cspAllowsModule(pu, true) {
		w.mods.drop(u)
		return "", errModuleFetch
	}
	if w.wk != nil && w.wk.sw != nil {
		// Service worker modules must be fetched and recorded through the
		// version's script resource map (no network loads after install).
		src, _, err := w.swScriptResource(pu.String(), true)
		if err != nil {
			w.consoleOut("error", "Failed to load module script "+redactForConsole(pu)+": "+err.Error())
			return "", errModuleFetch
		}
		return src, nil
	}
	if text, err, ok := w.takeModule(u); ok {
		// fetched ahead with the graph (modulegraph.go)
		if err != nil {
			if err != errModuleFetch {
				w.consoleOut("error", "Failed to load module script "+redactForConsole(pu)+": "+err.Error())
			}
			return "", errModuleFetch
		}
		return text, nil
	}
	if !w.freezeGate() { // a worker of a page in the back/forward cache
		return "", errWorkerTerminated
	}
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	// the fetch runs on its own goroutine while this one, which blocks
	// the event loop, watches for an interrupt of the importing script
	// (Stop, page close, the time limit: hostinterrupt.go)
	type result struct {
		sf  *scriptFetch
		err error
	}
	ch := make(chan result, 1)
	fetch := w.scriptFetcher(pu, true, CORSAnonymous)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- result{nil, fmt.Errorf("internal error: %v", r)}
			}
		}()
		sf, err := fetch(ctx)
		ch <- result{sf, err}
	}()
	r, ok := awaitInterruptible(w, ch, cancel)
	if !ok {
		return "", errModuleFetch
	}
	sf, err := r.sf, r.err
	if err != nil {
		// the rejection reaching script is a generic network error: the
		// detail (CORS header values, redirect targets, status, MIME
		// type) describes a response script may not read; it goes to the
		// console only
		w.consoleOut("error", "Failed to load module script "+redactForConsole(pu)+": "+err.Error())
		return "", errModuleFetch
	}
	return sf.text, nil
}

// ---------------------------------------------------------------------------
// Muted errors

// ExecuteClassicScript runs a classic script like ExecuteScript. If muted
// (a cross-origin script fetched without CORS), errors it throws, including
// errors thrown later by functions it defined, are reported to
// window.onerror as "Script error." without location or error object.
func (w *Window) ExecuteClassicScript(el *dom.Node, src, url string, muted bool) {
	if muted {
		w.muteScriptURL(url)
	}
	w.ExecuteScript(el, src, url)
}

func (w *Window) muteScriptURL(url string) {
	f := w.frames()
	if f.muted == nil {
		f.muted = map[string]bool{}
	}
	if len(f.muted) < 10000 {
		f.muted[url] = true
	} else {
		// Fail closed once the table is full so cross-origin errors cannot
		// bypass muting by filling the map first.
		f.muteOverflow = true
	}
}

// mutedScript reports whether errors located in the script at file are
// muted.
func (w *Window) mutedScript(file string) bool {
	if file == "" || w.fr == nil {
		return false
	}
	if w.fr.muted[file] {
		return true
	}
	if !w.fr.muteOverflow {
		return false
	}
	// Overflow fallback: mute unless file is a same-origin tuple URL.
	org := w.effOrigin()
	if org.IsOpaque() {
		return true
	}
	u, err := netload.ParseURL(file)
	if err != nil {
		return true
	}
	return !origin.SameOriginURL(org, u)
}

// ---------------------------------------------------------------------------
// URL rewriting (history.pushState/replaceState)

// CanRewriteURL implements HTML "can have its URL rewritten": a document
// whose URL is doc may change it to target without navigating.
func CanRewriteURL(doc, target *url.URL) bool {
	if doc == nil || target == nil {
		return false
	}
	if !strings.EqualFold(doc.Scheme, target.Scheme) || doc.User.String() != target.User.String() ||
		!strings.EqualFold(doc.Host, target.Host) {
		return false
	}
	switch strings.ToLower(doc.Scheme) {
	case "http", "https":
		return true
	case "file":
		// only the path, query and fragment may differ
		return true
	}
	// other schemes (data:, about:, blob:): only the fragment may change
	a, b := *doc, *target
	a.Fragment, a.RawFragment, b.Fragment, b.RawFragment = "", "", "", ""
	return a.String() == b.String()
}

// canRewrite checks a pushState/replaceState URL for this window: the URL
// must be rewritable from the document URL, and a document with an
// opaque effective origin (sandboxed, data:, file:) may only change the fragment.
func (w *Window) canRewrite(target *url.URL) bool {
	cur := w.docURL()
	if !CanRewriteURL(cur, target) {
		return false
	}
	if w.effOrigin().IsOpaque() {
		a, b := *cur, *target
		a.Fragment, a.RawFragment, b.Fragment, b.RawFragment = "", "", "", ""
		return a.String() == b.String()
	}
	return true
}

// navigateTarget navigates the browsing context named target (form
// submission target) for this document; "" and "_self" navigate this
// window.
func (w *Window) navigateTarget(u *url.URL, target string) {
	t := strings.TrimSpace(target)
	if tn, ok := w.host.(TargetNavigator); ok && t != "" && !strings.EqualFold(t, "_self") && !strings.EqualFold(u.Scheme, "javascript") {
		tn.NavigateTarget(u.String(), t, false)
		return
	}
	w.navigate(u, false)
}

// Name returns the browsing context name (window.name), used by the host
// to resolve link and form targets.
func (w *Window) Name() string { return w.targetName() }
