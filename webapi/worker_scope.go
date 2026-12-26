package webapi

// Dedicated workers, worker side: the worker's goroutine, event loop,
// Host, script loading and DedicatedWorkerGlobalScope.
//
// A worker global is a *Window without a document (w.wk != nil). It
// reuses the window's binding definitions for everything workers share
// with windows: events, DOMException, AbortController, timers,
// queueMicrotask, atob/btoa, structuredClone, reportError, console,
// performance, crypto, URL, encoding, Blob/File/FileReader, FormData,
// Headers/Request/Response/fetch, XMLHttpRequest, WebSocket, messaging,
// OffscreenCanvas/ImageData/ImageBitmap and the newer APIs of
// installExtAPIs that make sense off the main thread (streams,
// crypto.subtle). Installers that add WindowOrWorkerGlobalScope members
// to the "Window" class (fetch) find the WorkerGlobalScope class under
// that name in a worker realm.

import (
	"context"
	"fmt"
	"image"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/gfx/text"
	"browser/internal/coi"
	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/js"
	"browser/layout"
	"browser/netload"
	"browser/style"
)

// workerScope is the state of a worker global (worker goroutine only,
// except h).
type workerScope struct {
	w           *Window
	h           *workerHandle
	url         *url.URL // the worker's URL (the response URL once fetched)
	topURL      *url.URL
	siteCookies *url.URL // site for cookies (the creator's, worker.go)
	crossSite   bool     // the creator's crossSiteAncestor (crosssite.go)
	// creatorSpace is the creating document's IP address space: a
	// worker is same-origin with its creator (or, for blob:/data:,
	// inherits its policy container), so its requests use it.
	creatorSpace netload.AddressSpace
	partition    string
	name         string
	module       bool
	secure       bool
	closing      bool // self.close() was called
	loop         *workerLoop
	locObj       *js.Object
	navObj       *js.Object
	sw           *swScope // service worker global (sw_worker.go); nil for dedicated workers
}

// ---------------------------------------------------------------------------
// Event loop

// maxWorkerTasks bounds a worker's task queue.
const maxWorkerTasks = 100000

// workerLoop is a worker's task queue (goroutine-safe).
type workerLoop struct {
	mu      sync.Mutex
	tasks   []func()
	wake    chan struct{}
	stop    chan struct{}
	stopped bool
}

func newWorkerLoop() *workerLoop {
	return &workerLoop{wake: make(chan struct{}, 1), stop: make(chan struct{})}
}

// post queues fn; it is dropped once the loop has stopped.
func (l *workerLoop) post(fn func()) bool {
	l.mu.Lock()
	if l.stopped || len(l.tasks) >= maxWorkerTasks {
		l.mu.Unlock()
		return false
	}
	l.tasks = append(l.tasks, fn)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return true
}

func (l *workerLoop) pop() func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.tasks) == 0 {
		return nil
	}
	fn := l.tasks[0]
	l.tasks[0] = nil
	l.tasks = l.tasks[1:]
	return fn
}

func (l *workerLoop) pending() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.tasks) > 0
}

// shutdown stops the loop and discards its tasks.
func (l *workerLoop) shutdown() {
	l.mu.Lock()
	if !l.stopped {
		l.stopped = true
		l.tasks = nil
		close(l.stop)
	}
	l.mu.Unlock()
}

// rafInterval is the frame interval of requestAnimationFrame in workers.
const rafInterval = 16 * time.Millisecond

// runLoop runs tasks, timers and animation frame callbacks until the
// worker is terminated or closes itself.
func (wk *workerScope) runLoop() {
	w, l, h := wk.w, wk.loop, wk.h
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var nextFrame time.Time
	for !h.terminated.Load() && !wk.closing && !w.closed {
		if thaw := h.group.frozenWait(); thaw != nil {
			// the page is in the back/forward cache: nothing runs
			h.group.leaveRun()
			select {
			case <-thaw:
			case <-l.stop:
			}
			h.group.enterRun()
			continue
		}
		if fn := l.pop(); fn != nil {
			func() {
				defer func() {
					if r := recover(); r != nil {
						w.consoleOut("error", fmt.Sprintf("internal error in worker task: %v", r))
					}
				}()
				fn()
			}()
			if h.terminated.Load() || wk.closing {
				return
			}
			w.flushOffscreen() // frames drawn by the task (offscreen_xfer.go)
		}
		if h.group != nil && h.group.frozenWait() != nil {
			continue
		}
		now := time.Now()
		if next, ok := w.NextTimerDeadline(); ok && !next.After(now) {
			w.RunDueTimers(now)
			w.flushOffscreen()
		}
		if w.HasAnimationFrameCallbacks() && !now.Before(nextFrame) {
			nextFrame = now.Add(rafInterval)
			w.RunAnimationFrameCallbacks(w.nowMS())
			w.flushOffscreen() // the worker's frame reaches its placeholders
		}
		if l.pending() {
			continue
		}
		d := time.Hour
		if next, ok := w.NextTimerDeadline(); ok {
			d = min(d, time.Until(next))
		}
		if w.HasAnimationFrameCallbacks() {
			d = min(d, time.Until(nextFrame))
		}
		if d <= 0 {
			continue
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
		h.group.leaveRun() // idle: the loop checks for a freeze before running anything
		select {
		case <-l.wake:
		case <-timer.C:
		case <-l.stop:
		}
		h.group.enterRun()
	}
}

// ---------------------------------------------------------------------------
// Host

// workerHost implements Host for a worker global: no document, no
// rendering; tasks go to the worker's loop, console messages to the
// creator's console.
type workerHost struct {
	wk     *workerScope
	loader *netload.Loader
	fonts  *text.FontDB
	parent *Window
	csp    atomic.Pointer[csp.List] // the worker's CSP list (fetchWorkerScript)
	// console receives console output when there is no parent (service
	// workers: the registry's console)
	console func(level, s string)
	refPol  atomic.Pointer[string] // the worker's referrer policy (referrer.go)
}

// CSPList implements CSPHost: the policies delivered with the worker's
// script response, or its creator's for blob: and data: workers (CSP3,
// HTML policy container). Goroutine-safe.
func (h *workerHost) CSPList() *csp.List { return h.csp.Load() }

func (h *workerHost) Document() *dom.Document             { return nil }
func (h *workerHost) Resolver() *style.Resolver           { return nil }
func (h *workerHost) Layout() *layout.Tree                { return nil }
func (h *workerHost) Loader() *netload.Loader             { return h.loader }
func (h *workerHost) Fonts() *text.FontDB                 { return h.fonts }
func (h *workerHost) BaseURL() *url.URL                   { u := *h.wk.url; return &u }
func (h *workerHost) Navigate(string, bool)               {}
func (h *workerHost) HistoryGo(int)                       {}
func (h *workerHost) PushState(any, string, string, bool) {}
func (h *workerHost) PostTask(_ string, fn func())        { h.wk.loop.post(fn) }

// TryPostTask implements TaskTryPoster: the loop refuses tasks past
// maxWorkerTasks (messaging.go retries its deliveries).
func (h *workerHost) TryPostTask(_ string, fn func()) bool { return h.wk.loop.post(fn) }
func (h *workerHost) RequestRender()                       {}
func (h *workerHost) ImageFor(*dom.Node) image.Image       { return nil }
func (h *workerHost) Viewport() (float64, float64)         { return 0, 0 }
func (h *workerHost) Scroll() (float64, float64)           { return 0, 0 }
func (h *workerHost) ScrollTo(float64, float64)            {}
func (h *workerHost) Storage(bool) Storage                 { return nil }

// StorageBucket implements StorageBucketHost: the creator's bucket (nil
// for opaque-origin workers).
func (h *workerHost) StorageBucket() StorageBucket                 { return h.wk.h.cfg.bucket }
func (h *workerHost) Dialog(string, string, string) (string, bool) { return "", false }
func (h *workerHost) Now() time.Time                               { return time.Now() }

// WebSocketURL applies the WebSocket Mixed Content and HSTS policy for
// the worker (WebSocketURLHost): the worker's URL is the initiator and
// its creator's top-level document the top level. Worker goroutine.
func (h *workerHost) WebSocketURL(u *url.URL) (*url.URL, error) {
	out, err := wsPolicy(h.loader, h.wk.url, h.wk.topURL, u)
	if err != nil {
		h.Console("warn", "Mixed Content: The worker at '"+wsRedact(h.wk.url)+
			"' was loaded over HTTPS, but attempted to connect to the insecure WebSocket endpoint '"+
			redactForConsole(u)+"'. This request has been blocked; this endpoint must be available over WSS.")
	}
	return out, err
}

// Console forwards to the creator's console (on its goroutine).
func (h *workerHost) Console(level, s string) {
	p := h.parent
	if p == nil {
		if h.console != nil {
			h.console(level, s)
		}
		return
	}
	p.host.PostTask("console", func() {
		if !p.closed {
			p.host.Console(level, s)
		}
	})
}

// ---------------------------------------------------------------------------
// Worker goroutine

// run is the worker goroutine: create the global, fetch and run the
// script, then run the event loop.
func (h *workerHandle) run() {
	defer h.finish()
	h.group.enterRun() // may run script until it waits (bfcache.go)
	defer h.group.leaveRun()
	var w *Window
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("internal error in worker: %v", r)
			if w != nil {
				w.consoleOut("error", msg)
			}
		}
		if w != nil {
			func() {
				defer func() { recover() }()
				w.Close()
			}()
		}
	}()
	if h.terminated.Load() {
		return
	}
	w = newWorkerWindow(h)
	h.mu.Lock()
	h.rt, h.cancel = w.rt, w.cancelCtx
	h.mu.Unlock()
	if h.terminated.Load() {
		return
	}
	src, final, err := w.fetchWorkerScript()
	if h.terminated.Load() {
		return
	}
	if err != nil {
		w.consoleOut("error", "Failed to load worker script "+redactForConsole(h.cfg.url)+": "+err.Error())
		h.fireLoadError()
		return
	}
	w.wk.url = final
	h.inside.setOwner(w, w)
	if w.wk.module {
		w.runWorkerModule(src, final.String())
	} else {
		w.ExecuteScript(nil, src, final.String())
	}
	if h.terminated.Load() || w.wk.closing {
		return
	}
	h.inside.enable()
	w.wk.runLoop()
}

// newWorkerWindow creates the worker's global scope (worker goroutine).
func newWorkerWindow(h *workerHandle) *Window {
	cfg := &h.cfg
	u := *cfg.url
	wk := &workerScope{h: h, url: &u, topURL: cfg.topURL, siteCookies: cfg.siteCookies, crossSite: cfg.crossSite, partition: cfg.partition, name: cfg.name,
		module: cfg.module, secure: cfg.secure, loop: h.loop, creatorSpace: cfg.creatorSpace}
	host := &workerHost{wk: wk, loader: cfg.loader, fonts: cfg.fonts, parent: h.parent}
	w := newWindowCore(host, cfg.opts)
	w.wk, wk.w = wk, w
	w.nb = cfg.nb
	if cfg.clusterID != 0 {
		w.clusterID = cfg.clusterID
	}
	w.SetEffectiveOrigin(cfg.origin)
	w.installWorkerScope()
	w.installCompileHooks() // the worker's CSP (csp.go) and Trusted Types
	return w
}

// workerFetchTimeout bounds the synchronous script fetches of a worker.
const workerFetchTimeout = 30 * time.Second

// fetchWorkerScript fetches the worker's main script: "same-origin" mode
// (redirects may not leave the origin), the creator as the request
// client, a JavaScript MIME type required for HTTP(S) responses, and for
// module workers for every response (strict MIME type checking).
func (w *Window) fetchWorkerScript() (string, *url.URL, error) {
	cfg := &w.wk.h.cfg
	u := cfg.url
	if !w.freezeGate() {
		return "", nil, errWorkerTerminated
	}
	if !scriptURLsAllowed(w.opts.ScriptURLAllowed, u) {
		return "", nil, errScriptRefused
	}
	if strings.EqualFold(u.Scheme, "blob") {
		e := cfg.blob
		if e == nil {
			e = lookupBlobURL(u.String())
		}
		if e == nil || !blobClientMatches(e.owner, cfg.creatorBlob) { // network_blob.go (FF-1)
			return "", nil, fmt.Errorf("blob URL not found")
		}
		if cfg.module {
			if m, ok := netload.ParseMIMEType(e.blob.typ); !ok || !secfetch.IsJavaScriptMIME(m.Essence()) {
				return "", nil, fmt.Errorf("the blob has a non-JavaScript MIME type %q", e.blob.typ)
			}
		} else if blocked, mime := blobClassicMIMEBlocked(e.blob.typ); blocked {
			return "", nil, fmt.Errorf("the blob has a blocked MIME type %q", mime)
		}
		c := *u
		w.setWorkerCSP(cfg.creatorCSP)                  // a local scheme: the creator's policies
		w.setWorkerRefPolicy(cfg.creatorRefPolicy, nil) // and referrer policy (referrer.go)
		return decodeUTF8BOM(e.blob.data), &c, nil
	}
	ld := w.host.Loader()
	if ld == nil {
		return "", nil, fmt.Errorf("no loader")
	}
	ctx, cancel := context.WithTimeout(w.ctx, workerFetchTimeout)
	defer cancel()
	wsr := secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.SameOrigin,
		Credentials: cfg.credentials, Origin: cfg.creatorOrigin, Initiator: cfg.creatorURL, TopLevel: cfg.topURL,
		Referrer: cfg.creatorRefURL, NoReferrer: cfg.creatorNoRef,
		InitiatorAddressSpace: cfg.creatorSpace, CrossSiteAncestor: cfg.crossSite || cfg.siteCookies == nil || cfg.siteCookies.Scheme == "data",
		ReferrerPolicy: cfg.creatorRefPolicy}
	if cl := cfg.creatorCSP; !cl.Empty() {
		// the creator's worker-src, each redirect before it is followed
		cspSecfetch(&wsr, cl, csp.Request{Directive: csp.WorkerSrc}, w.wk.h.parent.cspPostReport)
	}
	resp, err := secfetch.Fetch(ctx, ld, wsr)
	if err != nil {
		return "", nil, err
	}
	if !scriptURLsAllowed(w.opts.ScriptURLAllowed, resp.URLList...) || !scriptURLsAllowed(w.opts.ScriptURLAllowed, resp.URL) {
		return "", nil, errScriptRefused
	}
	if cl := cfg.creatorCSP; !cl.Empty() {
		// the creator's worker-src on the redirect hops (reported to it)
		r := cspCheckHops(cl, csp.Request{Directive: csp.WorkerSrc}, resp.URLList) // silent: the hook reported
		if !r.Allowed {
			return "", nil, errCSPBlocked
		}
	}
	if !resp.OK() {
		return "", nil, fmt.Errorf("HTTP %d", resp.Status)
	}
	httpish := resp.URL != nil && (strings.EqualFold(resp.URL.Scheme, "http") || strings.EqualFold(resp.URL.Scheme, "https"))
	if (cfg.module || httpish) && !secfetch.ScriptMIMEOK(resp.Response) {
		return "", nil, fmt.Errorf("the server responded with a non-JavaScript MIME type of %q", resp.Header.Get("Content-Type"))
	} else if !cfg.module && !httpish {
		if blocked, mime := classicScriptMIMEBlocked(resp.Response); blocked {
			return "", nil, fmt.Errorf("the server responded with a blocked MIME type of %q", mime)
		}
	}
	final := resp.URL
	if final == nil {
		final = u
	}
	if strings.EqualFold(final.Scheme, "data") {
		w.setWorkerCSP(cfg.creatorCSP)                  // a local scheme: the creator's policies
		w.setWorkerRefPolicy(cfg.creatorRefPolicy, nil) // and referrer policy (referrer.go)
	} else {
		w.setWorkerCSP(cspListFromResponse(resp.Header, final))
		w.setWorkerRefPolicy("", resp.Response)
		// the worker's embedder policy is its response's (coi.go; data:
		// and blob: workers keep the owner's, already in w.opts); an
		// owner requiring COEP refuses a worker without a compatible one
		var coep coi.EmbedderPolicy
		if cfg.secure && netload.IsPotentiallyTrustworthy(final) {
			coep = coi.ParseEmbedderPolicy(resp.Header)
		}
		if !coiWorkerCheck(cfg.opts.EmbedderPolicy, coep, w.coiReporter()) {
			return "", nil, &errCOEPBlocked{msg: "blocked: the worker's Cross-Origin-Embedder-Policy is not compatible with its owner's (" + cfg.opts.EmbedderPolicy.Value.String() + ")"}
		}
		w.opts.EmbedderPolicy = coep
	}
	return decodeUTF8BOM(resp.Body), final, nil
}

// setWorkerCSP sets the CSP list of the worker global w.
func (w *Window) setWorkerCSP(l *csp.List) {
	if h, ok := w.host.(*workerHost); ok && !l.Empty() {
		h.csp.Store(l)
	}
}

// runWorkerModule runs a module worker's main module. Failures to fetch,
// parse or link the module graph fire a simple error event at the Worker
// object; exceptions thrown while evaluating are reported (ErrorEvent).
func (w *Window) runWorkerModule(src, u string) {
	defer w.guard("worker module", w.depth)
	w.depth++
	_, err := w.rt.RunModule(u, src)
	if err != nil {
		if moduleGraphError(w.rt, err) {
			w.consoleOut("error", "Failed to load module worker script "+u+": "+w.errorMessage(err))
			w.wk.h.fireLoadError()
		} else {
			w.reportException(err)
		}
	}
	w.exit()
}

// errorMessage is a one-line description of a script error.
func (w *Window) errorMessage(err error) string {
	msg, _, _, _, _ := w.errorInfo(err)
	return strings.TrimPrefix(msg, "Uncaught ")
}

// moduleGraphError reports whether err is a module fetch, parse or link
// failure (rather than an exception thrown by module code).
func moduleGraphError(rt *js.Runtime, err error) bool {
	switch e := err.(type) {
	case *js.SyntaxError:
		return true
	case *js.Exception:
		o := e.Value.Object()
		if o == nil {
			return false
		}
		name, _ := o.Get(rt, "name")
		msg, _ := o.Get(rt, "message")
		n, m := rt.ToGoString(name), rt.ToGoString(msg)
		if n == "SyntaxError" {
			return true
		}
		return n == "TypeError" && (strings.HasPrefix(m, "Failed to load module") ||
			strings.HasPrefix(m, "Failed to resolve module specifier") || strings.HasPrefix(m, "Cannot import module"))
	}
	return false
}

// importScript fetches one importScripts() URL: "no-cors" mode, a
// JavaScript MIME type required for HTTP(S) responses. It returns the
// source, the URL to name the script by (the response URL, or the request
// URL for an opaque response) and whether the response is opaque (its
// errors are muted).
func (w *Window) importScript(u *url.URL) (string, string, bool, error) {
	u = w.cspUpgrade(u)
	// CSP: the worker's script-src-elem, not parser-inserted (csp.go)
	if !w.cspAllowsRequest(csp.ScriptSrcElem, u) {
		return "", "", false, errCSPBlocked
	}
	org := w.effOrigin()
	if strings.EqualFold(u.Scheme, "blob") {
		e := lookupBlobURLFor(u.String(), w.blobClient()) // network_blob.go (FF-1)
		if e == nil {
			return "", "", false, fmt.Errorf("blob URL not found")
		}
		if blocked, mime := blobClassicMIMEBlocked(e.blob.typ); blocked {
			return "", "", false, fmt.Errorf("blocked MIME type %q", mime)
		}
		return decodeUTF8BOM(e.blob.data), u.String(), false, nil
	}
	ld := w.host.Loader()
	if ld == nil {
		return "", "", false, fmt.Errorf("no loader")
	}
	if !scriptURLsAllowed(w.opts.ScriptURLAllowed, u) { // security.go
		return "", "", false, errScriptRefused
	}
	if !w.freezeGate() {
		return "", "", false, errWorkerTerminated
	}
	ctx, cancel := context.WithTimeout(w.ctx, workerFetchTimeout)
	defer cancel()
	sr := secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.NoCORS,
		Credentials: secfetch.CredSameOrigin, Origin: org, Initiator: w.docURL(), TopLevel: w.wk.topURL,
		InitiatorAddressSpace: w.addrSpace(), CrossSiteAncestor: w.crossSiteAncestor(), ReferrerPolicy: w.docReferrerPolicy()}
	if l := w.CSPList(); !l.Empty() {
		cspSecfetch(&sr, l, csp.Request{Directive: csp.ScriptSrcElem}, w.cspPostReport)
	}
	coiNoCORSRequest(w.opts.EmbedderPolicy, &sr) // coi.go
	resp, err := secfetch.Fetch(ctx, ld, sr)
	if err != nil {
		return "", "", false, err
	}
	if err := coiCheckResponse(w.opts.EmbedderPolicy, org, sr, resp, w.coiReporter()); err != nil {
		return "", "", false, err // CORP / COEP (coi.go)
	}
	if !scriptURLsAllowed(w.opts.ScriptURLAllowed, resp.URLList...) || !scriptURLsAllowed(w.opts.ScriptURLAllowed, resp.URL) {
		return "", "", false, errScriptRefused // redirected to a refused site
	}
	if !w.cspRedirectHopsAllowed(csp.Request{Directive: csp.ScriptSrcElem}, resp.URLList) {
		return "", "", false, errCSPBlocked
	}
	if !resp.OK() {
		return "", "", false, fmt.Errorf("HTTP %d", resp.Status)
	}
	httpish := resp.URL != nil && (strings.EqualFold(resp.URL.Scheme, "http") || strings.EqualFold(resp.URL.Scheme, "https"))
	if httpish && !secfetch.ScriptMIMEOK(resp.Response) {
		return "", "", false, fmt.Errorf("non-JavaScript MIME type %q", resp.Header.Get("Content-Type"))
	} else if !httpish {
		if blocked, mime := classicScriptMIMEBlocked(resp.Response); blocked {
			return "", "", false, fmt.Errorf("blocked MIME type %q", mime)
		}
	}
	final := u.String()
	muted := resp.Tainting == secfetch.Opaque
	if resp.URL != nil && !muted {
		// (a muted script keeps its request URL: script must not learn
		// where a cross-origin redirect led, e.g. from stack traces)
		final = resp.URL.String()
	}
	return decodeUTF8BOM(resp.Body), final, muted, nil
}

// ---------------------------------------------------------------------------
// Global scope

// workerOnlyHidden lists window interfaces the shared installers define
// that are not exposed in workers.
var workerOnlyHidden = []string{"UIEvent", "MouseEvent", "PointerEvent", "WheelEvent", "DragEvent", "KeyboardEvent",
	"FocusEvent", "InputEvent", "CompositionEvent", "HashChangeEvent", "PopStateEvent", "PageTransitionEvent",
	"SubmitEvent", "FormDataEvent", "AnimationEvent", "TransitionEvent", "BeforeUnloadEvent", "StorageEvent",
	"MediaQueryListEvent", "ToggleEvent", "ClipboardEvent", "CanvasRenderingContext2D", "DOMRectList"}

// safeInstall runs an optional installer; a failure (an installer that
// assumes a document) leaves its interfaces out instead of breaking the
// worker.
func (w *Window) safeInstall(name string, f func()) {
	defer func() {
		if r := recover(); r != nil && w.opts.Debug {
			w.consoleOut("warn", fmt.Sprintf("worker: %s not available: %v", name, r))
		}
	}()
	f()
}

func (w *Window) installWorkerScope() {
	wk := w.wk
	w.installCore() // DOMException, EventTarget, Event classes, AbortController
	wgs := w.DefineClass("WorkerGlobalScope", "EventTarget", nil, 0)
	dwsName := "DedicatedWorkerGlobalScope"
	if wk.sw != nil {
		dwsName = "ServiceWorkerGlobalScope" // sw_scope.go
	}
	dws := w.DefineClass(dwsName, "WorkerGlobalScope", nil, 0)
	w.global.SetPrototype(dws.Proto())
	// DedicatedWorkerGlobalScope is the [Global] interface: its members
	// (and its mixins') are own properties of the global; WorkerGlobalScope
	// members stay on WorkerGlobalScope.prototype.
	dws.global = w.global
	w.eventTargetProto = w.classes["EventTarget"].Proto()
	// shared installers add WindowOrWorkerGlobalScope members to "Window"
	w.classes["Window"] = wgs

	wgs.Getter("self", func(c *Call) js.Value { return w.global.Value() })
	wgs.Replaceable("origin", func(c *Call) js.Value { return Str(w.origin()) })
	wgs.Getter("isSecureContext", func(c *Call) js.Value { return Bool(wk.secure) })
	wgs.Getter("crossOriginIsolated", func(c *Call) js.Value { return Bool(w.CrossOriginIsolated()) }) // coi.go
	w.installGlobalCommon(wgs, "WorkerGlobalScope")
	w.installTimers(wgs)
	for _, k := range []string{"requestIdleCallback", "cancelIdleCallback", "requestAnimationFrame", "cancelAnimationFrame"} {
		v, _ := wgs.Proto().Get(w.rt, k)
		wgs.Proto().Delete(w.rt, k)
		if strings.HasSuffix(k, "AnimationFrame") && v.IsObject() && wk.sw == nil {
			// AnimationFrameProvider is included in DedicatedWorkerGlobalScope
			w.global.DefineDataProperty(k, v, true, true, true)
		}
	}
	wgs.Handlers("error", "languagechange", "offline", "online", "rejectionhandled", "unhandledrejection")
	w.installWorkerLocation(wgs)
	w.installWorkerNavigator(wgs)
	wgs.Method("importScripts", 0, func(c *Call) js.Value {
		if wk.module {
			c.TypeError("Failed to execute 'importScripts' on 'WorkerGlobalScope': Module scripts don't support importScripts().")
		}
		urls := make([]*url.URL, 0, len(c.Args))
		for i := range c.Args {
			s := w.ttValue(c, c.Args[i], ttScriptURL, false, "WorkerGlobalScope importScripts", ttExecErr("WorkerGlobalScope", "importScripts")) // trustedtypes.go
			u, err := w.resolveURL(s)
			if err != nil {
				c.DOMError("SyntaxError", "Failed to execute 'importScripts' on 'WorkerGlobalScope': The URL '"+s+"' is invalid.")
			}
			urls = append(urls, u)
		}
		if wk.sw != nil {
			w.swImportScripts(c, urls) // sw_scope.go: install time only, from the script map
			return js.Undefined
		}
		for _, u := range urls {
			src, final, muted, err := w.importScript(u)
			if err != nil {
				if err != errCSPBlocked { // (the violation is in the console already)
					w.consoleOut("error", "importScripts: "+redactForConsole(u)+": "+err.Error())
				}
				c.DOMError("NetworkError", "Failed to execute 'importScripts' on 'WorkerGlobalScope': The script at '"+redactForConsole(u)+"' failed to load.")
			}
			if muted {
				w.muteScriptURL(final)
			}
			if _, err := c.RT.RunScript(final, src); err != nil {
				c.Throw(err)
			}
		}
		return js.Undefined
	})

	if wk.sw != nil {
		w.installSWGlobal(wgs, dws) // sw_scope.go
	} else {
		w.installDedicatedGlobal(dws)
	}
	w.installWorkerAPIs(wgs)
	w.constructorsLast()
}

// installDedicatedGlobal defines DedicatedWorkerGlobalScope's own members.
func (w *Window) installDedicatedGlobal(dws *Class) {
	wk := w.wk
	dws.Replaceable("name", func(c *Call) js.Value { return Str(wk.name) })
	dws.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		m, err := w.serializeMessage(c.Arg(0), c.postOptions())
		c.Check(err)
		w.postOn(wk.h.inside, m)
		return js.Undefined
	})
	dws.Method("close", 0, func(c *Call) js.Value {
		// the closing flag: running script continues, queued tasks are
		// discarded and the worker exits after this task
		wk.closing = true
		wk.loop.shutdown()
		return js.Undefined
	})
	dws.Handlers("message", "messageerror")
}

// installWorkerAPIs installs the APIs every worker global shares.
func (w *Window) installWorkerAPIs(wgs *Class) {
	w.installConsole()
	w.installPerformance(wgs)
	w.installCrypto(wgs)
	w.installNetwork() // URL, encoding, Blob/File/FileReader, FormData, fetch, XHR, WebSocket
	w.installMessaging()
	w.safeInstall("canvas", w.installCanvas) // OffscreenCanvas, ImageData, ImageBitmap
	w.safeInstall("streams", w.installStreams)
	w.safeInstall("crypto.subtle", w.installSubtleCrypto)
	w.safeInstall("indexedDB", w.installIndexedDB)
	w.safeInstall("navigator.storage", func() { w.installStorageManager(w.classes["WorkerNavigator"]) })
	w.safeInstall("caches", w.installCacheStorage)                                                              // cachestorage.go (secure contexts)
	w.safeInstall("navigator.permissions", func() { w.installPermissions(w.classes["WorkerNavigator"]) })       // clipboard.go
	w.safeInstall("navigator.connection", func() { w.installNetworkInformation(w.classes["WorkerNavigator"]) }) // clipboard.go
	w.safeInstall("geometry", w.installGeometry)                                                                // DOMRect, DOMPoint, DOMMatrix
	// media_misc.go: MediaCapabilities is exposed in workers too
	w.safeInstall("navigator.mediaCapabilities", func() { w.installMediaCapabilities(w.classes["WorkerNavigator"]) })
	w.safeInstall("navigator.userAgentData", w.installUAData)
	w.installIsolation() // no SharedArrayBuffer without cross-origin isolation, as in windows
	w.safeInstall("WebAssembly", w.installWasm)
	w.safeInstall("trustedTypes", w.installTrustedTypes)           // trustedtypes.go
	w.safeInstall("webcodecs", w.installWebCodecs)                 // webcodecs*.go
	w.safeInstall("webrtc encoded transforms", w.installRTCWorker) // rtc_transform.go (dedicated workers)
	w.installChromiumWorkerAPIs()                                  // chromeapis.go: WebGPU, Typed OM values, WebHID/USB/Serial
	for _, k := range workerOnlyHidden {
		w.global.Delete(w.rt, k)
	}
	// [Exposed=Window] members of interfaces exposed in workers
	if x := w.classes["XMLHttpRequest"]; x != nil {
		x.Proto().Delete(w.rt, "responseXML")
	}
	// @@iterator for item()+length interfaces (DOMStringList, FileList...),
	// after every installer, as in Window.install
	w.addIndexedIterators()
	w.installProtoGuards()
}

func (w *Window) installWorkerLocation(wgs *Class) {
	wk := w.wk
	loc := w.DefineClass("WorkerLocation", "", nil, 0)
	rec := func() *urlRec {
		r, ok := parseURL(wk.url.String(), nil)
		if !ok || r == nil {
			r, _ = parseURL("about:blank", nil)
		}
		return r
	}
	str := func(name string, f func(r *urlRec) string) {
		loc.Getter(name, func(c *Call) js.Value { return Str(f(rec())) })
	}
	str("href", func(r *urlRec) string { return r.String() })
	str("origin", func(r *urlRec) string { return r.Origin() })
	str("protocol", func(r *urlRec) string { return r.Scheme + ":" })
	str("host", func(r *urlRec) string { return r.HostPort() })
	str("hostname", func(r *urlRec) string { return r.Host })
	str("port", func(r *urlRec) string {
		if r.Port < 0 {
			return ""
		}
		return itoa(r.Port)
	})
	str("pathname", func(r *urlRec) string { return r.PathString() })
	str("search", func(r *urlRec) string {
		if !r.HasQuery || r.Query == "" {
			return ""
		}
		return "?" + r.Query
	})
	str("hash", func(r *urlRec) string {
		if !r.HasFragment || r.Fragment == "" {
			return ""
		}
		return "#" + r.Fragment
	})
	loc.Method("toString", 0, func(c *Call) js.Value { return Str(rec().String()) })
	wk.locObj = w.rt.NewHostObject(loc.JS, wk)
	wgs.Getter("location", func(c *Call) js.Value { return wk.locObj.Value() })
}

func (w *Window) installWorkerNavigator(wgs *Class) {
	wk := w.wk
	n := w.DefineClass("WorkerNavigator", "", nil, 0)
	ua := w.opts.UserAgent
	if ua == "" {
		ua = netload.DefaultUserAgent
	}
	langs := w.navigatorLanguages() // OS locale (uadata.go)
	lang := langs[0]
	w.rt.SetDefaultLocale(lang)
	str := func(name, v string) { n.Getter(name, func(c *Call) js.Value { return Str(v) }) }
	prof := netload.UAProfileOf(ua) // netload/uaidentity.go
	str("userAgent", ua)
	str("appVersion", prof.AppVersion)
	str("appName", "Netscape")
	str("appCodeName", "Mozilla")
	str("product", "Gecko")
	str("platform", prof.NavPlatform)
	str("language", lang)
	n.Getter("languages", func(c *Call) js.Value { return w.navLanguages(c, langs) }) // plugins.go
	n.Getter("onLine", func(c *Call) js.Value { return Bool(true) })
	n.Getter("hardwareConcurrency", func(c *Call) js.Value { return Int(runtime.NumCPU()) })
	n.Getter("deviceMemory", func(c *Call) js.Value { return deviceMemory() }) // plugins.go
	n.Getter("globalPrivacyControl", func(c *Call) js.Value { return Bool(gpcEnabled(w.host.Loader())) })
	wk.navObj = w.rt.NewHostObject(n.JS, &struct{ nav bool }{true})
	wgs.Getter("navigator", func(c *Call) js.Value { return wk.navObj.Value() })
}
