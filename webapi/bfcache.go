package webapi

// Back/forward cache support (HTML "fully active" and the bfcache
// eligibility rules of Chromium). The engine keeps the documents of a page
// it navigates away from alive and frozen when they are eligible; it asks
// the window what blocks caching (BFCacheBlockers), freezes it (SetFrozen)
// and fires the page transition events with persisted=true
// (FirePageTransition).
//
// While a window is frozen no script runs in it: halted() reports true, so
// script execution, callbacks, posted tasks, timers and microtask
// checkpoints are refused (the engine also queues the tasks of frozen
// documents instead of running them). An attempt to run script anyway, a
// BroadcastChannel message, or an IndexedDB versionchange event aimed at a
// frozen window asks the engine to evict the document from the cache
// (BFCacheEvictor), as Chromium does.
//
// The page's dedicated workers are frozen with it: a worker parks at its
// next task boundary, and one that starts network activity (fetch, XHR,
// sendBeacon, WebSocket, importScripts, a font load) while frozen is
// parked inside that call until the page is thawed or evicted. Chromium
// pauses a worker even inside a long task (a V8 interrupt); script here
// cannot be suspended mid-task, so a worker still running script
// workerFreezeGrace after the freeze evicts the page from the cache
// instead, which terminates the worker.

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/js"
)

// BFCacheEvictor is an optional Host extension: EvictFromBFCache asks the
// engine to evict the window's (frozen) document from the back/forward
// cache, with a NotRestoredReasons reason string. Goroutine-safe.
type BFCacheEvictor interface {
	EvictFromBFCache(reason string)
}

// bfWindowState is a window's back/forward cache state.
type bfWindowState struct {
	frozen    atomic.Bool  // the document is in the back/forward cache
	evicted   atomic.Bool  // an eviction was requested (once per freeze)
	fetches   atomic.Int32 // fetch() requests on the network
	xhrs      atomic.Int32 // XMLHttpRequests on the network
	sockets   int          // WebSockets not closed (loop goroutine)
	jsNoStore atomic.Bool  // a fetch()/XHR response had Cache-Control: no-store
	nrr       *js.Object   // the notRestoredReasons object (notRestoredReasons)
}

// frozenNow reports whether the window (or dedicated worker's owning
// page) is frozen (goroutine-safe).
func (w *Window) frozenNow() bool {
	if w.bf.frozen.Load() {
		return true
	}
	if w.wk != nil && w.wk.sw == nil && w.wk.h != nil && w.wk.h.group != nil {
		return w.wk.h.group.frozenWait() != nil
	}
	return false
}

// bfEvict asks the host to evict the frozen window's document
// (goroutine-safe; once per freeze). Dedicated workers forward to their
// owning top-level window.
func (w *Window) bfEvict(reason string) {
	if w.wk != nil && w.wk.sw == nil && w.wk.h != nil && w.wk.h.top != nil {
		w.wk.h.top.bfEvict(reason)
		return
	}
	if !w.bf.frozen.Load() || !w.bf.evicted.CompareAndSwap(false, true) {
		return
	}
	if ev, ok := w.host.(BFCacheEvictor); ok {
		ev.EvictFromBFCache(reason)
	}
}

// bfHalted is the frozen part of halted(): script must not run in a
// frozen window; an attempt evicts the document.
func (w *Window) bfHalted() bool {
	if !w.bf.frozen.Load() {
		return false
	}
	w.bfEvict("javascript-execution")
	return true
}

// SetFrozen freezes or unfreezes the window for the back/forward cache.
// The top-level window of a page also freezes the page's dedicated
// workers (all frames share them).
func (w *Window) SetFrozen(frozen bool) {
	if w.closed || w.wk != nil {
		return
	}
	w.bf.frozen.Store(frozen)
	if !frozen {
		w.bf.evicted.Store(false)
	}
	w.swClient.SetFrozen(frozen) // frozen clients are hidden from service workers (sw_registry.go)
	w.mediaFreeze(frozen)        // media.go: pause playback, stop decoding
	if w.msg != nil && w.msg.grp != nil {
		g := w.msg.grp
		gen := g.setFrozen(frozen)
		if frozen {
			time.AfterFunc(workerFreezeGrace, func() {
				if g.busyAfterFreeze(gen) {
					w.bfEvict("masked")
				}
			})
		}
	}
}

// workerFreezeGrace is how long the dedicated workers of a page entering
// the back/forward cache may take to park before the page is evicted.
const workerFreezeGrace = 100 * time.Millisecond

// FirePageTransition fires pageshow or pagehide with the given persisted
// flag (the engine's bfcache path; FireLifecycle fires them with false).
func (w *Window) FirePageTransition(name string, persisted bool) {
	defer w.guard("FirePageTransition", w.depth)
	if w.halted() || w.doc == nil {
		return
	}
	w.FireEventData(w, name, "PageTransitionEvent", false, false, &EventData{Persisted: persisted})
}

// FireDocumentEvent fires a simple event at the document (Page Lifecycle
// "freeze" and "resume").
func (w *Window) FireDocumentEvent(name string) {
	defer w.guard("FireDocumentEvent", w.depth)
	if w.halted() || w.doc == nil {
		return
	}
	w.FireEvent(w.doc, name, false, false)
}

// BFCacheBlockers returns why the window's document cannot enter the
// back/forward cache now, as NotRestoredReasons reason strings (nil:
// nothing in this window blocks it). Frames are asked separately.
func (w *Window) BFCacheBlockers() []string {
	if w.closed {
		return []string{"masked"}
	}
	var r []string
	if w.listeners.HasType("unload") {
		// Chromium on desktop reports an unload listener as "masked" (the
		// reason it would give, "unload-listener", is withheld)
		r = append(r, "masked")
	}
	if w.bf.sockets > 0 {
		r = append(r, "websocket")
	}
	if w.bf.fetches.Load() > 0 {
		r = append(r, "outstanding-network-request-fetch")
	}
	if w.bf.xhrs.Load() > 0 {
		r = append(r, "outstanding-network-request-xhr")
	}
	if w.eventSourcesOpen() { // eventsource.go
		r = append(r, "outstanding-network-request-others")
	}
	if w.idbBusy() {
		r = append(r, "indexeddb-event")
	}
	if w.rtcBlocksBFCache() {
		r = append(r, "webrtc") // an open RTCPeerConnection (closed ones do not block)
	}
	if w.hasActiveAudioWorklets() {
		r = append(r, "masked")
	}
	return r
}

// idbBusy reports an unfinished IndexedDB transaction (a versionchange
// upgrade included) or a pending open/delete request: they would hold
// locks that other pages wait for while the document is frozen.
func (w *Window) idbBusy() bool {
	s := w.idb
	if s == nil {
		return false
	}
	for db := range s.dbs {
		if db.upgradeTx != nil && db.upgradeTx.state != txFinished {
			return true
		}
		for t := range db.txs {
			if t.state != txFinished {
				return true
			}
		}
	}
	if a := s.agent; a != nil {
		a.mu.Lock()
		n := len(a.reqs)
		a.mu.Unlock()
		if n > 0 {
			return true
		}
	}
	return false
}

// JSNetworkNoStore reports whether a fetch() or XMLHttpRequest of the
// window received a response with Cache-Control: no-store (Chromium then
// never restores a no-store document: "...-with-js-network-request").
func (w *Window) JSNetworkNoStore() bool { return w.bf.jsNoStore.Load() }

// noteNoStore records a fetch()/XHR response's Cache-Control.
func (w *Window) noteNoStore(r *netResponse) {
	if r == nil || r.header == nil {
		return
	}
	if v, ok := r.header.getRaw("cache-control"); ok {
		for _, d := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(d), "no-store") {
				w.bf.jsNoStore.Store(true)
			}
		}
	}
}

// trackNet counts a fetch()/XHR request on the network; the returned
// function ends it (idempotent).
func (w *Window) trackNet(initiator string) func() {
	var c *atomic.Int32
	switch initiator {
	case "fetch":
		c = &w.bf.fetches
	case "xmlhttprequest":
		c = &w.bf.xhrs
	default:
		return func() {}
	}
	c.Add(1)
	var once sync.Once
	return func() { once.Do(func() { c.Add(-1) }) }
}

// ---------------------------------------------------------------------------
// Worker freezing (workerGroup is the page's worker budget, worker.go)

// setFrozen freezes or thaws every worker of the group. It returns the
// freeze generation.
func (g *workerGroup) setFrozen(frozen bool) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if frozen && g.thaw == nil {
		g.thaw = make(chan struct{})
		g.freezes++
	} else if !frozen && g.thaw != nil {
		close(g.thaw)
		g.thaw = nil
	}
	return g.freezes
}

// busyAfterFreeze reports whether the group is still in freeze
// generation gen and a worker of it may still be running script.
func (g *workerGroup) busyAfterFreeze(gen uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.thaw != nil && g.freezes == gen && g.running > 0
}

// enterRun and leaveRun bracket the stretches in which a worker goroutine
// may run script (everything but waiting for tasks, for a thaw, or in
// freezeGate).
func (g *workerGroup) enterRun() {
	g.mu.Lock()
	g.running++
	g.mu.Unlock()
}

func (g *workerGroup) leaveRun() {
	g.mu.Lock()
	if g.running > 0 {
		g.running--
	}
	g.mu.Unlock()
}

// errWorkerTerminated is the error of a worker request abandoned because
// the worker was terminated while parked in freezeGate.
var errWorkerTerminated = &netError{msg: "the worker was terminated"}

// freezeGate parks a worker goroutine that is about to start network
// activity while its page is in the back/forward cache, until the page is
// thawed or the worker terminated (Chromium pauses frozen workers; a
// worker must not keep sending credentialed requests for a page the user
// left). It reports false if the worker was terminated. No-op outside
// workers. Worker goroutine.
func (w *Window) freezeGate() bool {
	if w.wk == nil {
		return true
	}
	h := w.wk.h
	for {
		if h.terminated.Load() {
			return false
		}
		thaw := h.group.frozenWait()
		if thaw == nil {
			return true
		}
		h.group.leaveRun()
		select {
		case <-thaw:
		case <-h.loop.stop:
		}
		h.group.enterRun()
	}
}

// frozenWait returns a channel closed when the group is thawed, or nil if
// it is not frozen.
func (g *workerGroup) frozenWait() <-chan struct{} {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.thaw
}

// notRestoredReasons is PerformanceNavigationTiming.notRestoredReasons:
// null unless the engine reported reasons for a back_forward navigation;
// otherwise a NotRestoredReasons object for the top-level document
// (frames are not reported: children is empty).
func (w *Window) notRestoredReasons() js.Value {
	nr := w.perf.navHost.NotRestored
	if nr == nil {
		return js.Null
	}
	if w.bf.nrr == nil {
		reasons := make([]js.Value, 0, len(nr.Reasons))
		for _, r := range nr.Reasons {
			d := w.PlainObject("reason", r)
			w.callHelper("freeze", d.Value())
			reasons = append(reasons, d.Value())
		}
		u := js.Null
		if w.doc != nil {
			u = Str(w.doc.URL)
		}
		ra := w.NewArray(reasons...)
		w.callHelper("freeze", ra)
		ch := w.NewArray()
		w.callHelper("freeze", ch)
		o := w.PlainObject("src", js.Null, "id", js.Null, "url", u, "name", js.Null, "reasons", ra, "children", ch)
		w.callHelper("freeze", o.Value())
		w.bf.nrr = o
	}
	return w.bf.nrr.Value()
}
