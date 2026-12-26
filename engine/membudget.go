package engine

import (
	"errors"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
	"weak"

	"browser/dom"
	"browser/internal/gctune"
	"browser/js"
	"browser/media/mse"
)

// Page memory accounting for the browser's memory governor (RES-01,
// RES-02, GO-04).
//
// Every page has an aggregate DOM budget (dom.Budget, dom/budget.go)
// shared by all of its documents: frames, documents its scripts create
// (webapi/dombudget.go) and template contents. The process-wide DOM limit
// is set here from physical memory. The page's budget follows its
// visibility (the foreground page gets extra process headroom) and
// leaves the process total when the page closes.
//
// MemoryWeight sums what the page is known to hold: the DOM weight,
// decoded images and web fonts (imagebudget.go) and the last measured
// usage of its JS runtimes. The ui's memory governor uses it to pick the
// heaviest background tab when the process runs short of memory, and
// StopOutOfMemory replaces that tab's document by the "This page used
// too much memory" page.

func init() { ScaleProcessBudgets(gctune.PhysicalMemory()) }

// ScaleProcessBudgets sets the process-wide DOM limit, JS ceiling and
// Media Source budgets for a machine with phys bytes of memory (0:
// unknown). init calls it with the physical memory; a developer tool
// simulating a smaller machine (cmd/soak -memory) calls it again.
func ScaleProcessBudgets(phys int64) {
	dom.SetProcessBudgetLimit(domProcessBudget(phys))
	js.SetProcessMemoryLimit(jsProcessCeiling(phys))
	mse.SetMemoryLimits(mseBudgets(phys))
}

// mseBudgets returns the page budget and process ceiling of the coded
// media that MSE SourceBuffers hold (media/mse budget.go) for a machine
// with phys bytes of memory (0: unknown: 512 MiB and 1 GiB): a
// sixteenth of memory per page, between 256 MiB (one 150 MB video and
// one 12 MB audio SourceBuffer at Chromium's quotas, with room for a
// second player) and 1 GiB, and an eighth for the process, between
// 384 MiB and 4 GiB (256 MiB and 384 MiB on 32-bit).
func mseBudgets(phys int64) (page, process int64) {
	if strconv.IntSize == 32 {
		return 256 << 20, 384 << 20
	}
	if phys <= 0 {
		return mse.DefaultPageBudget, mse.DefaultProcessBudget
	}
	return min(max(256<<20, phys/16), 1<<30), min(max(384<<20, phys/8), 4<<30)
}

// jsProcessCeiling is the process-wide JS safety net (js.ceilingCheck:
// past it, the largest background script is interrupted) for a machine
// with phys bytes of memory: the last resort, above Memory Saver (3/4
// of the GC soft limit), the memory governor (0.85 of it) and the soft
// limit itself (gctune: 70% of memory on desktops, less on phones):
// 85% of memory, at least 1 GiB. A fixed 4 GiB sat below all of them on
// any machine with more than about 6 GB, and a heap over it made the
// collector run back to back (soak harness, 2026-12-24).
func jsProcessCeiling(phys int64) int64 {
	if strconv.IntSize == 32 {
		return 1536 << 20
	}
	if phys <= 0 {
		return js.DefaultProcessMemoryLimit
	}
	return max(1<<30, phys/100*85)
}

// domProcessBudget is the process-wide DOM weight limit for a machine
// with phys bytes of memory (0: unknown, 2 GiB): a quarter of it, at
// least 768 MiB (also the limit on 32-bit), at most 60% of it, so it
// stays under the memory governor and the GC soft limit (70% on
// desktops) and scales down on phones (768 MiB on a 3 GB phone). The
// heaviest real pages measured weigh about 120 MB (110k nodes: long
// Wikipedia lists; reddit 60 MB, amazon search 28 MB, nytimes 15 MB;
// engine/SECURITY.md "Resource budgets"), so even the floor holds
// several of them.
func domProcessBudget(phys int64) int64 {
	if strconv.IntSize == 32 {
		return 768 << 20
	}
	if phys <= 0 {
		return 2 << 30
	}
	return min(max(768<<20, phys/4), phys/10*6)
}

// ErrOutOfMemory is the error page of a page the memory governor stopped.
var ErrOutOfMemory = errors.New("The browser stopped this page because it used too much memory, to keep your other tabs working. Reload to try again.")

// jsWeightEvery is how often the loop refreshes Page.jsWeight.
const jsWeightEvery = time.Second

// MemoryWeight returns the memory accounted to the page in bytes: DOM
// (estimate), decoded images and web fonts, and the JS heaps of its
// documents as last measured. Safe from any goroutine; lock-free, so a
// page whose loop is busy still answers.
func (p *Page) MemoryWeight() int64 {
	if p == nil {
		return 0
	}
	w, _ := p.domBudget.Usage()
	return w + p.mem.imgBytes.Load() + p.mem.fontBytes.Load() + p.jsWeight.Load()
}

// DOMBudget returns the page's aggregate DOM budget (tests, tooling).
func (p *Page) DOMBudget() *dom.Budget { return p.domBudget }

// noteJSWeight refreshes jsWeight from the runtimes of the page's
// documents (loop goroutine, at most every jsWeightEvery).
func (p *Page) noteJSWeight(now time.Time) {
	if now.Sub(p.jsWeightAt) < jsWeightEvery {
		return
	}
	p.jsWeightAt = now
	var sum int64
	for _, ds := range p.allDocs() {
		if r, ok := ds.win.(interface{ MemoryUsageEstimate() int64 }); ok {
			sum += r.MemoryUsageEstimate()
		}
	}
	p.jsWeight.Store(sum)
}

// StopOutOfMemory stops the page's running script and replaces its
// document (and its back/forward cache) by the "This page used too much
// memory" error page; reloading loads the page again. The memory
// governor calls it for the heaviest background tab. Safe from any
// goroutine.
func (p *Page) StopOutOfMemory() {
	// a render step (style, layout) or parse in progress stops at its
	// next poll, also outside script; showOutOfMemory resumes
	p.domBudget.Abandon()
	if ds := p.taskDoc.Load(); ds != nil {
		ds.interrupt("out of memory: the page was stopped by the browser")
	}
	if ds := p.running.Load(); ds != nil {
		ds.interrupt("out of memory: the page was stopped by the browser")
		ds.stopLoading()
	}
	go func() {
		for i := 0; i < 500; i++ { // retry for up to 5 s
			// ahead of the stopped document's queued tasks: until the
			// error page commits, the budget is abandoned and every parse
			// of the page fails (html: ErrInterrupted), so its script
			// must not run on (it retried innerHTML in a loop: reddit)
			if p.postUrgent("navigation", p.showOutOfMemory) {
				return
			}
			p.mu.Lock()
			closed := p.closed
			p.mu.Unlock()
			if closed {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
}

// postUrgent is post for a page-level task that runs before every
// queued task but input (taskQueue.pushUrgent).
func (p *Page) postUrgent(source string, fn func()) bool {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false
	}
	p.queue.pushUrgent(task{source: source, fn: fn})
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return true
}

// showOutOfMemory commits the out-of-memory error page (loop goroutine).
func (p *Page) showOutOfMemory() {
	u, _ := url.Parse("about:blank")
	if p.cur != nil && p.cur.url != nil {
		u = p.cur.url
	}
	// like showError, but the error page keeps the page's address (an
	// opaque origin: error pages are), so Reload loads the page again
	p.cancelNav()
	// (StopOutOfMemory) the error page is built now; the old documents
	// no longer count, or the error page would be over the limit too
	p.domBudget.Restart()
	p.commit(&pendingNav{req: navRequest{url: u.String()}, u: u, cancel: func() {}}, nil, ErrOutOfMemory)
	p.bfFlush("the page used too much memory") // the old document may have been cached
	// once the old documents are garbage, recount so that MemoryWeight
	// drops (the error page charges too little to trigger a recount)
	// (weak: a pending timer must not keep a closed page alive).
	// Schedule the last retry after gctune.ForceGCDelay() so a collection
	// that ended just before does not cause both retries to be skipped.
	wp := weak.Make(p)
	last := max(5*time.Second, gctune.ForceGCDelay()+100*time.Millisecond)
	for _, d := range []time.Duration{time.Second, last} {
		time.AfterFunc(d, func() {
			if p := wp.Value(); p != nil {
				p.post("navigation", func() { p.domBudget.Recount(true) })
			}
		})
	}
}

// layoutOverBudget is how long style and layout may run for a page that
// is over its DOM budget before the page is stopped (StopOutOfMemory,
// which abandons the layout). The budget bounds the DOM, not what
// layout builds from it: a few megabytes of text can cost gigabytes of
// line-breaking and shaping data (layout/TODO.md).
var layoutOverBudget atomic.Int64 // a time.Duration (tests shorten it)

func init() { layoutOverBudget.Store(int64(2 * time.Second)) }

// guardLayout arms the guard for one layout pass (loop goroutine); the
// result disarms it. Free for pages under their budget.
func (p *Page) guardLayout() (done func()) {
	if !p.domBudget.Exceeded() {
		return func() {}
	}
	t := time.AfterFunc(time.Duration(layoutOverBudget.Load()), func() {
		if p.domBudget.Exceeded() {
			p.StopOutOfMemory()
		}
	})
	return func() { t.Stop() }
}
