package engine

// Back/forward cache (HTML session history: a document that is not fully
// active stays alive in its history entry; Chromium's BackForwardCache
// eligibility and eviction rules).
//
// When a navigation commits a new top-level document and the old one
// stays in the session history (a new entry is pushed, or another entry
// is traversed to), the old document is kept alive and frozen instead of
// unloaded if nothing blocks it (bfBlockers): pagehide fires with
// persisted=true, then visibilitychange (hidden) and the Page Lifecycle
// freeze event, in every document of its frame tree; then every window is
// frozen (webapi Window.SetFrozen: no script runs, dedicated workers stop
// at their next task boundary). A frozen document is not current: its
// timers, animation frames, CSS and image animations are not run (they
// only run for Page.allDocs), and the tasks posted for it (network
// completions, posted messages, idle work) are queued on its cache entry
// (runTask -> bfDefer) and run, in order, after it is restored.
//
// Back/Forward to the entry of a cached document restores it without a
// network fetch: the current document is cached or unloaded as for any
// navigation, the cached one becomes current again with its DOM, JS heap,
// scroll positions and focus, resume, visibilitychange (visible) and
// pageshow with persisted=true fire, and the queued tasks run.
//
// Eviction (the document is destroyed without unload events, and the
// reason is recorded on its history entries for notRestoredReasons):
// more than bfMaxEntries entries per page, more than bfProcBudget bytes in
// the process (bfBytes: JS heap and code, decoded images and fonts, DOM,
// style and layout; the JS heaps are measured before an entry is evicted
// for that: bfMeasure; the user's setting and recent memory pressure
// lower both bounds, and the setting can turn the cache off: bfLimits,
// bfbudget.go), bfTimeout after it was frozen (phones: three
// entries and three minutes, mobilemem.go), process memory pressure
// (the live heap near the soft limit, or the system's report:
// TrimMemory),
// too many queued tasks, an attempt to run script in it, a
// BroadcastChannel message or an IndexedDB versionchange event for it
// (webapi/bfcache.go), cookies or site data cleared (about:settings), its
// history entries pruned, and page close. Under image-budget pressure of
// the current document, cached documents' decoded bitmaps are discarded
// first (makeImageRoom); they are decoded again when painted.

import (
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"weak"

	"browser/internal/gctune"
	"browser/js"
	"browser/layout"
	"browser/netload"
	"browser/webapi"
)

// Cache bounds (Chromium: 6 entries, 600 s). Variables for tests.
//
// Like Chromium there is no byte budget per page: news front pages hold
// 160-520 MB of live JS heap (the Washington Post 523 MB, measured), and
// Chromium keeps them; the process budget and memory pressure bound the
// total.
var (
	bfEnabled     = true
	bfMaxEntries  = 6
	bfTimeout     = 10 * time.Minute
	bfMaxDeferred = 4096 // tasks queued for a frozen document before it is evicted
	// bfProcBudget is scaled to physical memory at init; what is enforced
	// is bfLimits (bfbudget.go: the user's setting, memory pressure)
	bfProcBudget = pick64(1<<30, 192<<20)
	// an entry over the byte budget is measured (JS heap reachability walk,
	// off the event loop) bfMeasureWait after that is found, before it is
	// evicted
	bfMeasureWait = 50 * time.Millisecond
	// bfWalkHook, if set, runs on the walking goroutine before a walk
	// (tests)
	bfWalkHook func()
)

var (
	bfProcBytes  atomic.Int64  // estimated bytes of every cached document in the process
	bfClearEpoch atomic.Uint64 // bumped when cookies or site data are cleared
)

// bfSiteDataCleared records that cookies or site data were cleared: every
// cached document of the process is evicted (lazily for other pages).
func bfSiteDataCleared() { bfClearEpoch.Add(1) }

// bfState is the page's back/forward cache (Page.bf; loop goroutine).
type bfState struct {
	entries []*bfEntry // oldest first
	timer   *time.Timer
	// leaving is set while the outgoing document of a navigation or
	// traversal runs its pagehide/freeze/unload handlers: the traversal's
	// target index is computed, so history mutations of that script are
	// ignored (Page.pushState), as Chromium ignores them from a document
	// it has left.
	leaving int
	// measuring: a measurement of the entries' JS heaps is scheduled
	// (bfMeasure)
	measuring bool
}

// bfEntry is one cached top-level document and its frames.
type bfEntry struct {
	ds       *docState
	at       time.Time
	deferred []task // tasks posted for the frozen documents, in order
	bytes    int64
	focus    *docState // frame that had keyboard focus
	vp       layout.Viewport
	dark     bool
	epoch    uint64
	// prefersDark is prefers-color-scheme when frozen (colorscheme.go)
	prefersDark bool
	// measured: bytes counts the JS heaps as measured after freezing, not
	// the allocation estimate (bfMeasure)
	measured bool
	// walk is non-nil while a goroutine measures the entry's JS heaps
	// (closed when done; walkJS is then the result)
	walk   chan struct{}
	walkJS int64
}

// docBF is what the cache needs to know about a top-level document's
// navigation response (docState.bf, set by commit).
type docBF struct {
	status    int
	noStore   bool // Cache-Control: no-store on the main resource
	errorPage bool
	sec       PageSecurity // the address bar's security state (neterror.go)
	frozen    bool         // in the back/forward cache (no microtask checkpoints)
	// cookies is the document URL's cookies when a no-store document
	// committed (cookieURL): Chromium does not restore a no-store document
	// once they changed
	cookies   string
	cookieURL *url.URL
}

// bfCommitted records the main resource facts of a committed top-level
// document (commit).
func (p *Page) bfCommitted(ds *docState, resp *netload.Response, err error) {
	ds.bf.setResponse(resp, err)
	if ds.bf.noStore {
		ds.bf.cookieURL = ds.url
		ds.bf.cookies = p.bfCookies(ds.url)
	}
}

// bfCookies serializes the cookies of u (HttpOnly ones included).
func (p *Page) bfCookies(u *url.URL) string {
	if p.loader == nil || p.loader.Jar == nil || u == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range p.loader.Jar.Cookies(u) {
		b.WriteString(c.Name)
		b.WriteByte('=')
		b.WriteString(c.Value)
		b.WriteByte(0)
	}
	return b.String()
}

// bfNoStoreCookiesChanged reports a no-store document whose cookies
// changed since it committed.
func (p *Page) bfNoStoreCookiesChanged(ds *docState) bool {
	return ds.bf.noStore && p.bfCookies(ds.bf.cookieURL) != ds.bf.cookies
}

// bfWindow is the script window interface of the cache (webapi.Window).
type bfWindow interface {
	BFCacheBlockers() []string
	SetFrozen(bool)
	FirePageTransition(name string, persisted bool)
	FireDocumentEvent(name string)
	SetHidden(bool)
}

// setResponse records the main resource facts of a committed document.
func (b *docBF) setResponse(resp *netload.Response, err error) {
	b.errorPage = err != nil
	b.sec = pageSecurityFor(err)
	if resp == nil {
		return
	}
	b.status = resp.Status
	for _, v := range resp.Header.Values("Cache-Control") {
		for _, d := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(d), "no-store") {
				b.noStore = true
			}
		}
	}
}

// bfTree returns ds and its live descendant frames, parents first.
func bfTree(ds *docState) []*docState {
	out := []*docState{ds}
	for i := 0; i < len(out) && len(out) < 4*maxFramesPerPage; i++ {
		out = append(out, out[i].childFrames()...)
	}
	return out
}

// bfBlockers returns why top (whose current entry is e) cannot be cached,
// as NotRestoredReasons reason strings; nil if it can.
func (p *Page) bfBlockers(top *docState, e *histEntry) []string {
	var r []string
	add := func(s string) {
		if !slices.Contains(r, s) {
			r = append(r, s)
		}
	}
	if s := top.url.Scheme; s != "http" && s != "https" || top.viewSource {
		add("scheme-not-http-or-https")
	}
	if top.bf.errorPage {
		add("error-document")
	}
	if e.method == "POST" {
		add("http-method-not-get")
	}
	if p.relRelated() { // an opener or popups (popup.go)
		add("related-active-contents")
	}
	if st := top.bf.status; st != 0 && (st < 200 || st > 299) {
		add("http-status-not-ok")
	}
	// Chromium 156 (oracle: interact/bfcache-no-store-*): a document whose
	// main resource has Cache-Control: no-store is cached and restored
	// unless one of its fetch()/XHR requests received a no-store response,
	// or its cookies changed (before it was left, or while it is cached:
	// bfRestore)
	if top.bf.noStore {
		jsNoStore := false
		for _, d := range bfTree(top) {
			if w, ok := d.win.(interface{ JSNetworkNoStore() bool }); ok && w.JSNetworkNoStore() {
				jsNoStore = true
			}
		}
		switch {
		case jsNoStore:
			add("masked")
			add("response-cache-control-no-store")
			add("response-cache-control-no-store-with-js-network-request")
		case p.bfNoStoreCookiesChanged(top):
			add("response-cache-control-no-store")
		}
	}
	for _, d := range bfTree(top) {
		if !d.loadFired || d.parsing {
			add("loading")
		}
		if len(d.frameNavs) > 0 {
			add("outstanding-network-request-others")
		}
		if w, ok := d.win.(bfWindow); ok {
			for _, s := range w.BFCacheBlockers() {
				add(s)
			}
		}
		for _, s := range p.captureBFBlockers(d) { // capture.go: live camera/microphone/screen
			add(s)
		}
	}
	return r
}

// bfStore is called when a navigation (req) commits a new document while
// old is current: it freezes old into the cache when the old document's
// history entry survives the navigation and nothing blocks it, and
// reports whether it did (the caller unloads old otherwise).
func (p *Page) bfStore(old *docState, req navRequest) bool {
	if old == nil || old.unloaded || old.parent != nil || p.histIdx < 0 || p.histIdx >= len(p.hist) {
		return false
	}
	e := p.hist[p.histIdx]
	if e.docGen != old.gen {
		return false
	}
	switch {
	case req.reload, req.traversal && req.histIdx == p.histIdx, !req.traversal && (req.replace || e.initial):
		return false // the entry is reused: the document cannot come back
	}
	var reasons []string
	if !bfEnabled || !p.bfLimits().on {
		reasons = []string{"masked"}
		p.bfFlush("masked") // (turned off since its entries were made)
	} else {
		reasons = p.bfBlockers(old, e)
	}
	p.bfSetReasons(old.gen, reasons)
	if len(reasons) > 0 {
		return false
	}
	p.bfFreeze(old)
	return true
}

// bfSetReasons records the notRestoredReasons of every entry of document
// gen.
func (p *Page) bfSetReasons(gen uint64, reasons []string) {
	for _, h := range p.hist {
		if h.docGen == gen {
			h.bfReasons = reasons
		}
	}
}

// bfFreeze fires the page transition events of top's tree, freezes it and
// adds it to the cache.
func (p *Page) bfFreeze(top *docState) {
	docs := bfTree(top)
	for _, d := range docs {
		d.unloading = true // no dialogs
		p.safely("pagehide", func() {
			if w, ok := d.win.(bfWindow); ok {
				w.FirePageTransition("pagehide", true)
				w.SetHidden(true)
				w.FireDocumentEvent("freeze")
			}
			d.checkpoint()
		})
		d.unloading = false
	}
	be := &bfEntry{ds: top, at: time.Now(), vp: top.viewport(), dark: p.dark, prefersDark: p.prefersDarkScheme(), epoch: bfClearEpoch.Load()}
	for _, d := range docs {
		if d.unloaded {
			continue
		}
		d.bf.frozen = true
		d.releaseAnimCanvases()   // animdec.go: a paused animation holds one frame
		p.notificationsDocGone(d) // notifications.go: a frozen page gets no clicks
		if w, ok := d.win.(bfWindow); ok {
			p.safely("freeze", func() { w.SetFrozen(true) })
		}
		if p.focusDoc == d {
			be.focus = d
			p.focusDoc = nil
		}
		be.bytes += d.bfBytes()
	}
	bfProcBytes.Add(be.bytes)
	p.bf.entries = append(p.bf.entries, be)
	p.bfEnforce()
}

// bfBytes estimates the memory a frozen document keeps alive: its JS heap
// and compiled code, decoded images and fonts, and its DOM with the
// computed styles, layout and display lists made for it. The JS heap
// figure is the runtime's last measurement plus everything charged since,
// garbage included (a large overestimate on script-heavy pages: amazon.fr
// results, 330 MB charged for 90 MB reachable); bfMeasure walks the heap
// instead.
func (d *docState) bfBytes() int64 {
	var n int64
	if rt := d.bfRuntime(); rt != nil {
		n += bfJSBytes(rt.MemoryUsage())
	}
	return n + d.bfHostBytes()
}

// What a cached document costs beyond what is measured, from the heap
// profile of ten recorded sites kept in one tab (13 documents, 14 with
// frames): 51 MB of DOM, and for it 224 MB of computed styles, 186 MB of
// layout and 100 MB of display lists, where 400 bytes per node were
// charged; and 150 MB of compiled script for 537 MB of reachable JS heap.
// Charging the JS heap, the images and 400 bytes per node counted about
// 60% of what the cache really held, so a budget of 1.5 GB kept 2.5 GB.
const (
	// bfNodeBytes: DOM node, computed style, boxes and display items
	bfNodeBytes = 4 << 10
	// bfJSCodePct: compiled code, in percent of the JS heap
	bfJSCodePct = 25
)

// bfJSBytes is what a JS heap of heap bytes costs with its code.
func bfJSBytes(heap int64) int64 { return heap + heap/100*bfJSCodePct }

// bfRuntime returns the document's script runtime, or nil.
func (d *docState) bfRuntime() *js.Runtime {
	if r, ok := d.win.(interface{ Runtime() *js.Runtime }); ok {
		return r.Runtime()
	}
	return nil
}

// bfHostBytes is bfBytes without the JS heap.
func (d *docState) bfHostBytes() int64 {
	n := d.mem.img.held() + d.mem.font.held()
	nodes := 0
	for c := &d.doc.Node; c != nil && nodes < 1<<22; c = c.NextInTree(&d.doc.Node) {
		nodes++
	}
	return n + int64(nodes)*bfNodeBytes + 64<<10
}

// held returns the bytes charged now.
func (a *memAcct) held() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bytes
}

// bfEnforce applies the entry count, memory budgets and memory pressure,
// evicting the oldest entries first, and (re)arms the expiry timer. An
// entry over the byte budget by itself gets no exception: once measured
// it is evicted like the others (after the older ones).
func (p *Page) bfEnforce() {
	lim := p.bfLimits() // bfbudget.go
	if !lim.on {
		p.bfFlush("masked") // the user turned the cache off
		return
	}
	if bfMemPressure() {
		p.bfFlush("cache-limit")
		return
	}
	for len(p.bf.entries) > 0 {
		if len(p.bf.entries) <= lim.entries && bfProcBytes.Load() <= lim.bytes {
			break
		}
		if len(p.bf.entries) <= lim.entries && slices.ContainsFunc(p.bf.entries, func(be *bfEntry) bool { return !be.measured }) {
			// over the byte budget by the estimates: measure first
			if !p.bf.measuring {
				p.bfMeasureLater(0)
			}
			break
		}
		p.bfEvict(p.bf.entries[0], "cache-limit")
	}
	p.bfArm()
}

// bfMeasureLater schedules bfMeasure.
func (p *Page) bfMeasureLater(try int) {
	p.bf.measuring = true
	time.AfterFunc(bfMeasureWait, func() { p.post("bfcache", func() { p.bfMeasure(try) }) })
}

// bfMeasure starts measuring the JS heaps of the unmeasured entries.
//
// The reachability walk costs about 2.5 ms per MB (234-400 ms on the
// amazon.fr results page), too long for the event loop, so it runs on a
// goroutine of its own: a cached runtime is frozen and nothing else uses
// it (no script runs in a frozen window, its tasks are queued on the entry,
// and what would run script evicts it through the loop first). The loop
// waits for the walk before it touches the runtime again: bfEvict and
// bfRestore call bfWaitWalk. The result is applied on the loop
// (bfWalked), which enforces the budgets again.
func (p *Page) bfMeasure(int) {
	p.bf.measuring = false
	for _, be := range p.bf.entries {
		if be.measured || be.walk != nil {
			continue
		}
		var rts []*js.Runtime
		for _, d := range bfTree(be.ds) {
			if !d.unloaded {
				if rt := d.bfRuntime(); rt != nil {
					rts = append(rts, rt)
				}
			}
		}
		done := make(chan struct{})
		be.walk = done
		go func() {
			if h := bfWalkHook; h != nil {
				h()
			}
			var n int64
			for _, rt := range rts {
				n += rt.MeasureMemory()
			}
			be.walkJS = n
			close(done)
			p.post("bfcache", func() { p.bfWalked(be, done) })
		}()
	}
}

// bfWalked applies a finished measurement of be (loop goroutine).
func (p *Page) bfWalked(be *bfEntry, done chan struct{}) {
	if be.walk != done || !slices.Contains(p.bf.entries, be) {
		return // evicted or restored meanwhile (bfWaitWalk)
	}
	be.walk = nil
	var n int64
	for _, d := range bfTree(be.ds) {
		if !d.unloaded {
			n += d.bfHostBytes()
		}
	}
	n += bfJSBytes(be.walkJS)
	bfProcBytes.Add(n - be.bytes)
	be.bytes, be.measured = n, true
	p.bfEnforce()
}

// bfWaitWalk waits for a measurement of be in progress (before the loop
// uses or destroys its runtimes); abort cuts it short (eviction: the
// result is not needed).
func (p *Page) bfWaitWalk(be *bfEntry, abort bool) {
	if be.walk == nil {
		return
	}
	if abort {
		for _, d := range bfTree(be.ds) {
			if rt := d.bfRuntime(); rt != nil && !d.unloaded {
				rt.Interrupt(nil) // the walk polls it (the runtime is destroyed next)
			}
		}
	}
	<-be.walk
	be.walk = nil
	if abort {
		for _, d := range bfTree(be.ds) {
			if rt := d.bfRuntime(); rt != nil && !d.unloaded {
				rt.ClearInterrupt() // (its teardown is not cut short)
			}
		}
	}
}

// bfMemPressure reports process memory pressure: the Go heap near the soft
// memory limit, or decoded images near the process budget.
func bfMemPressure() bool {
	if procImageBytes.Load() > procImageBudget.Load()/4*3 {
		return true
	}
	return gctune.HeapOver(0.75) // (the policy's soft limit, not the runtime's)
}

// bfArm schedules bfExpire for the oldest entry's timeout.
func (p *Page) bfArm() {
	if p.bf.timer != nil {
		p.bf.timer.Stop()
		p.bf.timer = nil
	}
	if len(p.bf.entries) == 0 {
		return
	}
	d := time.Until(p.bf.entries[0].at.Add(bfTimeout))
	// also re-check memory pressure and cleared site data while cached
	d = max(min(d, 30*time.Second), 10*time.Millisecond)
	// (a weak reference: a stopped timer stays in the runtime's timer
	// heap until its deadline, and must not keep a closed page and its
	// cached documents alive that long)
	wp := weak.Make(p)
	p.bf.timer = time.AfterFunc(d, func() {
		if p := wp.Value(); p != nil {
			p.post("bfcache", p.bfExpire)
		}
	})
}

// bfExpire evicts timed-out entries (and everything on memory pressure or
// after site data was cleared).
func (p *Page) bfExpire() {
	now := time.Now()
	for _, be := range slices.Clone(p.bf.entries) {
		switch {
		case be.epoch != bfClearEpoch.Load():
			p.bfEvict(be, "cache-flushed")
		case !now.Before(be.at.Add(bfTimeout)):
			p.bfEvict(be, "timeout")
		}
	}
	p.bfEnforce()
}

// bfFlush evicts every entry of the page.
func (p *Page) bfFlush(reason string) {
	for len(p.bf.entries) > 0 {
		p.bfEvict(p.bf.entries[0], reason)
	}
	p.bfArm()
}

// bfEvict destroys a cached document (no unload events) and records why on
// its history entries.
func (p *Page) bfEvict(be *bfEntry, reason string) {
	i := slices.Index(p.bf.entries, be)
	if i < 0 {
		return
	}
	p.bf.entries = slices.Delete(p.bf.entries, i, i+1)
	bfProcBytes.Add(-be.bytes)
	p.bfWaitWalk(be, true)
	p.bfSetReasons(be.ds.gen, []string{reason})
	be.deferred = nil
	be.focus = nil
	p.safely("bfcache evict", be.ds.destroy)
}

// bfEntryOf returns the entry of a cached top-level document.
func (p *Page) bfEntryOf(top *docState) *bfEntry {
	for _, be := range p.bf.entries {
		if be.ds == top {
			return be
		}
	}
	return nil
}

// bfEvictDoc evicts the cache entry ds belongs to (a frame or the
// top-level document), if any.
func (p *Page) bfEvictDoc(ds *docState, reason string) {
	if be := p.bfEntryOf(ds.top()); be != nil {
		p.bfEvict(be, reason)
	}
}

// bfDefer queues task t of the non-current document ds when ds belongs to
// a cached tree (runTask); other stale tasks are dropped. Navigations a
// frozen document asks for (pagehide handlers, meta refresh) are dropped:
// a document is not navigated after it was left.
func (p *Page) bfDefer(ds *docState, t task) {
	top := ds.top()
	be := p.bfEntryOf(top)
	if be == nil || t.source == "navigation" {
		return
	}
	for d := ds; d != top; d = d.parent {
		if d.unloaded || d.parent == nil || d.parent.frames[d.frameEl] != d {
			return // a stale frame document
		}
	}
	if len(be.deferred) >= bfMaxDeferred {
		p.bfEvict(be, "masked")
		return
	}
	be.deferred = append(be.deferred, t)
}

// bfPrune evicts cached documents that no longer own a history entry.
func (p *Page) bfPrune() {
	for _, be := range slices.Clone(p.bf.entries) {
		found := false
		for _, h := range p.hist {
			if h.docGen == be.ds.gen {
				found = true
				break
			}
		}
		if !found {
			p.bfEvict(be, "not-most-recent-navigation-entry")
		}
	}
}

// bfRestore traverses to history entry idx by restoring its cached
// document; it reports false (the caller loads the entry) if there is
// none or it cannot be restored.
func (p *Page) bfRestore(idx int, pageInit bool) bool {
	e := p.hist[idx]
	var be *bfEntry
	for _, x := range p.bf.entries {
		if x.ds.gen == e.docGen {
			be = x
		}
	}
	if be == nil {
		return false
	}
	if be.epoch != bfClearEpoch.Load() {
		p.bfEvict(be, "cache-flushed")
		return false
	}
	if p.bfNoStoreCookiesChanged(be.ds) {
		p.bfEvict(be, "response-cache-control-no-store")
		return false
	}
	if be.ds.jsTier != p.siteSettings(be.ds.url, nil).JSTier {
		// the user's JavaScript tier for the site changed (a tab's
		// temporary choice, a remembered one): load the page again
		// rather than show it as it ran before (sitesettings.go)
		p.bfEvict(be, "masked")
		return false
	}
	if p.pageNavBlocked(navRequest{traversal: true, histIdx: idx, pageInit: pageInit}, e.url) {
		return true // a page-initiated traversal never cancels the user's navigation
	}
	p.cancelNav()
	// out of the cache first: caching the current document must not evict it
	i := slices.Index(p.bf.entries, be)
	p.bf.entries = slices.Delete(p.bf.entries, i, i+1)
	bfProcBytes.Add(-be.bytes)
	p.bfWaitWalk(be, false) // (its runtimes are about to run script)
	ds := be.ds
	if old := p.cur; old != nil {
		p.saveScroll()
		p.whileLeaving(func() {
			if !p.bfStore(old, navRequest{traversal: true, histIdx: idx, pageInit: pageInit}) {
				old.unload()
			}
		})
	}
	// the outgoing document's handlers ran script: never keep a stale
	// index (history mutations are ignored meanwhile; this is the backstop)
	if idx >= len(p.hist) || p.hist[idx] != e {
		if i := slices.Index(p.hist, e); i >= 0 {
			idx = i
		} else {
			p.pushHist(e)
			idx = p.histIdx
		}
	}
	p.install(ds)
	p.histIdx = idx
	p.bfSetReasons(ds.gen, nil)
	p.notifyHistory()
	p.setLoading(false)
	p.bfThaw(be)
	if ds.unloaded {
		return true
	}
	// an entry of the document other than the one it was left at (pushState
	// entries): continue with a same-document traversal
	if ds.url.String() != e.url.String() || ds.emptyFrag != e.emptyFrag {
		oldURL, oldEmpty := ds.url, ds.emptyFrag
		ds.setURLFrag(e.url, e.emptyFrag)
		ds.fireTraversal(e, oldURL, oldEmpty)
	}
	p.bfArm()
	return true
}

// whileLeaving runs fn, which hides or unloads the outgoing document of a
// navigation, with history mutations ignored (bfState.leaving).
func (p *Page) whileLeaving(fn func()) {
	p.bf.leaving++
	defer func() { p.bf.leaving-- }()
	fn()
}

// bfThaw makes a restored tree live again (be is out of the cache and its
// document is current).
func (p *Page) bfThaw(be *bfEntry) {
	top := be.ds
	docs := bfTree(top)
	for _, d := range docs {
		d.bf.frozen = false
		if w, ok := d.win.(bfWindow); ok {
			p.safely("thaw", func() { w.SetFrozen(false) })
		}
	}
	if f := be.focus; f != nil && !f.unloaded && f.top() == top {
		p.focusDoc = f
	}
	vpChanged := top.viewport() != be.vp
	for _, d := range docs {
		if d.res != nil && (d.res.ForcedDark != p.dark || be.prefersDark != p.prefersDarkScheme() ||
			d.res.ForcedColors != p.mediaPrefs.ForcedColors || d.res.ForcedPalette != p.mediaPrefs.Palette ||
			d.res.Engine.Media() != d.mediaEnv()) {
			d.res.ForcedDark = p.dark
			d.applyForcedColors() // mediaprefs.go
			d.res.SetMedia(d.mediaEnv())
			d.resGen++
		}
	}
	if vpChanged {
		top.viewportChanged()
	}
	// the tasks queued while frozen run first, in order, after pageshow
	// (which fires synchronously below), ahead of tasks pageshow queues
	deferred := be.deferred
	be.deferred = nil
	for _, t := range deferred {
		p.postGen(t.source, t.gen, t.fn)
	}
	for _, d := range docs {
		if d.unloaded {
			continue
		}
		p.safely("pageshow", func() {
			if w, ok := d.win.(bfWindow); ok {
				w.FireDocumentEvent("resume")
				w.SetHidden(p.hidden)
				w.FirePageTransition("pageshow", true)
			}
			d.checkpoint()
		})
		d.resumeAnimations()
	}
	if top.doc != nil {
		top.titleVer = top.doc.Version - 1 // report the title again
	}
	p.invalidate()
}

// bfTrimImages discards the decoded bitmaps and SVG rasters of cached
// documents (makeImageRoom: the current document needs the budget). It
// reports whether anything was freed.
func (p *Page) bfTrimImages() bool {
	freed := false
	for _, be := range p.bf.entries {
		for _, d := range bfTree(be.ds) {
			if layout.TrimPaintCache(d.doc, -1) > 0 {
				freed = true
			}
			for _, e := range d.images {
				if e.raster != nil && e.rasterCost > 0 {
					d.releaseImageBytes(e.rasterCost)
					e.raster, e.rasterCost = nil, 0
					freed = true
				}
				if e.rgba != nil && !e.evicted && e.enc != nil && e.cost > 0 {
					d.evictImage(e)
					freed = true
				}
			}
		}
	}
	return freed
}

// bfNotRestored sets the notRestoredReasons of a back_forward navigation
// that loads its document (p.perfNext, commit).
func (p *Page) bfNotRestored(req navRequest) {
	if !req.traversal || p.perfNext == nil || req.histIdx < 0 || req.histIdx >= len(p.hist) {
		return
	}
	r := p.hist[req.histIdx].bfReasons
	p.perfNext.NotRestored = &webapi.NotRestoredReasons{Reasons: slices.Clone(r)}
}

// EvictFromBFCache implements webapi.BFCacheEvictor (goroutine-safe).
func (h webHost) EvictFromBFCache(reason string) {
	ds := h.ds
	ds.p.post("bfcache", func() { ds.p.bfEvictDoc(ds, reason) })
}

// BFCacheLen reports the number of cached documents (tests, tools).
func (d *Doc) BFCacheLen() int { return len(d.ds.p.bf.entries) }
