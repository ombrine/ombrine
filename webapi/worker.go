package webapi

// Dedicated workers, parent side: the Worker interface, the per-page
// worker budget and the handle shared by the creating agent and the
// worker's goroutine. The worker side (global scope, event loop, script
// loading) is in worker_scope.go.
//
// Lifetime: a worker runs until worker.terminate(), self.close(), or the
// close of the agent that created it (Window.Close of its document on
// navigation or page close, or the termination of a parent worker), which
// terminates it. terminate interrupts running JS at once (js
// Runtime.Interrupt), cancels the worker's fetches and stops its event
// loop; its goroutine then closes the worker's Window and exits.
//
// Origins: the script URL must be same-origin with the creator, or a
// blob: URL (of the creator's origin; the worker inherits it) or a data:
// URL (the worker gets a fresh opaque origin). It is fetched with
// internal/secfetch in "same-origin" mode, so redirects cannot leave the
// origin.

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/gfx/text"
	"browser/internal/csp"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
)

// Worker resource defaults (see Options).
const (
	DefaultMaxWorkers = 16
	// DefaultMaxWorkersIsolated is the default for cross-origin isolated
	// pages, whose shared-memory thread pools start many workers at once
	DefaultMaxWorkersIsolated = 64
	DefaultWorkerMemoryLimit  = 256 << 20
)

// workerQueueFactor bounds the workers waiting for a slot: a page may
// create up to MaxWorkers*workerQueueFactor workers beyond the live ones,
// which start in creation order as live workers exit (as Firefox queues
// workers over its limit; Chromium has no small limit, and pages such as
// JetStream's bomb-workers start 26 at once and wait for all of them).
const workerQueueFactor = 16

// Bounds on the creator-supplied strings a worker handle keeps in Go
// memory, outside the JS heap (security re-audit W1). Chromium has no
// limit on WorkerOptions.name; a name over workerMaxName bytes (UTF-8)
// throws. Queued workers also count bytes: their names and script URLs
// (a data: URL holds the whole script) plus workerHandleCost each, at
// most workerQueueMaxBytes together (one queued worker is always
// allowed, as a live one would be).
const (
	workerMaxName       = 64 << 10
	workerQueueMaxBytes = 16 << 20
	workerHandleCost    = 4 << 10
)

// workerGroup is a page's worker budget, shared by its windows and
// (nested) workers.
type workerGroup struct {
	mu      sync.Mutex
	n       int
	max     int
	thaw    chan struct{}   // non-nil while frozen (back/forward cache, bfcache.go)
	running int             // worker goroutines that may be running script (bfcache.go)
	freezes uint64          // freeze generation (bfcache.go)
	queue   []*workerHandle // created workers waiting for a slot (FIFO)
	qbytes  int64           // queueCost of the queued workers
}

func (g *workerGroup) acquire() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n >= g.max {
		return false
	}
	g.n++
	return true
}

// enqueue makes h wait for a slot; false if the queue is full (in
// workers or in bytes).
func (g *workerGroup) enqueue(h *workerHandle) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.queue) >= g.max*workerQueueFactor || len(g.queue) > 0 && g.qbytes+h.queueCost > workerQueueMaxBytes {
		return false
	}
	g.queue = append(g.queue, h)
	g.qbytes += h.queueCost
	return true
}

// queued returns the number of queued workers and their queueCost
// (tests).
func (g *workerGroup) queued() (int, int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.queue), g.qbytes
}

// release frees a live worker's slot, or hands it to the first queued
// worker (which then starts; a queued worker terminated in the meantime
// exits at once and passes the slot on).
func (g *workerGroup) release() {
	g.mu.Lock()
	if len(g.queue) > 0 {
		h := g.queue[0]
		g.queue[0] = nil
		g.queue = g.queue[1:]
		g.qbytes -= h.queueCost
		g.mu.Unlock()
		go h.run()
		return
	}
	if g.n > 0 {
		g.n--
	}
	g.mu.Unlock()
}

// live returns the number of live workers.
func (g *workerGroup) live() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n
}

// workerBudget returns the page's worker group.
func (w *Window) workerBudget() *workerGroup {
	if w.wk != nil {
		return w.wk.h.group
	}
	top := w.topWindow()
	if top.msg == nil {
		top = w
	}
	if top.msg.grp == nil {
		max := top.opts.MaxWorkers
		if max == 0 {
			max = DefaultMaxWorkers
			if top.CrossOriginIsolated() {
				// thread pools of isolated pages (Emscripten pthreads:
				// ffmpeg.wasm starts 32 workers and waits for all)
				max = DefaultMaxWorkersIsolated
			}
		}
		top.msg.grp = &workerGroup{max: max}
	}
	return top.msg.grp
}

// LiveWorkers returns the number of live dedicated workers of the page
// the window belongs to (tests, devtools).
func (w *Window) LiveWorkers() int {
	if w.msg == nil {
		return 0
	}
	return w.workerBudget().live()
}

// workerObj is a Worker object (the creator's side of a worker).
type workerObj struct {
	Target
	w *Window
	h *workerHandle // nil if the worker was never started
}

// workerConfig is everything the worker goroutine needs, computed by the
// creator on its own goroutine.
type workerConfig struct {
	url           *url.URL      // script URL (fragment kept)
	blob          *blobURLEntry // blob: script URL: its entry when the constructor ran
	module        bool
	name          string
	credentials   secfetch.Credentials
	origin        origin.Origin        // the worker's origin
	creatorOrigin origin.Origin        // request origin of the script fetch
	creatorBlob   blobClient           // the creator's storage identity (blob: script URLs, network_blob.go)
	creatorURL    *url.URL             // initiator / referrer of the script fetch
	creatorRefURL *url.URL             // ReferrerSourceHost override (about:srcdoc)
	creatorNoRef  bool                 // opaque origin / no referrer
	creatorSpace  netload.AddressSpace // the creator's IP address space (Window.addrSpace)
	topURL        *url.URL             // top-level document URL
	siteCookies   *url.URL             // the creator's site for cookies (document.go)
	crossSite     bool                 // the creator's crossSiteAncestor (crosssite.go)
	partition     string               // top-level site (storage key)
	bucket        StorageBucket        // storage bucket (IndexedDB); nil for opaque origins
	secure        bool                 // isSecureContext
	loader        *netload.Loader
	fonts         *text.FontDB
	opts          Options
	nb            *netBudget // the creating page's network budget (netbudget.go)
	creatorCSP    *csp.List  // the creator's CSP list (inherited by blob: and data: workers)
	// creatorRefPolicy: the creator's referrer policy (the script fetch's;
	// inherited by blob: and data: workers, referrer.go)
	creatorRefPolicy string
	useGPU           bool // the creator's GPU WebGL decision (webgl_gpu.go)
	// noPlatformVideo: the creator's site may not use hardware/OS video
	// codecs (hwvideo_policy.go; WebCodecs in the worker)
	noPlatformVideo bool
	// canvasShared: the creating page's canvas budget (offscreen_xfer.go)
	canvasShared *canvasShared
	clusterID    uint64 // browsing context group identity (isolation.go)
}

// workerHandle links a Worker object and its worker. Fields are
// goroutine-safe unless noted.
type workerHandle struct {
	parent  *Window    // the creating agent (only Post is used off its goroutine)
	top     *Window    // owning top-level window, captured on creator's goroutine (bfEvict)
	obj     *workerObj // creator's goroutine only
	outside *portCore  // the Worker object's implicit port
	inside  *portCore  // the worker global's implicit port
	group   *workerGroup
	loop    *workerLoop
	cfg     workerConfig
	done    chan struct{} // closed when the worker goroutine has exited
	// queueCost: the bytes the handle holds while queued (workerGroup)
	queueCost int64

	terminated atomic.Bool
	mu         sync.Mutex
	rt         *js.Runtime
	cancel     context.CancelFunc
}

func (w *Window) installWorker() {
	if w.opts.MaxWorkers < 0 {
		return // workers disabled: Worker stays undefined
	}
	wc := w.DefineClass("Worker", "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		raw := w.ttValue(c, c.Arg(0), ttScriptURL, false, "Worker constructor", "Failed to construct 'Worker': ") // trustedtypes.go
		u, err := w.resolveURLEnc(raw)
		if err != nil {
			c.DOMError("SyntaxError", "Failed to construct 'Worker': The URL '"+raw+"' is invalid.")
		}
		typ, name, cred := "classic", "", "same-origin"
		if o := c.Obj(1); o != nil { // WorkerOptions, lexicographic order
			if v := c.Get(o, "credentials"); !v.IsUndefined() {
				cred = w.toStr(v)
				if cred != "omit" && cred != "same-origin" && cred != "include" {
					c.TypeError("Failed to construct 'Worker': Failed to read the 'credentials' property from 'WorkerOptions': The provided value '%s' is not a valid enum value of type RequestCredentials.", cred)
				}
			}
			if v := c.Get(o, "name"); !v.IsUndefined() {
				name = w.toStr(v)
				if len(name) > workerMaxName {
					c.DOMError("QuotaExceededError", fmt.Sprintf("Failed to construct 'Worker': The worker name is longer than %d bytes.", workerMaxName))
				}
			}
			if v := c.Get(o, "type"); !v.IsUndefined() {
				typ = w.toStr(v)
				if typ != "classic" && typ != "module" {
					c.TypeError("Failed to construct 'Worker': Failed to read the 'type' property from 'WorkerOptions': The provided value '%s' is not a valid enum value of type WorkerType.", typ)
				}
			}
		} else if !c.Arg(1).IsNullish() {
			c.TypeError("Failed to construct 'Worker': The provided value is not of type 'WorkerOptions'.")
		}
		creator := w.effOrigin()
		var org origin.Origin
		switch strings.ToLower(u.Scheme) {
		case "data":
			org = origin.NewOpaque()
		case "blob":
			org = creator // the blob URL store checks it was created by this origin
		default:
			if !origin.SameOriginURL(creator, u) {
				c.DOMError("SecurityError", "Failed to construct 'Worker': Script at '"+redactForConsole(u)+"' cannot be accessed from origin '"+creator.Serialize()+"'.")
			}
			org = creator
		}
		obj := &workerObj{w: w}
		obj.SetJSObject(c.This.Object())
		c.This.Object().SetHost(obj)

		// CSP worker-src (fallbacks child-src, script-src, default-src):
		// no exception, an error event from a task (Chromium)
		if !w.cspAllowsRequest(csp.WorkerSrc, u) {
			w.Post("dom-manipulation", func() { w.FireEvent(obj, "error", false, false) })
			return js.Undefined
		}
		grp := w.workerBudget()
		if w.msgDead() {
			w.Post("dom-manipulation", func() { w.FireEvent(obj, "error", false, false) })
			return js.Undefined
		}
		start := grp.acquire()
		refURL, noRef := w.referrerSource()
		cfg := workerConfig{url: u, module: typ == "module", name: name, credentials: secfetch.CredSameOrigin,
			origin: org, creatorOrigin: creator, creatorURL: w.docURL(), creatorRefURL: refURL, creatorNoRef: noRef, creatorSpace: w.addrSpace(), topURL: w.topDocURL(),
			secure: w.secureContext(), loader: w.host.Loader(), fonts: w.host.Fonts(),
			nb: w.netBudget(), creatorCSP: w.CSPList(), creatorRefPolicy: w.docReferrerPolicy(),
			useGPU: w.webglGPUAllowed(), noPlatformVideo: w.noPlatformVideo(), clusterID: w.clusterID}
		if w.wk == nil {
			if top := w.topWindow(); top != nil && top.clusterID != 0 {
				cfg.clusterID = top.clusterID
			}
		}
		if w.wk != nil {
			cfg.partition, cfg.secure = w.wk.partition, w.wk.secure
		} else {
			cfg.partition = w.storagePartition() // crosssite.go
		}
		if !org.IsOpaque() && org.Key() == creator.Key() {
			cfg.bucket = w.storageBucket()
		}
		// a worker's requests have its creator's site for cookies: that of
		// the creating document (null in a cross-site frame), inherited by
		// nested workers. Opaque data: workers are always cross-site.
		if org.IsOpaque() {
			cfg.siteCookies = crossSiteForCookies()
			cfg.crossSite = true
		} else {
			if du := w.docURL(); du != nil {
				cfg.siteCookies = w.siteForCookies(du)
			} else {
				cfg.siteCookies = crossSiteForCookies()
			}
			cfg.crossSite = w.crossSiteAncestor() // crosssite.go: the worker's requests inherit it
		}
		if cfg.module {
			switch cred {
			case "omit":
				cfg.credentials = secfetch.CredOmit
			case "include":
				cfg.credentials = secfetch.CredInclude
			}
		}
		if strings.EqualFold(u.Scheme, "blob") {
			// the URL record keeps its blob URL entry (URL parser):
			// revokeObjectURL right after new Worker() must not fail
			cfg.creatorBlob = w.blobClient()
			cfg.blob = lookupBlobURLFor(u.String(), cfg.creatorBlob)
		}
		cfg.opts = w.workerOptions()
		if w.cv != nil {
			cfg.canvasShared = w.cv.shared
		}
		if strings.EqualFold(u.Scheme, "data") {
			// HTML: a data: URL worker is never cross-origin isolated
			// (it keeps the owner's embedder policy: a local scheme)
			cfg.opts.CrossOriginIsolated = false
		}
		var topWin *Window
		if w.wk != nil && w.wk.h != nil {
			topWin = w.wk.h.top
		} else {
			topWin = w.topWindow()
		}
		h := &workerHandle{parent: w, top: topWin, obj: obj, outside: &portCore{}, inside: &portCore{}, group: grp,
			loop: newWorkerLoop(), cfg: cfg, done: make(chan struct{}),
			queueCost: workerHandleCost + int64(len(name)+len(raw))}
		entangle(h.outside, h.inside)
		h.outside.setOwner(w, obj)
		h.outside.enable()
		obj.h = h
		if !start && !grp.enqueue(h) {
			obj.h = nil
			closePorts([]*portCore{h.outside, h.inside})
			w.consoleOut("warn", fmt.Sprintf("Worker %s was not started: a page may run at most %d workers and queue %d more (%d MiB of names and script URLs).", redactForConsole(u), grp.max, grp.max*workerQueueFactor, workerQueueMaxBytes>>20))
			w.Post("dom-manipulation", func() { w.FireEvent(obj, "error", false, false) })
			return js.Undefined
		}
		w.msg.wmu.Lock()
		w.msg.wks = append(w.msg.wks, h)
		w.msg.wmu.Unlock()
		if start {
			go h.run()
		}
		return js.Undefined
	}, 1)
	oh := func(c *Call) *workerObj { return HostAs[*workerObj](c) }
	wc.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		o := oh(c)
		m, err := w.serializeMessage(c.Arg(0), c.postOptions())
		c.Check(err)
		if o.h == nil {
			m.discard()
			return js.Undefined
		}
		w.postOn(o.h.outside, m)
		return js.Undefined
	})
	wc.Method("terminate", 0, func(c *Call) js.Value {
		if o := oh(c); o.h != nil {
			o.h.terminate()
		}
		return js.Undefined
	})
	wc.Handlers("message", "messageerror", "error")
}

// workerOptions derives the Options of a worker created by w.
func (w *Window) workerOptions() Options {
	o := w.opts
	if o.UserAgent == "" {
		if ld := w.host.Loader(); ld != nil && ld.UserAgent != "" {
			o.UserAgent = ld.UserAgent
		}
	}
	o.TimeLimit = o.WorkerTimeLimit
	if o.TimeLimit <= 0 {
		o.TimeLimit = -1
	}
	o.MemoryLimit = o.WorkerMemoryLimit
	if o.MemoryLimit == 0 {
		o.MemoryLimit = DefaultWorkerMemoryLimit
	}
	return o
}

// terminate implements "terminate a worker" (any goroutine): the ports
// are closed (queued messages in both directions are dropped), running
// JS is interrupted and the worker's event loop stops.
func (h *workerHandle) terminate() {
	if h.terminated.Swap(true) {
		return
	}
	closePorts([]*portCore{h.outside, h.inside})
	h.mu.Lock()
	rt, cancel := h.rt, h.cancel
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if rt != nil {
		rt.Interrupt("worker terminated")
		go h.keepInterrupting(rt)
	}
	h.loop.shutdown()
}

// workerReinterrupt is the period at which a terminated worker's runtime
// is interrupted again until its goroutine has exited.
const workerReinterrupt = 2 * time.Millisecond

// keepInterrupting re-arms the interrupt of a terminated worker's runtime
// until the worker goroutine exits. js Runtime.Interrupt only lasts until
// the current outermost engine entry returns, and a worker has no time
// limit: without this, the next entry (a queued microtask, the next
// animation frame callback or timer of the same pass, the next listener
// of an event) would run unbounded. The worker's entry points also stop
// on h.terminated (Window.halted), so this rarely fires more than once.
func (h *workerHandle) keepInterrupting(rt *js.Runtime) {
	t := time.NewTicker(workerReinterrupt)
	defer t.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-t.C:
			rt.Interrupt("worker terminated")
		}
	}
}

// finish runs when the worker goroutine exits.
func (h *workerHandle) finish() {
	h.inside.close()
	h.loop.shutdown()
	h.group.release()
	if ms := h.parent.msg; ms != nil {
		ms.wmu.Lock()
		for i, x := range ms.wks {
			if x == h {
				ms.wks = withoutAt(ms.wks, i)
				break
			}
		}
		ms.wmu.Unlock()
	}
	close(h.done)
}

// terminateWorkers terminates every worker w created (Window.Close).
func (w *Window) terminateWorkers() {
	ms := w.msg
	ms.wmu.Lock()
	list := append([]*workerHandle(nil), ms.wks...)
	ms.wmu.Unlock()
	for _, h := range list {
		h.terminate()
	}
}

// fireLoadError fires a simple error event at the Worker object (script
// fetch, MIME, module graph failures).
func (h *workerHandle) fireLoadError() {
	if h.terminated.Load() {
		return
	}
	p := h.parent
	p.Post("dom-manipulation", func() {
		if !h.terminated.Load() {
			p.FireEvent(h.obj, "error", false, true) // cancelable, as in Chromium
		}
	})
}

// propagateError queues the ErrorEvent for an exception the worker did
// not handle at the Worker object; if that one is not canceled either,
// the error is reported in the creator's global scope as if uncaught
// there (HTML "runtime script errors" in workers), which for a creating
// worker repeats the propagation one level up.
func (h *workerHandle) propagateError(d *EventData) {
	// (an AudioWorklet realm, webaudio_worklet.go, has no Worker object:
	// its errors go to the console only)
	if d == nil || h.obj == nil || h.terminated.Load() {
		return
	}
	msg, file, line, col := d.Message, d.Filename, d.Lineno, d.Colno
	p := h.parent
	p.Post("dom-manipulation", func() {
		if h.terminated.Load() {
			return
		}
		ed := &EventData{Message: msg, Filename: file, Lineno: line, Colno: col, Values: map[string]js.Value{"error": js.Null}}
		if p.FireEventData(h.obj, "error", "ErrorEvent", false, true, ed) {
			p.reportWorkerError(msg, file, line, col)
		}
	})
}

// reportWorkerError reports an error propagated from a worker in its
// creator p: an ErrorEvent at p's global scope (window.onerror); a worker
// p propagates it further if not canceled. The console message was
// already printed by the worker that threw.
func (p *Window) reportWorkerError(msg, file string, line, col int) {
	if p.reportingError {
		return
	}
	ed := &EventData{Message: msg, Filename: file, Lineno: line, Colno: col, Values: map[string]js.Value{"error": js.Null}}
	p.reportingError = true
	notCanceled := p.FireEventData(p, "error", "ErrorEvent", false, true, ed)
	p.reportingError = false
	if notCanceled && p.wk != nil {
		p.wk.h.propagateError(ed)
	}
}

// waitWorkersForTest waits until every worker goroutine created by w has
// exited (tests).
func (w *Window) waitWorkersForTest(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if w.msg == nil || w.workerBudget().live() == 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}
