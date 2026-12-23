package engine

import (
	"context"
	"errors"
	"net/url"
	"runtime"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
	"browser/webapi"
)

const (
	blockingScriptTimeout = 30 * time.Second
	sheetBlockTimeout     = 10 * time.Second
	maxPreloads           = 256
)

type pendingScript struct {
	el     *dom.Node
	fut    *future // nil for inline
	src    string  // inline source
	url    string
	module bool
	done   bool
	prov   *fetchProv // CORS-mode fetch (modules, crossorigin); nil: no-cors
	// external classic scripts: compiled on the fetch goroutine
	// (precompileAfter); written before fut completes
	pre      *js.PrecompiledScript
	preSrc   string // the decoded text pre was compiled from
	preLabel string // the encoding label it was decoded with
	// module graph fetching (modgraph.go)
	graph     int
	graphWait []func()
}

// preloadKey identifies a speculative fetch: a preload is reused only by
// a fetch of the same URL for the same destination (Sec-Fetch-Dest, MIME
// checks), so a stylesheet preload never becomes a script.
type preloadKey struct {
	dest netload.Destination
	url  string
}

// fetchSub fetches a subresource of the document, counting it against the
// per-document caps. Preloaded fetches are reused.
func (ds *docState) fetchSub(u *url.URL, dest netload.Destination) *future {
	return ds.fetchSubPrio(u, dest, prioFor(dest))
}

// fetchSubPrio is fetchSub with a scheduling priority (fetch.go); a
// reused preload keeps the priority it was started with.
func (ds *docState) fetchSubPrio(u *url.URL, dest netload.Destination, prio int) *future {
	key := u.String()
	pk := preloadKey{dest, preloadKeyURL(u)}
	if f, ok := ds.preloads[pk]; ok {
		delete(ds.preloads, pk)
		ds.untrackPreload(f)
		return f
	}
	if ds.resCount >= maxResourcesPerDoc || ds.resBytes >= maxBytesPerDoc {
		f := newFuture(key)
		f.resolve(nil, errResourceLimit)
		return f
	}
	if err := subresourceAllowed(ds.policyURL(), u); err != nil {
		f := newFuture(key)
		f.resolve(nil, err)
		ds.p.console("error", err.Error()+": "+redactURL(u))
		return f
	}
	ds.resCount++
	return ds.trackRes(ds.p.fetch.startObservedPrio(ds.ctx, ds.subRequest(u, dest), prio, ds.mixedContentObserver(u, dest)), dest, false)
}

// subRequest is the netload request of a subresource of the document.
// TopLevel lets netload apply the mixed content rules of the top-level
// document to about:blank/srcdoc frames, whose own URL is not https.
func (ds *docState) subRequest(u *url.URL, dest netload.Destination) netload.Request {
	return netload.Request{URL: u, Dest: dest, Initiator: ds.url, TopLevel: ds.top().url, InitiatorAddressSpace: ds.addrSpace}
}

// mixedContentObserver returns a fetch observer that logs a console
// warning when netload blocked the request as mixed content (runs on a
// worker goroutine; the message is posted to the loop).
func (ds *docState) mixedContentObserver(u *url.URL, dest netload.Destination) func(error) {
	docURL := ds.url.String()
	if aboutName(ds.url) == "blank" || aboutName(ds.url) == "srcdoc" {
		docURL = ds.top().url.String()
	}
	return func(err error) {
		if !errors.Is(err, netload.ErrMixedContent) {
			return
		}
		ds.post("networking", func() { ds.warnMixedContent(docURL, u, dest) })
	}
}

func (ds *docState) warnMixedContent(docURL string, u *url.URL, dest netload.Destination) {
	ds.p.console("warn", "Mixed Content: The page at '"+redactRaw(docURL)+"' was loaded over HTTPS, but requested an insecure "+
		mixedDestName(dest)+" '"+redactURL(u)+"'. This request has been blocked; the content must be served over HTTPS.")
}

func mixedDestName(d netload.Destination) string {
	switch d {
	case netload.DestScript:
		return "script"
	case netload.DestStyle:
		return "stylesheet"
	case netload.DestFont:
		return "font"
	case netload.DestIframe:
		return "frame"
	case netload.DestImage:
		return "image"
	}
	return "resource"
}

// accountBytes adds a response's size to the document's total.
func (ds *docState) accountBytes(r *netload.Response) {
	if r != nil {
		ds.resBytes += int64(len(r.Body))
	}
}

// startPreload starts a speculative fetch unless one is already running
// for the same key. It is subject to the per-document caps like the
// consumer's fetch; refPolicy is the request's referrer policy ("" for
// the default).
func (ds *docState) startPreload(u *url.URL, dest netload.Destination, cors webapi.CORSSetting, prio int, refPolicy string) bool {
	if ds.resCount >= maxResourcesPerDoc || ds.resBytes >= maxBytesPerDoc {
		return false
	}
	if dest == netload.DestImage && ds.imagesBlocked() {
		return false // the user turned images off (sitesettings.go)
	}
	key := preloadKey{dest, preloadKeyURL(u)}
	if cors != webapi.CORSNone {
		ck := corsPreloadKey{key, corsCred(cors)}
		if _, ok := ds.corsPreloads[ck]; ok {
			return false
		}
		if ds.corsPreloads == nil {
			ds.corsPreloads = map[corsPreloadKey]*corsPreload{}
		}
		pre := &corsPreload{prov: &fetchProv{}}
		pre.fut = ds.fetchCORSPolicy(u, dest, cors, pre.prov, prio, refPolicy)
		if dest == netload.DestScript {
			ds.compileWhenFetched(pre.fut)
		}
		ds.corsPreloads[ck] = pre
		ds.trackPreload(pre.fut, func() {
			if ds.corsPreloads[ck] == pre {
				delete(ds.corsPreloads, ck)
			}
		})
		return true
	}
	if _, ok := ds.preloads[key]; ok {
		return false
	}
	ds.resCount++
	req := ds.subRequest(u, dest)
	req.ReferrerPolicy = refPolicy
	f := ds.trackRes(ds.p.fetch.startObservedPrio(ds.ctx, req, prio, ds.mixedContentObserver(u, dest)), dest, false)
	if dest == netload.DestScript {
		ds.compileWhenFetched(f)
	}
	ds.preloads[key] = f
	ds.trackPreload(f, func() {
		if ds.preloads[key] == f {
			delete(ds.preloads, key)
		}
	})
	return true
}

// corsPreloadKey identifies a CORS-mode speculative fetch: it is reused
// only by a CORS fetch of the same URL, destination and credentials mode.
type corsPreloadKey struct {
	preloadKey
	cors webapi.CORSSetting
}

type corsPreload struct {
	fut  *future
	prov *fetchProv // written by the worker before fut resolves
}

// takeCORSPreload returns the preloaded fetch for a CORS fetch, or nil.
// Its provenance is copied to prov before the returned future resolves.
func (ds *docState) takeCORSPreload(u *url.URL, dest netload.Destination, cors webapi.CORSSetting, prov *fetchProv) *future {
	ck := corsPreloadKey{preloadKey{dest, preloadKeyURL(u)}, corsCred(cors)}
	pre, ok := ds.corsPreloads[ck]
	if !ok {
		return nil
	}
	delete(ds.corsPreloads, ck)
	ds.untrackPreload(pre.fut)
	out := newFuture(pre.fut.url)
	out.early = pre.fut.early
	go func() {
		<-pre.fut.done // the fetcher resolves it, also when ds.ctx ends
		if prov != nil {
			prov.tainting = pre.prov.tainting
		}
		out.resolve(pre.fut.resp, pre.fut.err)
	}()
	return out
}

// corsCred maps a CORS setting to the credentials mode fetchCORS uses
// for it (anything but use-credentials is same-origin).
func corsCred(c webapi.CORSSetting) webapi.CORSSetting {
	if c == webapi.CORSUseCredentials {
		return c
	}
	return webapi.CORSAnonymous
}

func hasToken(s, tok string) bool {
	for _, f := range strings.Fields(s) {
		if f == tok {
			return true
		}
	}
	return false
}

func isJSType(t string) bool {
	t = strings.ToLower(strings.TrimSpace(t))
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch t {
	case "", "text/javascript", "application/javascript", "application/ecmascript", "application/x-ecmascript",
		"application/x-javascript", "text/ecmascript", "text/javascript1.0", "text/javascript1.1",
		"text/javascript1.2", "text/javascript1.3", "text/javascript1.4", "text/javascript1.5",
		"text/jscript", "text/livescript", "text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

// importMapper is implemented by script windows that support import maps.
type importMapper interface {
	AddImportMap(src string, base *url.URL) error
}

// scriptKind returns "classic", "module", "importmap" or "" (not
// executable).
func scriptKind(el *dom.Node) string {
	if t, ok := el.GetAttribute("type"); ok {
		tt := strings.ToLower(strings.TrimSpace(t))
		if tt == "module" {
			return "module"
		}
		if tt == "importmap" {
			return "importmap"
		}
		if tt == "" || isJSType(tt) {
			return "classic"
		}
		return ""
	}
	if l, ok := el.GetAttribute("language"); ok && strings.TrimSpace(l) != "" {
		if isJSType("text/" + l) {
			return "classic"
		}
		return ""
	}
	return "classic"
}

// onScript is the parser's callback for a </script> end tag.
func (ds *docState) onScript(el *dom.Node) {
	if ds.unloaded || ds.aborted {
		return
	}
	ds.prepareScript(el, true)
}

// prepareScript implements "prepare the script element".
func (ds *docState) prepareScript(el *dom.Node, parserInserted bool) {
	if el.ScriptAlreadyStarted() || !el.IsConnected() || ds.unloaded {
		return
	}
	if el.Namespace == dom.NamespaceSVG {
		if src, ok := el.GetAttribute("href"); !ok || src == "" {
			if ds.scripting {
				el.SetScriptAlreadyStarted(true)
				ds.runScript(el, el.TextContent(), ds.url.String(), false)
			}
		}
		return
	}
	srcAttr, hasSrc := el.GetAttribute("src")
	if !hasSrc && el.TextContent() == "" {
		return // wait for children (dynamic scripts)
	}
	kind := scriptKind(el)
	if kind == "" {
		return
	}
	if !ds.scripting {
		el.SetScriptAlreadyStarted(true)
		if kind != "importmap" {
			ds.noteBlockedScript(el) // sitesettings.go: the toolbar's count
		}
		return
	}
	if kind == "classic" && el.HasAttribute("nomodule") {
		el.SetScriptAlreadyStarted(true)
		return
	}
	el.SetScriptAlreadyStarted(true)
	if kind == "importmap" {
		// inline only; external import maps are not supported by browsers
		if im, ok := ds.win.(importMapper); ok && !hasSrc {
			im.AddImportMap(el.TextContent(), ds.baseURL())
		} else if hasSrc {
			ds.post("dom-manipulation", func() { ds.fireSimple(el, "error") })
		}
		return
	}
	async := el.HasAttribute("async")
	deferAttr := el.HasAttribute("defer")
	module := kind == "module"

	if !hasSrc {
		src := el.TextContent()
		switch {
		case module && parserInserted && !async:
			ps := &pendingScript{el: el, src: src, url: ds.url.String(), module: true}
			ds.startModuleGraph(ps)
			ds.deferred = append(ds.deferred, ps)
		case module:
			ds.asyncCount++
			ps := &pendingScript{el: el, src: src, url: ds.url.String(), module: true}
			ds.startModuleGraph(ps)
			ds.post("dom-manipulation", func() {
				ds.whenModuleReady(ps, func() {
					ds.asyncCount--
					ds.runScript(el, src, ds.url.String(), true)
					ds.checkLoad()
				})
			})
		default:
			if parserInserted {
				ds.waitForSheets()
			}
			ds.runScript(el, src, ds.url.String(), false)
		}
		return
	}
	srcAttr = strings.TrimSpace(srcAttr)
	u, err := netload.ResolveEncoding(ds.baseURL(), srcAttr, ds.doc.CharacterSet)
	if srcAttr == "" || err != nil {
		ds.post("dom-manipulation", func() { ds.fireSimple(el, "error") })
		return
	}
	// module scripts and <script crossorigin> are fetched in CORS mode
	// (modules default to anonymous); classic scripts use no-cors and are
	// muted when cross-origin
	// priority: parser-blocking scripts high, deferred and module
	// scripts (DOMContentLoaded waits for them) medium, async and
	// script-inserted ones low, as in Chrome; fetchpriority adjusts
	prio := prioHigh
	switch {
	case async || !parserInserted:
		prio = prioLow
	case deferAttr || module:
		prio = prioMedium
	}
	fp, _ := el.GetAttribute("fetchpriority")
	prio = adjustPrio(prio, fp)
	var fut *future
	var prov *fetchProv
	if cors := webapi.CrossOriginSetting(el); module || cors != webapi.CORSNone {
		prov = &fetchProv{}
		fut = ds.fetchCORSPrio(u, netload.DestScript, cors, prov, prio)
	} else {
		fut = ds.fetchSubPrio(u, netload.DestScript, prio)
	}
	ps := &pendingScript{el: el, fut: fut, url: u.String(), module: module, prov: prov}
	if !module {
		ps.fut = ds.precompileAfter(ps, fut)
		fut = ps.fut
	}
	switch {
	case parserInserted && !async && (deferAttr || module):
		ds.deferred = append(ds.deferred, ps)
		if module {
			// the graph is fetched as soon as the script itself is in,
			// not when its turn to run comes (modgraph.go)
			ds.onDone(fut, "networking", func() { ds.startModuleGraph(ps) })
		}
	case parserInserted && !async:
		// parser-blocking: wait synchronously
		ok := ds.waitBlocking(fut, blockingScriptTimeout) // interruptible inside document.write (blockwait.go)
		if !ok {
			return
		}
		ds.waitForSheets()
		ds.execFetched(ps)
	default:
		ds.asyncCount++
		ds.onDone(fut, "networking", func() {
			ds.whenModuleReady(ps, func() {
				ds.asyncCount--
				ds.execFetched(ps)
				ds.checkLoad()
			})
		})
	}
}

// execFetched runs a fetched external script and fires load/error.
func (ds *docState) execFetched(ps *pendingScript) {
	if ps.done {
		return
	}
	ps.done = true
	resp, err := ps.fut.resp, ps.fut.err
	if err != nil || resp == nil || !resp.OK() {
		if err != nil && err != errResourceLimit {
			ds.p.console("warn", "failed to load script "+ps.url+": "+err.Error())
		}
		ds.fireSimple(ps.el, "error")
		return
	}
	ds.accountBytes(resp)
	if ps.module && !secfetch.ScriptMIMEOK(resp) {
		// strict MIME type checking for module scripts
		ds.p.console("error", "Failed to load module script "+redactURL(resp.URL)+": the server responded with a non-JavaScript MIME type of \""+resp.Header.Get("Content-Type")+"\"")
		ds.fireSimple(ps.el, "error")
		return
	}
	if !ps.module {
		// classic scripts (mimecheck.go): image/audio/video/text/csv
		// never run; with nosniff only JavaScript MIME types run
		if blocked, mime := scriptMIMEBlocked(resp); blocked {
			ds.p.console("error", "Refused to execute script from '"+redactURL(resp.URL)+"' because its MIME type ('"+mime+"') is not executable, and strict MIME type checking is enabled.")
			ds.fireSimple(ps.el, "error")
			return
		}
	}
	label := resp.Charset
	if label == "" && !ps.module {
		label = ds.doc.CharacterSet // classic scripts fall back to the document's encoding
	}
	var src string
	pre := ps.pre
	if pre != nil && ps.preLabel == label {
		src = ps.preSrc
	} else {
		pre = nil
		var derr error
		src, derr = netload.DecodeText(resp.Body, label)
		if derr != nil {
			src = netload.DecodeUTF8(resp.Body)
		}
	}
	muted := false
	if !ps.module {
		if ps.prov != nil {
			muted = ps.prov.tainting == secfetch.Opaque
		} else {
			muted = !ds.noCORSClean(resp)
		}
	}
	name := resp.URL.String()
	if muted && ps.url != name {
		// HTML "create a classic script": a muted script is known to page
		// script by its request URL (stack traces, Error.captureStackTrace
		// and error positions would otherwise reveal where a cross-origin
		// redirect led); its import() base is about:blank (webapi). The
		// off-loop compilation used the response URL: compile again.
		name, pre = ps.url, nil
	}
	ds.runScriptWith(ps.el, src, name, ps.module, muted, pre)
	ds.fireSimple(ps.el, "load")
}

// precompileAfter returns a future that completes like fut once the
// classic script ps it fetches was decoded and compiled on a worker
// goroutine (into ps.pre), so the event loop only runs it, still in the
// order the HTML spec gives. The compiled code does not depend on the
// page (js.PrecompileScript needs no runtime); it uses the document's
// code cache partition, and the window adopts a copy of it. The encoding
// is decided as execFetched decides it (with the document's encoding when
// the fetch starts; execFetched decodes again if that changed). A
// preloaded script whose compile started when its preload completed
// (compileWhenFetched) uses that result.
func (ds *docState) precompileAfter(ps *pendingScript, fut *future) *future {
	if e := fut.early; e != nil && e.part == ds.ccPart {
		out := newFuture(fut.url)
		ctx := ds.ctx
		go func() {
			for _, ch := range []chan struct{}{fut.done, e.done} {
				select {
				case <-ch:
				case <-ctx.Done():
					out.resolve(nil, ctx.Err())
					return
				}
			}
			if e.pre != nil && e.resp == fut.resp {
				ps.pre, ps.preSrc, ps.preLabel = e.pre, e.src, e.label
				if h := earlyCompileUsed; h != nil {
					h(fut.url)
				}
			}
			out.resolve(fut.resp, fut.err)
		}()
		return out
	}
	env := ds.doc.CharacterSet
	part := ds.ccPart
	ctx := ds.ctx
	return ds.decodeAfter(fut, func(f *future) {
		if pre, src, label := compileClassic(ctx, f.resp, f.err, env, part); pre != nil {
			ps.pre, ps.preSrc, ps.preLabel = pre, src, label
		}
	})
}

// earlyCompileUsed, if set (tests), is called when a script uses the
// compile its preload started.
var earlyCompileUsed func(url string)

// earlyCompile is the off-loop compile of a preloaded classic script,
// started when the preload's fetch completes (before the <script> that
// will use it is parsed).
type earlyCompile struct {
	done  chan struct{}
	part  string // code cache partition it was compiled for
	resp  *netload.Response
	pre   *js.PrecompiledScript // nil: not compiled (failed fetch, MIME, panic)
	src   string
	label string
}

// compileWhenFetched starts compiling the classic script that fut
// preloads as soon as the fetch completes. precompileAfter picks the
// result up when the consuming <script> comes, in the same document
// (same code cache partition, checked).
func (ds *docState) compileWhenFetched(fut *future) {
	if !ds.scripting || ds.preloadNoCompile || fut == nil || fut.early != nil {
		return
	}
	e := &earlyCompile{done: make(chan struct{}), part: ds.ccPart}
	fut.early = e
	env := ds.doc.CharacterSet
	ctx := ds.ctx
	go func() {
		defer close(e.done)
		select {
		case <-fut.done:
		case <-ctx.Done():
			return
		}
		e.resp = fut.resp
		e.pre, e.src, e.label = compileClassic(ctx, fut.resp, fut.err, env, e.part)
	}()
}

// compileClassic decodes and compiles a fetched classic script off the
// loop (bounded by precompileSem); nil if the response is no runnable
// script or compiling failed.
func compileClassic(ctx context.Context, resp *netload.Response, err error, env, part string) (pre *js.PrecompiledScript, src, label string) {
	if err != nil || resp == nil || !resp.OK() || resp.URL == nil {
		return nil, "", ""
	}
	if blocked, _ := scriptMIMEBlocked(resp); blocked {
		return nil, "", ""
	}
	select {
	case precompileSem <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ""
	}
	defer func() {
		<-precompileSem
		if recover() != nil {
			pre = nil // execFetched decodes and compiles it on the loop
		}
	}()
	label = resp.Charset
	if label == "" {
		label = env
	}
	src, derr := netload.DecodeText(resp.Body, label)
	if derr != nil {
		src = netload.DecodeUTF8(resp.Body)
	}
	pre = js.PrecompileScript(resp.URL.String(), src, js.PrecompileOptions{
		CodeCachePartition: part,
		Interrupt:          func() bool { return ctx.Err() != nil },
	})
	return pre, src, label
}

// precompileSem bounds the scripts being compiled off the loop at once,
// process-wide (each holds its syntax tree while compiling).
var precompileSem = make(chan struct{}, max(2, min(runtime.GOMAXPROCS(0), 16)))

// runScript executes JS. Nested executions (a script inserting an inline
// script) skip the microtask checkpoint, as the spec requires.
func (ds *docState) runScript(el *dom.Node, src, url string, module bool) {
	ds.runScriptMuted(el, src, url, module, false)
}

// mutedRunner is implemented by script windows that support muted errors
// (webapi.Window.ExecuteClassicScript).
type mutedRunner interface {
	ExecuteClassicScript(el *dom.Node, src, url string, muted bool)
}

// runScriptMuted is runScript for a classic script whose errors are muted
// (a cross-origin script fetched without CORS: window.onerror sees only
// "Script error.").
func (ds *docState) runScriptMuted(el *dom.Node, src, url string, module, muted bool) {
	ds.runScriptWith(el, src, url, module, muted, nil)
}

// precompiledRunner is implemented by script windows that run scripts
// compiled off the loop (webapi.Window.ExecutePrecompiled).
type precompiledRunner interface {
	ExecutePrecompiled(el *dom.Node, p *js.PrecompiledScript, url string, muted bool)
}

// runScriptWith is runScriptMuted for a classic script that may have
// been compiled already (pre, compiled from src as url).
func (ds *docState) runScriptWith(el *dom.Node, src, url string, module, muted bool, pre *js.PrecompiledScript) {
	if ds.unloaded || !ds.scripting {
		return
	}
	if ds.scriptDepth > 32 {
		return
	}
	wasParsing := ds.parsing
	ds.parsing = false
	ds.scriptDepth++
	ds.p.safely("script", func() {
		if pr, ok := ds.win.(precompiledRunner); ok && pre != nil && !module {
			pr.ExecutePrecompiled(el, pre, url, muted)
		} else if mr, ok := ds.win.(mutedRunner); ok && muted && !module {
			mr.ExecuteClassicScript(el, src, url, true)
		} else if module {
			ds.win.ExecuteModule(el, src, url)
		} else {
			ds.win.ExecuteScript(el, src, url)
		}
	})
	ds.scriptDepth--
	ds.parsing = wasParsing
	if ds.scriptDepth == 0 && !ds.unloaded {
		ds.checkpoint()
	}
	ds.p.dirty = true
}

// fireSimple fires a non-bubbling trusted event at el.
func (ds *docState) fireSimple(el *dom.Node, typ string) {
	if el == nil || ds.unloaded {
		return
	}
	ev := dom.NewEvent(typ, false, false)
	ev.IsTrusted = true
	ds.win.DispatchEvent(el, ev)
}

// runDeferred executes deferred scripts in order, waiting for each fetch
// without blocking the loop, then fires DOMContentLoaded.
func (ds *docState) runDeferred() {
	for len(ds.deferred) > 0 {
		if ds.unloaded {
			return
		}
		ps := ds.deferred[0]
		if ps.fut != nil && !ps.fut.ready() {
			ds.onDone(ps.fut, "networking", ds.runDeferred)
			return
		}
		if ps.module {
			ds.startModuleGraph(ps)
			if ps.graph == graphPending {
				ps.graphWait = append(ps.graphWait, ds.runDeferred)
				return
			}
		}
		ds.deferred = ds.deferred[1:]
		if ps.fut == nil {
			ds.runScript(ps.el, ps.src, ps.url, ps.module)
		} else {
			ds.execFetched(ps)
		}
	}
	ds.afterDeferred()
}

// waitForSheets blocks until pending script-blocking stylesheets are
// applied (bounded).
func (ds *docState) waitForSheets() {
	deadline := time.Now().Add(sheetBlockTimeout)
	for _, sl := range ds.sheets {
		if sl.applied || sl.fut == nil || !sl.scriptBlock {
			continue
		}
		d := time.Until(deadline)
		if d <= 0 {
			return
		}
		if ds.waitBlocking(sl.fut, d) {
			ds.applySheet(sl)
		}
	}
}

// documentWrite implements document.write for the webapi binding. It
// returns false if the write was ignored.
func (ds *docState) documentWrite(s string) bool {
	if ds.unloaded {
		return false
	}
	if ds.parser != nil && !ds.parseDone && ds.parser.InsertionPoint() {
		was := ds.parsing
		ds.parsing = true
		ok := false
		ds.p.safely("document.write", func() { ok = ds.parser.DocumentWrite(s) })
		ds.parsing = was
		return ok
	}
	if !ds.parseDone {
		// write from an async script or timer during loading: ignored
		// (would blow away the document).
		return false
	}
	// document.open() semantics on a loaded document: replace content.
	ds.documentOpen()
	ds.parser.Write(s)
	ds.flushOpenStyles()
	return true
}

// documentOpen clears the document and starts a new script-created
// parser (document.open()).
func (ds *docState) documentOpen() {
	if ds.parser != nil && !ds.parseDone {
		return
	}
	for c := ds.doc.FirstChild; c != nil; {
		next := c.NextSibling
		ds.doc.RemoveChild(c)
		c = next
	}
	ds.parser = nil
	ds.p.safely("document.open", func() {
		ds.parser = newScriptParser(ds)
	})
	ds.setParser()
	ds.parseDone = false
	ds.parsing = true
	ds.scriptParser = true
	ds.parseSrc, ds.parsePos = "", 0
}

// scriptParserClosed runs part of "the end" for a parser created by
// document.open() on a loaded document, after document.close(): in a
// frame, a task fires the frame element's load event (WPT html5lib_write
// relies on it). The load event at the window itself is not fired again:
// document.open() would first have to erase the window's event handlers
// (webapi does not), else an onload that reopens its document loops.
// Before the initial load the normal load path fires these events.
func (ds *docState) scriptParserClosed() {
	if ds.unloaded || !ds.loadFired || ds.parent == nil {
		return
	}
	ds.post("dom manipulation", func() {
		if ds.unloaded || ds.parent == nil {
			return
		}
		ds.parent.frameLoaded(ds)
	})
}

// documentClose implements document.close().
func (ds *docState) documentClose() {
	if ds.parser == nil || ds.parseDone || !ds.scriptParser {
		return
	}
	ds.p.safely("document.close", func() { ds.parser.Close() })
	ds.parseDone = true
	ds.parsing = false
	ds.flushOpenStyles()
}
