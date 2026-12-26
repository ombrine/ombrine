package engine

import (
	"sync"
	"time"

	"browser/internal/gctune"
	"browser/js"
	"browser/layout"
)

// Memory on phones. Android has no swap and kills large processes, so
// the budgets sized for desktops shrink by gctune.BudgetScale (1 on
// desktops; 1/8 to 1/4 under the Android shell, by RAM class), each with
// a floor that keeps pages working, and TrimMemory frees what is cheap to
// rebuild when the system reports memory pressure (ui/mempressure.go).
//
// The init below runs after the budgets' own initialisation (files
// initialise in name order: bfbudget.go, imagebudget.go and
// membudget.go come first).

var (
	budgetBaseOnce sync.Once
	budgetMu       sync.Mutex
	budgetBase     struct {
		scratchQuiet    time.Duration
		tileBudget      int
		lowBudget       int
		paintCacheMax   int64
		bfProcBudget    int64
		bfMobileBase    int64
		bfPressureLow   bool
		bfMaxEntries    int
		bfTimeout       time.Duration
		pageImageBudget int64
		procImageBudget int64
		pageFontBudget  int64
		procFontBudget  int64
		hiddenTrimAfter time.Duration
		layoutPaintDoc  int
		layoutPaintProc int64
	}
)

func saveDesktopBudgets() {
	budgetBaseOnce.Do(func() {
		budgetBase.scratchQuiet = scratchQuiet
		budgetBase.tileBudget = tileBudget
		budgetBase.lowBudget = lowBudget
		budgetBase.paintCacheMax = paintCacheMax
		budgetBase.bfProcBudget = bfProcBudget
		budgetBase.bfMobileBase = bfMobileBase
		budgetBase.bfPressureLow = bfPressureLowers
		budgetBase.bfMaxEntries = bfMaxEntries
		budgetBase.bfTimeout = bfTimeout
		budgetBase.pageImageBudget = pageImageBudget.Load()
		budgetBase.procImageBudget = procImageBudget.Load()
		budgetBase.pageFontBudget = pageFontBudget.Load()
		budgetBase.procFontBudget = procFontBudget.Load()
		budgetBase.hiddenTrimAfter = hiddenTrimAfter
		budgetBase.layoutPaintDoc, budgetBase.layoutPaintProc = layout.PaintCacheBudgets()
	})
}

func init() {
	saveDesktopBudgets()
	scaleBudgets(gctune.BudgetScale())
}

// ApplyMobileBudgets idempotently sets the process memory budgets from
// the desktop baseline scaled by f (gctune.BudgetScale). Safe to call
// after init (e.g. from OmbrineStart / OmbrineSetMemLimit on iOS) when
// the host's memory limit arrives or changes.
func ApplyMobileBudgets(f float64) {
	saveDesktopBudgets()
	budgetMu.Lock()
	defer budgetMu.Unlock()
	scratchQuiet = budgetBase.scratchQuiet
	tileBudget = budgetBase.tileBudget
	lowBudget = budgetBase.lowBudget
	paintCacheMax = budgetBase.paintCacheMax
	bfProcBudget = budgetBase.bfProcBudget
	bfMobileBase = budgetBase.bfMobileBase
	bfPressureLowers = budgetBase.bfPressureLow
	bfMaxEntries = budgetBase.bfMaxEntries
	bfTimeout = budgetBase.bfTimeout
	pageImageBudget.Store(budgetBase.pageImageBudget)
	procImageBudget.Store(budgetBase.procImageBudget)
	pageFontBudget.Store(budgetBase.pageFontBudget)
	procFontBudget.Store(budgetBase.procFontBudget)
	hiddenTrimAfter = budgetBase.hiddenTrimAfter
	layout.SetPaintCacheBudgets(budgetBase.layoutPaintDoc, budgetBase.layoutPaintProc)
	if f > 0 && f < 1 {
		hiddenTrimAfter = 10 * time.Second
		scaleBudgets(f)
	} else {
		js.SetCodeCacheLimit(codeCacheBudget)
	}
}

// EmulateMobileBudgets shrinks the process' memory budgets as on a phone
// whose budget scale is f (gctune.BudgetScale: 1/8 for a 3 GB phone),
// for headless phone emulation and benchmarks. Call it once, before
// creating pages, and only on a desktop (budgets already scaled shrink
// again).
func EmulateMobileBudgets(f float64) { scaleBudgets(f) }

// scaleBudgets multiplies the desktop budgets by f (< 1), keeping floors.
func scaleBudgets(f float64) {
	if !(f > 0 && f < 1) {
		return
	}
	scale := func(v, floor int64) int64 { return max(int64(float64(v)*f), min(v, floor)) }
	scratchQuiet = 2 * time.Second // tiletrim.go
	tileBudget = int(scale(int64(tileBudget), 16<<20))
	// (low bands are what a fling shows ahead of the full ones: 4 MiB
	// covers about six phone viewports, tilefling.go)
	lowBudget = int(scale(int64(lowBudget), 4<<20))
	paintCacheMax = scale(paintCacheMax, 8<<20)
	layout.SetPaintCacheBudgets(int(scale(32<<20, 8<<20)), scale(96<<20, 24<<20))
	// (from the base the phone policy was tuned with, not the desktop
	// budget, and without the desktop's halving after memory pressure:
	// bfbudget.go)
	bfProcBudget = scale(bfMobileBase, 96<<20)
	bfMobileBase, bfPressureLowers = bfProcBudget, false
	// a phone goes back to the page just left, seldom to the sixth
	// before it, and Android stops a process that holds what it does
	// not use (Chromium on Android: 3 minutes)
	bfMaxEntries = min(bfMaxEntries, bfMobileEntries)
	bfTimeout = min(bfTimeout, bfMobileTimeout)
	pageImageBudget.Store(scale(pageImageBudget.Load(), 64<<20))
	procImageBudget.Store(scale(procImageBudget.Load(), 192<<20))
	pageFontBudget.Store(scale(pageFontBudget.Load(), 32<<20))
	procFontBudget.Store(scale(procFontBudget.Load(), 96<<20))
	js.SetCodeCacheLimit(scale(codeCacheBudget, 16<<20))
}

// codeCacheBudget is the desktop budget of the process-wide compiled
// script cache (js.SetCodeCacheLimit's default).
const codeCacheBudget = 128 << 20

// TrimSharedCaches frees the process-wide caches that no page owns (the
// system or the browser is short of memory): the compiled script cache.
// Scripts are compiled again when a page next loads them; pages that
// run them keep their code. Safe from any goroutine.
func TrimSharedCaches() { js.ClearCodeCache() }

// Back/forward cache bounds on phones (scaleBudgets).
const (
	bfMobileEntries = 3
	bfMobileTimeout = 3 * time.Minute
)

// TrimMemory frees memory that is cheap to rebuild (the system is short
// of memory): cached paint (image reductions, SVG rasters) and the
// back/forward cache (its documents load again from the HTTP cache when
// gone back to; Chromium also empties it on memory pressure, and it is
// the largest thing a tab holds without showing it: 1 GB after ten
// sites); on a hidden page its
// band, frame and compositor buffers, its layout (laid out again when it
// is shown or asked about: hiddenlayout.go), and with images the decoded
// bitmaps of its own documents too (decoded again when painted); on a
// visible page the bands away from the viewport. Safe from any
// goroutine (it runs on the page's loop). The back/forward cache budget
// of the process is also halved for the next ten minutes on desktops
// (bfbudget.go).
func (p *Page) TrimMemory(images bool) {
	bfNotePressure() // bfbudget.go: a smaller cache for a while
	p.post("rendering", func() {
		frames.drop() // framemem.go
		if p.hidden {
			p.dropHiddenLayout(true) // hiddenlayout.go
			p.dropFrameBuffers()
			frames.drop() // (what it just dropped)
		} else {
			p.tiles.trim.last = time.Time{} // trim now, as after tileTrimQuiet
			p.trimTiles()
		}
		for _, d := range p.allDocs() {
			for i := 0; i < paintCacheEntries && d.pcache.evictLRU(d, ^uint64(0)); i++ {
			}
			layout.TrimPaintCache(d.doc, -1)
		}
		p.bfFlush("cache-limit")
		if !images || !p.hidden {
			return
		}
		for _, d := range p.allDocs() {
			for _, e := range d.images {
				if e.raster != nil && e.rasterCost > 0 {
					d.releaseImageBytes(e.rasterCost)
					e.raster, e.rasterCost = nil, 0
				}
				if e.rgba != nil && !e.evicted && e.enc != nil && e.cost > 0 {
					d.evictImage(e)
				}
			}
		}
	})
}
