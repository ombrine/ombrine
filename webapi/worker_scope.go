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
	"time"

	"browser/dom"
	"browser/gfx/text"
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
		}
		now := time.Now()
		if next, ok := w.NextTimerDeadline(); ok && !next.After(now) {
			w.RunDueTimers(now)
		}
		if w.HasAnimationFrameCallbacks() && !now.Before(nextFrame) {
			nextFrame = now.Add(rafInterval)
			w.RunAnimationFrameCallbacks(w.nowMS())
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
}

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
func (h *workerHost) RequestRender()                      {}
func (h *workerHost) ImageFor(*dom.Node) image.Image      { return nil }
func (h *workerHost) Viewport() (float64, float64)        { return 0, 0 }
func (h *workerHost) Scroll() (float64, float64)          { return 0, 0 }
func (h *workerHost) ScrollTo(float64, float64)           {}
func (h *workerHost) Storage(bool) Storage                { return nil }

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
	wk := &workerScope{h: h, url: &u, topURL: cfg.topURL, siteCookies: cfg.siteCookies, partition: cfg.partition, name: cfg.name,
		module: cfg.module, secure: cfg.secure, loop: h.loop, creatorSpace: cfg.creatorSpace}
	host := &workerHost{wk: wk, loader: cfg.loader, fonts: cfg.fonts, parent: h.parent}
	w := newWindowCore(host, cfg.opts)
	w.wk, wk.w = wk, w
	w.nb = cfg.nb
	w.SetEffectiveOrigin(cfg.origin)
	w.installWorkerScope()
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
	if strings.EqualFold(u.Scheme, "blob") {
		e := lookupBlobURL(u.String())
		if e == nil || e.key != cfg.creatorOrigin.Key() {
			return "", nil, fmt.Errorf("blob URL not found")
		}
		if cfg.module {
			if m, ok := netload.ParseMIMEType(e.blob.typ); !ok || !secfetch.IsJavaScriptMIME(m.Essence()) {
				return "", nil, fmt.Errorf("the blob has a non-JavaScript MIME type %q", e.blob.typ)
			}
		}
		c := *u
		return decodeUTF8BOM(e.blob.data), &c, nil
	}
	ld := w.host.Loader()
	if ld == nil {
		return "", nil, fmt.Errorf("no loader")
	}
	if !w.freezeGate() {
		return "", nil, errWorkerTerminated
	}
	ctx, cancel := context.WithTimeout(w.ctx, workerFetchTimeout)
	defer cancel()
	resp, err := secfetch.Fetch(ctx, ld, secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.SameOrigin,
		Credentials: cfg.credentials, Origin: cfg.creatorOrigin, Initiator: cfg.creatorURL, TopLevel: cfg.topURL,
		InitiatorAddressSpace: cfg.creatorSpace})
	if err != nil {
		return "", nil, err
	}
	if !resp.OK() {
		return "", nil, fmt.Errorf("HTTP %d", resp.Status)
	}
	httpish := resp.URL != nil && (strings.EqualFold(resp.URL.Scheme, "http") || strings.EqualFold(resp.URL.Scheme, "https"))
	if (cfg.module || httpish) && !secfetch.ScriptMIMEOK(resp.Response) {
		return "", nil, fmt.Errorf("the server responded with a non-JavaScript MIME type of %q", resp.Header.Get("Content-Type"))
	}
	final := resp.URL
	if final == nil {
		final = u
	}
	return decodeUTF8BOM(resp.Body), final, nil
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
	org := w.effOrigin()
	if strings.EqualFold(u.Scheme, "blob") {
		e := lookupBlobURL(u.String())
		if e == nil || e.key != org.Key() {
			return "", "", false, fmt.Errorf("blob URL not found")
		}
		return decodeUTF8BOM(e.blob.data), u.String(), false, nil
	}
	ld := w.host.Loader()
	if ld == nil {
		return "", "", false, fmt.Errorf("no loader")
	}
	if !w.freezeGate() {
		return "", "", false, errWorkerTerminated
	}
	ctx, cancel := context.WithTimeout(w.ctx, workerFetchTimeout)
	defer cancel()
	resp, err := secfetch.Fetch(ctx, ld, secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.NoCORS,
		Credentials: secfetch.CredSameOrigin, Origin: org, Initiator: w.docURL(), TopLevel: w.wk.topURL,
		InitiatorAddressSpace: w.addrSpace()})
	if err != nil {
		return "", "", false, err
	}
	if !resp.OK() {
		return "", "", false, fmt.Errorf("HTTP %d", resp.Status)
	}
	httpish := resp.URL != nil && (strings.EqualFold(resp.URL.Scheme, "http") || strings.EqualFold(resp.URL.Scheme, "https"))
	if httpish && !secfetch.ScriptMIMEOK(resp.Response) {
		return "", "", false, fmt.Errorf("non-JavaScript MIME type %q", resp.Header.Get("Content-Type"))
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
	dws := w.DefineClass("DedicatedWorkerGlobalScope", "WorkerGlobalScope", nil, 0)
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
	wgs.Getter("crossOriginIsolated", func(c *Call) js.Value { return Bool(false) })
	w.installGlobalCommon(wgs, "WorkerGlobalScope")
	w.installTimers(wgs)
	for _, k := range []string{"requestIdleCallback", "cancelIdleCallback", "requestAnimationFrame", "cancelAnimationFrame"} {
		v, _ := wgs.Proto().Get(w.rt, k)
		wgs.Proto().Delete(w.rt, k)
		if strings.HasSuffix(k, "AnimationFrame") && v.IsObject() {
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
			s := c.Str(i)
			u, err := w.resolveURL(s)
			if err != nil {
				c.DOMError("SyntaxError", "Failed to execute 'importScripts' on 'WorkerGlobalScope': The URL '"+s+"' is invalid.")
			}
			urls = append(urls, u)
		}
		for _, u := range urls {
			src, final, muted, err := w.importScript(u)
			if err != nil {
				w.consoleOut("error", "importScripts: "+redactForConsole(u)+": "+err.Error())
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
	w.safeInstall("navigator.permissions", func() { w.installPermissions(w.classes["WorkerNavigator"]) })       // clipboard.go
	w.safeInstall("navigator.connection", func() { w.installNetworkInformation(w.classes["WorkerNavigator"]) }) // clipboard.go
	w.safeInstall("geometry", w.installGeometry)                                                                // DOMRect, DOMPoint, DOMMatrix
	w.safeInstall("navigator.userAgentData", w.installUAData)
	w.installIsolation() // no SharedArrayBuffer without cross-origin isolation, as in windows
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
	str("userAgent", ua)
	str("appVersion", strings.TrimPrefix(ua, "Mozilla/"))
	str("appName", "Netscape")
	str("appCodeName", "Mozilla")
	str("product", "Gecko")
	str("platform", netload.NavigatorPlatformOf(ua, runtime.GOARCH))
	str("language", lang)
	n.Getter("languages", func(c *Call) js.Value {
		a := w.StrArray(langs)
		c.Call(w.helper("freeze"), js.Undefined, a)
		return a
	})
	n.Getter("onLine", func(c *Call) js.Value { return Bool(true) })
	n.Getter("hardwareConcurrency", func(c *Call) js.Value { return Int(runtime.NumCPU()) })
	n.Getter("deviceMemory", func(c *Call) js.Value { return Int(8) })
	n.Getter("globalPrivacyControl", func(c *Call) js.Value { return Bool(gpcEnabled(w.host.Loader())) })
	wk.navObj = w.rt.NewHostObject(n.JS, &struct{ nav bool }{true})
	wgs.Getter("navigator", func(c *Call) js.Value { return wk.navObj.Value() })
}
