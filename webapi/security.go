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
	v, ok := el.GetAttribute("crossorigin")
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
	sc := scriptFetchCtx{ld: w.host.Loader(), org: w.effOrigin(), initiator: w.docURL(), top: w.topDocURL(), space: w.addrSpace()}
	return func(ctx context.Context) (*scriptFetch, error) { return sc.fetch(ctx, u, module, cors) }
}

// scriptFetchCtx is the window state a script fetch uses.
type scriptFetchCtx struct {
	ld             *netload.Loader
	org            origin.Origin
	initiator, top *url.URL
	space          netload.AddressSpace
}

func (sc scriptFetchCtx) fetch(ctx context.Context, u *url.URL, module bool, cors CORSSetting) (*scriptFetch, error) {
	ld, org := sc.ld, sc.org
	if ld == nil {
		return nil, fmt.Errorf("no loader")
	}
	if strings.EqualFold(u.Scheme, "blob") {
		e := lookupBlobURL(u.String())
		if e == nil || e.key != org.Key() {
			return nil, fmt.Errorf("blob URL not found")
		}
		if module {
			if m, ok := netload.ParseMIMEType(e.blob.typ); !ok || !secfetch.IsJavaScriptMIME(m.Essence()) {
				return nil, fmt.Errorf("Failed to load module script: The server responded with a non-JavaScript MIME type of %q.", e.blob.typ)
			}
		}
		text, err := netload.DecodeText(e.blob.data, "")
		return &scriptFetch{text: text, url: u.String()}, err
	}
	sr := secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.NoCORS, Origin: org,
		Initiator: sc.initiator, TopLevel: sc.top, InitiatorAddressSpace: sc.space}
	if module || cors != CORSNone {
		sr.Mode = secfetch.CORS
		if cors == CORSUseCredentials {
			sr.Credentials = secfetch.CredInclude
		}
	} else {
		sr.Credentials = secfetch.CredInclude
	}
	resp, err := secfetch.Fetch(ctx, ld, sr)
	if err != nil {
		return nil, err
	}
	if !resp.OK() {
		return nil, fmt.Errorf("%s: HTTP %d", redactForConsole(u), resp.Status)
	}
	if module && !secfetch.ScriptMIMEOK(resp.Response) {
		return nil, fmt.Errorf("Failed to load module script: Expected a JavaScript module script but the server responded with a MIME type of %q. Strict MIME type checking is enforced for module scripts per HTML spec.", resp.Header.Get("Content-Type"))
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
	}
}

// mutedScript reports whether errors located in the script at file are
// muted.
func (w *Window) mutedScript(file string) bool {
	return file != "" && w.fr != nil && w.fr.muted[file]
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
// opaque effective origin (sandboxed, data:) may only change the fragment.
func (w *Window) canRewrite(target *url.URL) bool {
	cur := w.docURL()
	if !CanRewriteURL(cur, target) {
		return false
	}
	if w.effOrigin().IsOpaque() && origin.HasTupleOrigin(cur.Scheme) {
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
