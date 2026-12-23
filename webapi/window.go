package webapi

import (
	"context"
	"fmt"
	"image"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/js"
	"browser/netload"
)

// Options configures a Window.
type Options struct {
	// TimeLimit bounds each entry into JS (script, callback, microtask
	// drain). A script exceeding it is terminated with a console warning
	// and the page stays usable. 0 means the default (10s); negative
	// disables.
	TimeLimit time.Duration
	// MemoryLimit is the approximate heap budget in bytes (0: default
	// 1 GiB of js; negative disables).
	MemoryLimit int64
	// UserAgent is navigator.userAgent ("" = netload.DefaultUserAgent).
	UserAgent string
	// DevicePixelRatio is window.devicePixelRatio (0 = 1, unless the host
	// implements DevicePixelRatioer).
	DevicePixelRatio float64
	// ScreenWidth/ScreenHeight are screen.width/height (0 = 1920x1080).
	ScreenWidth, ScreenHeight int
	// Language is navigator.language ("" = "en-US").
	Language string
	// Debug prints Go stack traces of internal errors to the console.
	Debug bool

	// Dedicated workers (worker.go). MaxWorkers bounds the live workers
	// of a page, nested workers included (0: DefaultMaxWorkers; negative
	// disables workers). WorkerMemoryLimit is the heap budget of each
	// worker runtime (0: DefaultWorkerMemoryLimit). WorkerTimeLimit bounds
	// each entry into a worker's JS (0 or negative: none; workers run on
	// their own goroutine and may compute as long as they like).
	MaxWorkers        int
	WorkerMemoryLimit int64
	WorkerTimeLimit   time.Duration

	// CodeCachePartition is the window's partition of the process-wide JS
	// code cache (js.Runtime.SetCodeCachePartition): the embedder passes
	// the top-level site, "" (no cache) for opaque top-level origins and
	// private browsing, so that compile timing cannot reveal which scripts
	// another site (or a normal window) loaded. Precompiled scripts run by
	// ExecutePrecompiled must use the same key.
	CodeCachePartition string
}

// DefaultTimeLimit is the default per-entry script time limit.
const DefaultTimeLimit = 10 * time.Second

// Window is a browsing context's global object (window) and its JS runtime.
type Window struct {
	host    Host
	opts    Options
	rt      *js.Runtime
	global  *js.Object
	doc     *dom.Document
	classes map[string]*Class
	sabCtor js.Value // the hidden SharedArrayBuffer constructor (isolation.go)
	helpers *js.Object
	// docURL cache: the parsed document URL for docURLKey
	docURLKey string
	docURLVal *url.URL
	// intrinsics for the sequence<T> fast path (captureIterIntrinsics)
	arrayValues, arrayIterProto *js.Object
	arrayIterNext               js.Value
	importDepth                 int         // importProto recursion (frames.go)
	fnIntrinsics                [3]js.Value // Function.prototype.toString, call, apply (frames.go)

	hostPoll hostPollState // interrupt polling inside host work (hostinterrupt.go)
	callFree []*Call       // recycled Call records (binding.go wrapFn)

	docSheets docSheetsCache // cssom.go documentSheets

	listeners dom.ListenerList
	handlers  map[string]*handlerSlot
	curEvent  js.Value // window.event: the event a listener of this realm is handling (events.go invoke)

	depth          int         // nesting of JS entries from Go
	inCheckpoint   bool        // performing a microtask checkpoint
	agent          *agentState // event loop shared with the other windows of the frame tree (agent.go); nil without frames
	cpDeferred     bool        // in agent.deferred
	closed         bool
	reportingError bool

	timeOrigin time.Time
	timers     timerState
	raf        rafState

	blobURLs map[string]bool // blob: URLs this global registered (revoked on Close; network_blob.go)

	currentScript *dom.Node
	parser        *html.Parser
	openParser    *html.Parser // document.open()ed parser (after load)
	// ignoreDestructiveWrites is the document's ignore-destructive-writes
	// counter (HTML): > 0 while an external classic script or a module
	// runs, so its document.write without an insertion point is ignored
	// instead of implicitly opening (wiping) the document
	ignoreDestructiveWrites int

	observers      *observerState
	removeDomObs   map[*dom.Document]func()
	eventWrappers  map[*dom.Event]*js.Object
	pendingRejects []rejection

	// per-window singletons
	locationObj, historyObj, navigatorObj, screenObj, consoleObj *js.Object
	performanceObj, localStorageObj, sessionStorageObj           *js.Object
	visualViewport                                               *js.Object
	customElements                                               *js.Object

	historyState  any // serialized state of the current entry
	historyLength int

	consoleState consoleState
	perf         perfState
	mediaLists   []*mediaQueryList
	rendering    renderingObservers
	net          *netState                               // network bindings state (network*.go)
	cv           *canvasState                            // canvas bindings state (canvas*.go)
	fm           *formsState                             // form bindings state (forms*.go)
	makeBlob     func(data []byte, mime string) js.Value // set by the network bindings
	blobBytes    func(v js.Value) ([]byte, string, bool) // set by the network bindings
	canvasBitmap func(n *dom.Node) *image.RGBA           // set by the canvas bindings
	cloneables   []cloneable                             // structured cloning of platform objects (RegisterCloneable)
	cloneH       *js.Object

	elementHooks     func(n *dom.Node) js.HostHooks // exotic element wrappers (forms, ...)
	hidden           bool
	media            *mediaState        // media elements (media.go)
	mediaSession     *mediaSessionState // navigator.mediaSession (media_misc.go)
	adoptedSheets    js.Value
	selectionObj     *js.Object
	selChangeQueued  bool
	selRange         *dom.Range // the selection's range and its wrapper
	selRangeObj      *js.Object
	fr               *frameState // frame tree, WindowProxies, membrane (frames.go)
	imports          *importMap  // registered import maps (importmap.go)
	mods             modMap      // module graph fetches (modulegraph.go)
	inlineModules    int
	name, status     string
	pendingScroll    map[*dom.Node]bool
	historyStateJS   js.Value
	scrollRestore    string
	sheetListDirty   bool
	fonts            *js.Object
	namedDirty       bool // document named-property index needs a full build
	named            *namedIndexT
	eventTargetProto *js.Object
	ctx              context.Context // canceled by Close (aborts in-flight loads)
	cancelCtx        context.CancelFunc
	formActivation   func(target *dom.Node, ev *dom.Event) // set by the form bindings
	sheetObjs        map[*css.Stylesheet]*js.Object
	ruleObjs         map[css.Rule]*js.Object
	styleSheetList   *js.Object

	// OnScriptInserted, if set, is called when a script element that was
	// not inserted by the parser becomes connected (or gets its src/text
	// set while connected) and has not "already started". The engine then
	// fetches/executes it (calling ExecuteScript). If nil, webapi runs
	// such scripts itself: inline scripts synchronously, external ones
	// fetched with Host.Loader and executed from a posted task.
	OnScriptInserted func(el *dom.Node)
	// OnImageRequest, if set, is called when an <img> element's src or
	// srcset changes (connected or not, including new Image()). The engine
	// loads the image and dispatches load/error with DispatchEvent.
	OnImageRequest func(el *dom.Node)
	// OnStylesheetChange, if set, is called when a <link rel=stylesheet>
	// is inserted or its href changes (the engine fetches it).
	OnStylesheetChange func(el *dom.Node)

	wk  *workerScope // non-nil for a worker global (worker_scope.go)
	idb *idbState    // IndexedDB state (idb.go)
	msg *msgState    // MessagePort/BroadcastChannel/Worker state (messaging.go, worker.go)

	nb       *netBudget  // page network budget (netbudget.go); set on the top window and on workers
	stopPass atomic.Bool // Interrupt was called: the current timer/rAF pass stops (timers.go)

	cspViolations atomic.Int32 // securitypolicyviolation events queued (cspviolation.go)

	bf bfWindowState // back/forward cache (bfcache.go)
}

type rejection struct {
	promise *js.Object
	reason  js.Value
}

// NewWindow creates a window for h.Document() with a fresh js.Runtime
// whose global object is the window.
func NewWindow(h Host, opts Options) *Window {
	w := newWindowCore(h, opts)
	w.install()
	if w.doc != nil {
		w.doc.Window = w
		w.attachDocument(w.doc)
		w.setInterruptHook(w.doc)
		prev := w.doc.OnSelectionChange
		w.doc.OnSelectionChange = func() {
			if prev != nil {
				prev()
			}
			w.queueSelectionChange()
		}
		if w.doc.ActivationHook == nil {
			w.doc.ActivationHook = w.activation
		}
		if w.doc.ValidityHook == nil {
			w.doc.ValidityHook = w.selectorValidity
		}
	}
	w.rt.SetCompileStringsCheck(w.checkCompileStrings)
	return w
}

// scriptingDisabled reports whether scripting is disabled for the
// window's document. The engine still gives a sandboxed frame without
// allow-scripts a window (its same-origin parent may use the realm's
// builtins and document, as in browsers), but no script of that document
// runs: no script elements, event handler content attributes,
// javascript: URLs or string timers (ExecuteScript/ExecuteModule), and no
// code generation from strings in its realm (checkCompileStrings), even
// when the parent asks for it.
func (w *Window) scriptingDisabled() bool {
	return w.doc != nil && !w.doc.ScriptingEnabled
}

// checkCompileStrings is the realm's HostEnsureCanCompileStrings: eval and
// the Function constructors throw an EvalError while scripting is disabled
// for the document (as with a CSP without 'unsafe-eval').
func (w *Window) checkCompileStrings() error {
	if w.scriptingDisabled() {
		return w.rt.NewError(js.EvalError, "Refused to evaluate a string as JavaScript because scripting is disabled in this document (sandboxed frame without 'allow-scripts').")
	}
	return nil
}

// newWindowCore creates the runtime and per-window state shared by window
// and worker globals; the caller installs the interfaces.
func newWindowCore(h Host, opts Options) *Window {
	w := &Window{
		host:           h,
		opts:           opts,
		rt:             js.New(),
		doc:            h.Document(),
		classes:        map[string]*Class{},
		handlers:       map[string]*handlerSlot{},
		removeDomObs:   map[*dom.Document]func(){},
		eventWrappers:  map[*dom.Event]*js.Object{},
		historyLength:  1,
		adoptedSheets:  js.Undefined,
		historyStateJS: js.Undefined,
		namedDirty:     true,
	}
	w.ctx, w.cancelCtx = context.WithCancel(context.Background())
	w.timeOrigin = h.Now()
	w.global = w.rt.Global()
	w.global.SetHost(w)
	switch {
	case opts.TimeLimit == 0:
		w.rt.SetTimeLimit(DefaultTimeLimit)
	case opts.TimeLimit > 0:
		w.rt.SetTimeLimit(opts.TimeLimit)
	}
	switch {
	case opts.MemoryLimit > 0:
		w.rt.SetMemoryLimit(opts.MemoryLimit)
	case opts.MemoryLimit < 0:
		w.rt.SetMemoryLimit(0)
	}
	w.rt.SetNow(func() time.Time { return w.host.Now() })
	w.rt.SetUnhandledRejectionHandler(func(p *js.Object, reason js.Value) {
		w.pendingRejects = append(w.pendingRejects, rejection{p, reason})
	})
	w.rt.SetModuleHost(&moduleLoader{w: w})
	// the helper scripts are the same in every window and not page
	// controlled: they share one internal partition
	w.rt.SetCodeCachePartition(helperCodeCachePartition)
	w.initHelpers()
	// the clone helpers capture intrinsics before page script can touch
	// them (clone.go)
	if _, err := w.cloneHelpers(); err != nil {
		panic(err.Error())
	}
	w.rt.SetCodeCachePartition(opts.CodeCachePartition)
	return w
}

// helperCodeCachePartition is the code cache partition of webapi's own
// scripts (no site key can collide with it: those are URLs).
const helperCodeCachePartition = "\x00webapi-internal"

// install defines every interface and global.
func (w *Window) install() {
	w.installCore()      // DOMException, EventTarget, Event classes
	w.installDOM()       // Node, Element, Document, ...
	w.installHTML()      // HTML*Element / SVG*Element classes + reflection
	w.installWindow()    // Window class and globals
	w.installCSSOM()     // CSSStyleDeclaration, styleSheets, getComputedStyle
	w.installObservers() // MutationObserver, ResizeObserver, IntersectionObserver
	w.installMisc()      // DOMParser, XMLSerializer, structuredClone, storage, ...
	w.installForms()     // forms, img, script, template, iframe, media, table
	w.installNetwork()   // fetch, XHR, URL, encoding, Blob, FormData, ...
	w.installMessaging() // MessageChannel, BroadcastChannel, Worker (messaging.go, worker.go)
	w.installCanvas()    // canvas 2D
	w.installExtAPIs()   // ext_install.go: streams, crypto.subtle, Web Animations, ...
	w.addIndexedIterators()

	// immutable prototypes of WindowProxy / cross-origin Location
	w.installProtoGuards()
}

// guard recovers from Go panics at engine-facing entry points so that a
// bug in the bindings never takes down the engine. Use as
// `defer w.guard("name", w.depth)`; on panic the JS entry depth is
// restored.
func (w *Window) guard(name string, depth int) {
	if r := recover(); r != nil {
		w.depth = depth
		if ie, ok := r.(*js.InterruptedError); ok {
			w.consoleOut("warn", "Script terminated: "+fmt.Sprint(ie.Reason))
			return
		}
		msg := fmt.Sprintf("internal error in %s: %v", name, r)
		if w.opts.Debug {
			msg += "\n" + string(debug.Stack())
		}
		w.consoleOut("error", msg)
	}
}

// Runtime returns the window's JS runtime.
func (w *Window) Runtime() *js.Runtime { return w.rt }

// Host returns the host.
func (w *Window) Host() Host { return w.host }

// Document returns the window's document.
func (w *Window) Document() *dom.Document { return w.doc }

// Global returns the global (window) object.
func (w *Window) Global() *js.Object { return w.global }

// Listeners implements dom.EventTarget.
func (w *Window) Listeners() *dom.ListenerList { return &w.listeners }

// ParentTarget implements dom.EventTarget (the window is the top).
func (w *Window) ParentTarget(*dom.Event) dom.EventTarget { return nil }

// JSObject returns the global object (event target wrapper).
func (w *Window) JSObject() *js.Object { return w.global }

// SetParser tells the window which parser is building its document, so
// document.write can insert input at the insertion point. Pass nil when
// parsing finished.
func (w *Window) SetParser(p *html.Parser) { w.parser = p }

// Interrupt terminates running script (goroutine-safe).
// The timer or animation frame pass in progress stops after the
// interrupted callback, so that Stop and Close take effect at once even
// when many callbacks are due.
func (w *Window) Interrupt(reason any) {
	w.stopPass.Store(true)
	w.rt.Interrupt(reason)
}

// Closed reports whether Close was called.
func (w *Window) Closed() bool { return w.closed }

// halted reports whether script must no longer run in w: it was closed,
// or it is a worker being terminated (terminate runs on another
// goroutine; Close follows on the worker's own once its JS returns).
func (w *Window) halted() bool {
	return w.closed || (w.wk != nil && w.wk.h.terminated.Load()) || w.bfHalted()
}

// Close tears the window down: timers and callbacks are dropped and
// running script is interrupted.
func (w *Window) Close() {
	if w.closed {
		return
	}
	w.closed = true
	if a := w.agent; a != nil {
		a.prune() // agent.go: idle closed windows leave the member list
	}
	w.stopPass.Store(true)
	w.cancelCtx()
	if w.wk == nil || w.nb != nil {
		w.netBudget().dropOwner(w) // requests still waiting for a slot
	}
	w.closeMessaging() // workers, ports, broadcast channels (messaging.go)
	w.idbClose()       // IndexedDB connections and transactions (idb.go)
	w.revokeOwnBlobURLs()
	w.mediaClose() // players, fetches, audio outputs (media.go)
	w.rtcClose()   // RTCPeerConnections, without events (rtc_install.go)
	w.rt.Interrupt("window closed")
	w.timers = timerState{}
	w.raf = rafState{}
	for _, rm := range w.removeDomObs {
		rm()
	}
	w.removeDomObs = map[*dom.Document]func(){}
	if w.doc != nil && w.doc.Window == w {
		w.doc.Window = nil
	}
	w.rt.ClearInterrupt()
}

// ---------------------------------------------------------------------------
// Script execution

// enter/exit track the nesting of Go→JS entries; a microtask checkpoint
// runs when the outermost entry returns, and the outermost entry is timed
// for long tasks (perf_render.go).
func (w *Window) enter() {
	if w.depth == 0 {
		w.noteEntryStart()
	}
	w.depth++
}

func (w *Window) exit() {
	w.depth--
	if w.depth == 0 {
		if a := w.agent; a != nil && a.busyFor(w) {
			// script of another window of the frame tree is still on
			// the stack (it called into this one): the checkpoint waits
			// until that script ends (agent.go)
			a.deferCheckpoint(w)
		} else {
			w.PerformMicrotaskCheckpoint()
			w.drainClosedJobs()
		}
		w.noteEntryEnd()
	}
}

// drainClosedJobs runs the promise jobs of a closed window's realm (a
// removed frame) after another window called into it: the realm stays
// usable (frames.go), and its promises must settle, though the window
// gets no more tasks and fires no unhandledrejection events.
func (w *Window) drainClosedJobs() {
	if !w.closed || w.wk != nil || w.inCheckpoint {
		return
	}
	w.inCheckpoint = true
	defer func() { w.inCheckpoint = false }()
	for i := 0; i < 1000 && w.rt.PendingJobs(); i++ {
		_ = w.rt.RunJobsErr()
	}
	w.pendingRejects = nil
}

// ExecuteScript runs a classic script. el is the script element
// (document.currentScript) or nil. Exceptions are reported through the
// window error event and the console.
func (w *Window) ExecuteScript(el *dom.Node, src, url string) {
	defer w.guard("ExecuteScript", w.depth)
	if w.halted() || w.scriptingDisabled() {
		return
	}
	prev := w.currentScript
	w.currentScript = el
	external := el != nil && el.HasAttribute("src")
	if external {
		w.ignoreDestructiveWrites++
	}
	w.enter()
	_, err := w.rt.RunScript(url, src)
	if external {
		w.ignoreDestructiveWrites--
	}
	w.currentScript = prev
	if err != nil {
		w.reportException(err)
	}
	w.exit()
}

// ExecutePrecompiled runs a classic script compiled off the loop by
// js.PrecompileScript(url, src, ...) (with the window's code cache
// partition), like ExecuteClassicScript(el, src, url, muted).
func (w *Window) ExecutePrecompiled(el *dom.Node, p *js.PrecompiledScript, url string, muted bool) {
	defer w.guard("ExecuteScript", w.depth)
	if w.halted() || w.scriptingDisabled() {
		return
	}
	if muted {
		w.muteScriptURL(url)
	}
	prev := w.currentScript
	w.currentScript = el
	external := el != nil && el.HasAttribute("src")
	if external {
		w.ignoreDestructiveWrites++
	}
	w.enter()
	_, err := w.rt.RunPrecompiled(p)
	if external {
		w.ignoreDestructiveWrites--
	}
	w.currentScript = prev
	if err != nil {
		w.reportException(err)
	}
	w.exit()
}

// Eval runs src as a classic script and returns its completion value
// (for tests and the devtools console). Errors are returned, not reported.
func (w *Window) Eval(src string) (js.Value, error) {
	w.enter()
	v, err := w.rt.RunScript("eval", src)
	w.exit()
	return v, err
}

// ExecuteModule runs a module script. Imports are fetched synchronously
// through Host.Loader.
func (w *Window) ExecuteModule(el *dom.Node, src, url string) {
	defer w.guard("ExecuteModule", w.depth)
	if w.halted() || w.scriptingDisabled() {
		return
	}
	prev := w.currentScript
	w.currentScript = nil // currentScript is null for modules
	w.enter()
	if el != nil && !el.HasAttribute("src") {
		// every inline module script is its own module: the runtime's
		// module map is keyed by URL, and all inline modules share the
		// document URL, so give each a distinct key (the fragment does not
		// change how its relative imports resolve)
		w.inlineModules++
		if i := strings.IndexByte(url, '#'); i >= 0 {
			url = url[:i]
		}
		url += fmt.Sprintf("#inline-module-%d", w.inlineModules)
	}
	w.ignoreDestructiveWrites++ // every module script, inline or external
	_, err := w.rt.RunModule(url, src)
	w.ignoreDestructiveWrites--
	w.currentScript = prev
	if err != nil {
		w.reportException(err)
	}
	w.exit()
}

// CallFunction calls a JS function as a callback (reporting exceptions
// and performing a microtask checkpoint afterwards if outermost).
func (w *Window) CallFunction(fn js.Value, this js.Value, args ...js.Value) (js.Value, bool) {
	if w.halted() || !fn.IsCallable() {
		return js.Undefined, false
	}
	w.enter()
	v, err := w.rt.Call(fn, this, args...)
	if err != nil {
		if js.IsInterrupted(err) {
			// terminated (time limit, Stop, Close): the timer or animation
			// frame pass in progress ends here, as after Interrupt
			w.stopPass.Store(true)
		}
		w.reportException(err)
	}
	w.exit()
	return v, err == nil
}

// Post queues fn as a task on the event loop (goroutine-safe). The task
// is skipped if the window was closed and followed by a microtask
// checkpoint.
func (w *Window) Post(source string, fn func()) {
	w.host.PostTask(source, func() {
		if w.halted() {
			return
		}
		w.enter()
		func() {
			defer func() {
				if r := recover(); r != nil {
					w.consoleOut("error", fmt.Sprintf("internal error in task %s: %v", source, r))
				}
			}()
			fn()
		}()
		w.exit()
	})
}

// PerformMicrotaskCheckpoint drains the promise job queue (which also
// delivers MutationObserver records) and reports unhandled rejections.
//
// The windows of a frame tree share one event loop (agent.go): while
// script of another of them runs, the checkpoint is deferred until it
// ends, and a checkpoint also drains the deferred ones.
func (w *Window) PerformMicrotaskCheckpoint() {
	a := w.agent
	if a == nil {
		w.checkpointOwn()
		return
	}
	if a.busyFor(w) {
		a.deferCheckpoint(w)
		return
	}
	a.inCheckpoint = true
	defer func() { a.inCheckpoint = false }()
	w.checkpointOwn()
	if w.depth == 0 { // (a host call inside w's own script leaves the others waiting)
		a.drainDeferred()
	}
}

// checkpointOwn drains this window's own promise job queue.
func (w *Window) checkpointOwn() {
	defer w.guard("PerformMicrotaskCheckpoint", w.depth)
	if w.inCheckpoint || w.halted() {
		return
	}
	w.inCheckpoint = true
	defer func() { w.inCheckpoint = false }()
	for i := 0; i < 1000; i++ {
		if err := w.rt.RunJobsErr(); err != nil {
			w.reportException(err)
		}
		if len(w.pendingRejects) == 0 {
			break
		}
		rs := w.pendingRejects
		w.pendingRejects = nil
		for _, r := range rs {
			w.fireUnhandledRejection(r)
		}
		if !w.rt.PendingJobs() {
			break
		}
	}
	w.idbCheckpoint() // cleanup Indexed Database transactions (idb.go)
}

func (w *Window) fireUnhandledRejection(r rejection) {
	if w.mutedRejection(r.reason) {
		// HTML HostPromiseRejectionTracker: rejections of a muted classic
		// script (cross-origin, no CORS) are not tracked, so no
		// unhandledrejection event exposes the reason; console only
		w.consoleOut("error", "Uncaught (in promise) "+w.inspectError(r.reason))
		return
	}
	ev := dom.NewEvent("unhandledrejection", false, true)
	ev.Interface = "PromiseRejectionEvent"
	ev.IsTrusted = true
	ev.Detail = &EventData{Values: map[string]js.Value{"promise": r.promise.Value(), "reason": r.reason}}
	ev.TimeStamp = w.nowMS()
	if dom.DispatchTo(w, ev, w.invoke) {
		w.consoleOut("error", "Uncaught (in promise) "+w.inspectError(r.reason))
	}
}

// ---------------------------------------------------------------------------
// Error reporting

// mutedRejection approximates HTML's "running script is a muted classic
// script" check of HostPromiseRejectionTracker: the js runtime reports
// unhandled rejections after the fact, without the script that rejected,
// so a rejection is muted when its reason is an error object created in a
// muted script (the innermost frame of its stack). Reasons without a
// stack are not attributed (see webapi/TODO.md).
func (w *Window) mutedRejection(reason js.Value) bool {
	if w.fr == nil || len(w.fr.muted) == 0 {
		return false
	}
	o := reason.Object()
	if o == nil {
		return false
	}
	st, err := o.Get(w.rt, "stack")
	if err != nil || !st.IsString() {
		return false
	}
	lines := strings.Split(st.StringValue(), "\n")
	for i, l := range lines {
		if i > 64 {
			break
		}
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "at ") {
			continue
		}
		if m := stackLocRe.FindStringSubmatch(l); m != nil {
			return w.mutedScript(m[1])
		}
		return false
	}
	return false
}

var stackLocRe = regexp.MustCompile(`\(?([^\s()]+):(\d+):(\d+)\)?\s*$`)

// errorInfo extracts message/location from a script error.
func (w *Window) errorInfo(err error) (msg, file string, line, col int, val js.Value) {
	val = js.Undefined
	switch e := err.(type) {
	case *js.SyntaxError:
		return "Uncaught SyntaxError: " + e.Msg, e.File, e.Line, e.Col, e.Value
	case *js.Exception:
		val = e.Value
		msg = "Uncaught " + w.errorString(e.Value)
		for _, l := range strings.Split(e.Stack, "\n")[1:] {
			l = strings.TrimSpace(l)
			if !strings.HasPrefix(l, "at ") {
				continue
			}
			if m := stackLocRe.FindStringSubmatch(l); m != nil {
				file = m[1]
				line, _ = strconv.Atoi(m[2])
				col, _ = strconv.Atoi(m[3])
			}
			break
		}
		return
	}
	return "Uncaught " + err.Error(), "", 0, 0, val
}

// errorString is String(value) for errors, inspect() for other values.
func (w *Window) errorString(v js.Value) string {
	if o := v.Object(); o != nil {
		if s, err := w.rt.Call(w.helper("errToString"), js.Undefined, v); err == nil && s.IsString() {
			return s.StringValue()
		}
		return js.Inspect(w.rt, v)
	}
	if v.IsString() {
		return v.StringValue()
	}
	return js.Inspect(w.rt, v)
}

func (w *Window) inspectError(v js.Value) string {
	if o := v.Object(); o != nil {
		if st, err := o.Get(w.rt, "stack"); err == nil && st.IsString() && st.StringValue() != "" {
			return st.StringValue()
		}
	}
	return w.errorString(v)
}

// reportException implements "report an exception": an ErrorEvent is
// fired at the window; if not canceled, the error is printed.
func (w *Window) reportException(err error) {
	if err == nil {
		return
	}
	w.idbNoteException()
	if ie, ok := err.(*js.InterruptedError); ok {
		if w.wk != nil && w.wk.h.terminated.Load() {
			return // worker.terminate(): not an error
		}
		w.consoleOut("warn", fmt.Sprintf("Script terminated: %v", ie.Reason))
		return
	}
	msg, file, line, col, val := w.errorInfo(err)
	detail := ""
	if e, ok := err.(*js.Exception); ok && e.Stack != "" {
		if i := strings.IndexByte(e.Stack, '\n'); i >= 0 {
			detail = e.Stack[i:]
		}
	}
	if w.reportingError || w.closed {
		w.consoleOut("error", msg+detail)
		return
	}
	w.reportingError = true
	ev := dom.NewEvent("error", false, true)
	ev.Interface = "ErrorEvent"
	ev.IsTrusted = true
	ev.TimeStamp = w.nowMS()
	ev.Detail = &EventData{Message: msg, Filename: file, Lineno: line, Colno: col, Values: map[string]js.Value{"error": val}}
	if w.mutedScript(file) {
		// muted errors: a cross-origin classic script fetched without CORS
		// must not leak its contents through window.onerror
		ev.Detail = &EventData{Message: "Script error.", Values: map[string]js.Value{"error": js.Null}}
	}
	notCanceled := dom.DispatchTo(w, ev, w.invoke)
	w.reportingError = false
	if notCanceled {
		w.consoleOut("error", msg+detail)
		if w.wk != nil { // uncaught in a worker: the Worker object's error event
			w.wk.h.propagateError(ev.Detail.(*EventData))
		}
	}
}

// ReportError reports a Go-side error as an uncaught script error.
func (w *Window) ReportError(err error) { w.reportException(err) }

// consoleOut sends a line to the host console, enforcing the per-message
// size cap and the per-window message cap.
func (w *Window) consoleOut(level, s string) {
	defer func() { recover() }()
	cs := &w.consoleState
	if cs.emitted >= ConsoleMaxMessages {
		if !cs.dropped {
			cs.dropped = true
			w.host.Console("warn", ConsoleTruncatedNotice)
		}
		return
	}
	cs.emitted++
	w.host.Console(level, clipConsole(s, ConsoleMaxMessageBytes))
}

// ---------------------------------------------------------------------------
// Time

// nowMS is performance.now(): ms since the time origin.
// NowMS returns performance.now() (ms since the time origin), the
// timebase for RunAnimationFrameCallbacks.
func (w *Window) NowMS() float64 { return w.nowMS() }

func (w *Window) nowMS() float64 {
	return float64(w.host.Now().Sub(w.timeOrigin)) / float64(time.Millisecond)
}

// ---------------------------------------------------------------------------
// URLs

// docURL is the document URL.
func (w *Window) docURL() *url.URL {
	if w.wk != nil { // a worker global: the worker's script URL
		u := *w.wk.url
		return &u
	}
	if w.doc != nil && w.doc.URL != "" {
		// The browser's URL parser (net/url disagrees with it, and a
		// fallback to about:blank would make the document a secure
		// context); cached per document URL, callers get a copy.
		if w.docURLKey != w.doc.URL || w.docURLVal == nil {
			u, err := netload.ParseURL(w.doc.URL)
			if err != nil {
				u = &url.URL{Scheme: "about", Opaque: "invalid"} // opaque, not trustworthy
			}
			w.docURLKey, w.docURLVal = w.doc.URL, u
		}
		u := *w.docURLVal
		return &u
	}
	return &url.URL{Scheme: "about", Opaque: "blank"}
}

// secureContext reports whether w is a secure context (HTML "secure
// context"): a worker has its creator's flag; a window is one when its
// top-level creation URL is potentially trustworthy. A top-level
// about:blank (or about:srcdoc) document with a tuple origin, such as a
// popup's initial document, takes it from that origin, i.e. from its
// creator.
func (w *Window) secureContext() bool {
	if w.wk != nil {
		return w.wk.secure
	}
	top := w.topWindow()
	u := top.docURL()
	if strings.EqualFold(u.Scheme, "about") {
		if o := top.effOrigin(); !o.IsOpaque() {
			ou, err := netload.ParseURL(o.Serialize())
			return err == nil && netload.IsPotentiallyTrustworthy(ou)
		}
	}
	return netload.IsPotentiallyTrustworthy(u)
}

// baseURL is the base URL for resolving relative URLs (dom caches the
// document base URL until a <base> element or the document URL changes).
func (w *Window) baseURL() *url.URL {
	u := w.host.BaseURL()
	if u == nil && w.doc != nil {
		u = w.doc.BaseURL()
	}
	if u == nil {
		u = w.docURL()
	}
	c := *u
	return &c
}

// resolveURL resolves ref against the base URL.
func (w *Window) resolveURL(ref string) (*url.URL, error) {
	return netload.Resolve(w.baseURL(), ref)
}

// origin is the serialized effective origin of the document ("null" for
// opaque origins). Use effOrigin for security decisions.
func (w *Window) origin() string { return w.effOrigin().Serialize() }

// ---------------------------------------------------------------------------
// Modules

type moduleLoader struct{ w *Window }

func (m *moduleLoader) ResolveModule(spec, referrer string) (string, error) {
	base := m.w.baseURL()
	if referrer != "" && m.w.mutedScript(referrer) {
		// HTML "create a classic script": the base URL of a script with
		// muted errors is about:blank, against which no relative
		// specifier resolves (and no import map scope matches)
		if strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
			return "", fmt.Errorf("Failed to resolve module specifier %q", spec)
		}
		referrer = "about:blank"
	}
	if referrer != "" {
		if u, err := netload.ParseURL(referrer); err == nil {
			base = u
		}
	}
	norm, urlLike := urlLikeSpecifier(spec, base)
	if !urlLike {
		norm = spec
	}
	if u, ok := m.w.imports.resolve(norm, referrer); ok {
		return u, nil
	}
	if !urlLike {
		return "", fmt.Errorf("Failed to resolve module specifier %q", spec)
	}
	return norm, nil
}

// LoadModule fetches a module of the graph (static import, dynamic
// import(), import-map target) in CORS mode with the strict MIME type
// check (security.go).
func (m *moduleLoader) LoadModule(u string) (string, error) { return m.w.loadModuleSource(u) }

// PrefetchModule implements js.AsyncModuleHost: import() fetches its
// graph without blocking the event loop (modulegraph.go).
func (m *moduleLoader) PrefetchModule(u string, done func()) bool {
	return m.w.prefetchDynamic(u, done)
}
