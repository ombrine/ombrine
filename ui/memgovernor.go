package ui

import (
	"net/url"
	"sync"
	"time"
	"weak"

	"browser/dom"
	"browser/internal/gctune"
	"browser/internal/i18n"
)

// Memory governor (RES-01, RES-02, GO-04).
//
// The browser is one process: a page that holds gigabytes would push
// the whole browser toward the soft memory limit (internal/gctune), then
// into swap or the OS out-of-memory killer, taking every tab and the UI
// with it. The per-feature budgets (JS heaps, DOM, images, network
// buffers) bound one page; the governor picks the victim when the
// process as a whole runs short anyway.
//
// Every govCheckEvery the ui ticker checks the pressure: the live Go
// heap above govHeapFrac of the soft memory limit, or the process DOM
// total above govDOMFrac of its limit. Under pressure the caches are
// trimmed first (every govTrimEvery at most: the shared HTTP and script
// caches, cached paint, the decoded images of background tabs and of
// back/forward cache documents); if the pressure is still there
// govTrimSettle later, the heaviest
// background tab (engine.Page.MemoryWeight: DOM, decoded images and
// fonts, JS heaps) of all windows is stopped: its document is replaced
// by the "This page used too much memory" error page
// (engine.Page.StopOutOfMemory), which frees its memory; Reload brings
// it back. Unlike the Memory Saver (discard.go) this runs whether or not
// the user enabled it, and it ignores the Memory Saver's protections
// (audio, typed form text): losing one tab beats losing the browser.
//
// Never stopped: the active tab of any window, internal (about:) pages,
// tabs whose weight is below govMinWeight (the pressure is not theirs),
// and a tab stopped in the last govRestop. At most one tab is stopped
// per govCooldown, so the collector can reclaim the victim's memory
// before the next decision.
//
// Last resort: when no background tab is worth stopping and the live
// heap is past the hard limit (gctune.OverHardLimit: the collector can
// do nothing more and the system is about to kill the browser, which on
// a phone means every tab and the session), the visible tab is stopped
// the same way if it is heavy, after the state held for two checks. A
// reload brings it back; the browser survives.
//
// Each window (Browser) runs on its own goroutine, so the windows post
// their heaviest candidate to a shared table and only the window whose
// candidate is the heaviest acts.

var (
	govCheckEvery          = 2 * time.Second
	govCooldown            = 5 * time.Second
	govRestop              = 30 * time.Second
	govTrimEvery           = 30 * time.Second // cache trims under pressure
	govTrimSettle          = 3 * time.Second  // from a trim to the first stop
	govMinWeight     int64 = 64 << 20
	govHeapFrac            = 0.85
	govDOMFrac             = 0.85
	governorPressure       = processCriticalPressure // tests replace it
	governorCritical       = gctune.OverHardLimit    // tests replace it
)

type govCandidate struct {
	weight int64
	at     time.Time
}

// gov is shared by the windows. Its maps are keyed by weak pointers, so
// it never keeps a closed window or tab (and its page) alive.
var gov struct {
	mu       sync.Mutex
	cands    map[weak.Pointer[Browser]]govCandidate
	checked  map[weak.Pointer[Browser]]time.Time
	stopped  map[weak.Pointer[tab]]time.Time
	critical map[weak.Pointer[Browser]]time.Time // past the hard limit since (govLastResort)
	lastStop time.Time
	lastTrim time.Time // caches trimmed under pressure (this process)
	trims    int       // (tests)
	stops    int       // tabs stopped (tests)
}

// processCriticalPressure reports whether the process is close to its
// memory ceiling: live heap above govHeapFrac of the soft limit (the
// policy's limit, gctune.SoftLimit: the runtime's own limit follows a
// live heap that does not fit), or the DOM total above govDOMFrac of the
// process DOM limit.
func processCriticalPressure() bool {
	if lim := dom.ProcessBudgetLimit(); lim > 0 && float64(dom.ProcessBudgetUsage()) > govDOMFrac*float64(lim) {
		return true
	}
	return gctune.HeapOver(govHeapFrac)
}

// governable reports whether the governor may stop t (UI goroutine).
func (b *Browser) governable(t *tab, now time.Time) bool {
	if t == b.cur() || t.page == nil || t.x.disc != nil {
		return false
	}
	if at, ok := gov.stopped[weak.Make(t)]; ok && now.Sub(at) < govRestop {
		return false
	}
	u, err := url.Parse(t.url)
	return err == nil && u.Scheme != "about" && u.Scheme != ""
}

// tickMemGovernor runs on the UI ticker (tickTabs).
func (b *Browser) tickMemGovernor() {
	now := time.Now()
	gov.mu.Lock()
	defer gov.mu.Unlock()
	if gov.checked == nil {
		gov.checked = map[weak.Pointer[Browser]]time.Time{}
		gov.cands = map[weak.Pointer[Browser]]govCandidate{}
		gov.stopped = map[weak.Pointer[tab]]time.Time{}
	}
	wb := weak.Make(b)
	if now.Sub(gov.checked[wb]) < govCheckEvery {
		return
	}
	gov.checked[wb] = now
	for t, at := range gov.stopped {
		if now.Sub(at) >= govRestop || t.Value() == nil {
			delete(gov.stopped, t)
		}
	}
	for ob, at := range gov.checked {
		if now.Sub(at) > time.Minute || ob.Value() == nil { // a closed window
			delete(gov.checked, ob)
			delete(gov.cands, ob)
		}
	}
	delete(gov.cands, wb)
	if now.Sub(gov.lastStop) < govCooldown || !governorPressure() {
		return
	}
	// first what costs the user nothing: caches no tab owns, cached
	// paint, the decoded images of background tabs and of pages kept
	// for the Back button (mempressure.go); a tab is stopped only if
	// the pressure is still there govTrimSettle later
	if now.Sub(gov.lastTrim) >= govTrimEvery {
		gov.lastTrim = now
		gov.trims++
		b.trimSharedCaches(true)
		b.trimForPressure(false)
		if b.app != nil {
			for _, w := range b.app.windows() {
				if w != b {
					w.postUser(func() { w.trimForPressure(false) })
				}
			}
		}
		time.AfterFunc(govTrimSettle/2, gctune.ReleaseMemory)
		return
	}
	if now.Sub(gov.lastTrim) < govTrimSettle {
		return
	}
	var best *tab
	var bestW int64
	for _, t := range b.tabs {
		if !b.governable(t, now) {
			continue
		}
		if w := t.page.MemoryWeight(); w > bestW {
			best, bestW = t, w
		}
	}
	if best == nil || bestW < govMinWeight {
		b.govLastResort(wb, now)
		return
	}
	delete(gov.critical, wb)
	gov.cands[wb] = govCandidate{weight: bestW, at: now}
	for ob, c := range gov.cands {
		if ob != wb && now.Sub(c.at) <= 2*govCheckEvery && c.weight > bestW {
			return // another window holds a heavier tab: it acts
		}
	}
	delete(gov.cands, wb)
	gov.lastStop = now
	gov.stopped[weak.Make(best)] = now
	gov.stops++
	best.page.StopOutOfMemory()
	b.showToast(i18n.T("memgovernor.stopped", "A background tab used too much memory and was stopped"))
}

// govLastResort runs when this window has no background tab worth
// stopping (gov.mu held, UI goroutine): past the hard limit for two
// checks, with no other window offering a background tab, it stops the
// visible tab if it is heavy (its error page says why; no toast).
func (b *Browser) govLastResort(wb weak.Pointer[Browser], now time.Time) {
	if !governorCritical() {
		delete(gov.critical, wb)
		return
	}
	if gov.critical == nil {
		gov.critical = map[weak.Pointer[Browser]]time.Time{}
	}
	since, seen := gov.critical[wb]
	if !seen {
		gov.critical[wb] = now
		return
	}
	if now.Sub(since) < 2*govCheckEvery {
		return
	}
	for ob, c := range gov.cands {
		if ob != wb && now.Sub(c.at) <= 2*govCheckEvery {
			return // another window has a background tab to stop first
		}
	}
	t := b.cur()
	if t == nil || t.page == nil || t.x.disc != nil || t.page.MemoryWeight() < govMinWeight {
		return
	}
	if at, ok := gov.stopped[weak.Make(t)]; ok && now.Sub(at) < govRestop {
		return
	}
	if u, err := url.Parse(t.url); err != nil || u.Scheme == "about" || u.Scheme == "" {
		return
	}
	delete(gov.critical, wb)
	gov.lastStop = now
	gov.stopped[weak.Make(t)] = now
	gov.stops++
	t.page.StopOutOfMemory()
}
