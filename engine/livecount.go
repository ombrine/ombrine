package engine

import (
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"browser/dom"
	"browser/internal/memstats"
)

// Live object counts and process-wide memory gauges (internal/memstats)
// for long-session diagnostics (cmd/soak).
//
// Pages and documents are counted from creation until the garbage
// collector frees them (runtime.AddCleanup), so after a collection
// "engine/pages-live" minus the open tabs (and placeholder pages of
// discarded tabs) is the number of closed pages something still keeps,
// and "engine/docs-live" likewise counts documents navigated away from
// or closed that are still reachable (the back/forward cache holds a
// few on purpose).

var (
	pagesMade, pagesFreed atomic.Int64
	docsMade, docsFreed   atomic.Int64
)

var livePages struct {
	mu sync.Mutex
	m  map[weak.Pointer[Page]]struct{}
}

// trackPage counts p until it is collected (NewPage).
func trackPage(p *Page) {
	pagesMade.Add(1)
	wp := weak.Make(p)
	livePages.mu.Lock()
	if livePages.m == nil {
		livePages.m = map[weak.Pointer[Page]]struct{}{}
	}
	livePages.m[wp] = struct{}{}
	livePages.mu.Unlock()
	runtime.AddCleanup(p, func(wp weak.Pointer[Page]) {
		pagesFreed.Add(1)
		livePages.mu.Lock()
		delete(livePages.m, wp)
		livePages.mu.Unlock()
	}, wp)
}

// ClosedPageAddrs returns the addresses of the pages that were closed
// but are not yet collected, for internal/retain (diagnostics: after a
// collection, each is something keeping a closed page alive).
func ClosedPageAddrs() []uintptr {
	livePages.mu.Lock()
	defer livePages.mu.Unlock()
	var out []uintptr
	for wp := range livePages.m {
		if p := wp.Value(); p != nil {
			p.mu.Lock()
			closed := p.closed
			p.mu.Unlock()
			if closed {
				out = append(out, reflect.ValueOf(p).Pointer())
			}
		}
	}
	return out
}

// trackDoc counts ds until it is collected (newDoc).
func trackDoc(ds *docState) {
	docsMade.Add(1)
	runtime.AddCleanup(ds, func(struct{}) { docsFreed.Add(1) }, struct{}{})
}

// goneDocs are the destroyed documents (docState.destroy: navigated
// away from and not cached, evicted from the back/forward cache, or of
// a closed page) that are not collected yet.
var goneDocs struct {
	mu sync.Mutex
	m  map[weak.Pointer[docState]]struct{}
}

// docGone records that ds was destroyed (docState.destroy).
func docGone(ds *docState) {
	wd := weak.Make(ds)
	goneDocs.mu.Lock()
	if goneDocs.m == nil {
		goneDocs.m = map[weak.Pointer[docState]]struct{}{}
	}
	_, known := goneDocs.m[wd]
	goneDocs.m[wd] = struct{}{}
	goneDocs.mu.Unlock()
	if !known {
		runtime.AddCleanup(ds, func(wd weak.Pointer[docState]) {
			goneDocs.mu.Lock()
			delete(goneDocs.m, wd)
			goneDocs.mu.Unlock()
		}, wd)
	}
}

// StrayDocAddrs returns the addresses of the destroyed documents that
// are not yet collected, for internal/retain (diagnostics: after a
// collection, each is something keeping alive a document that nothing
// should use any more, with its DOM, style and script heap).
func StrayDocAddrs() []uintptr {
	goneDocs.mu.Lock()
	defer goneDocs.mu.Unlock()
	var out []uintptr
	for wd := range goneDocs.m {
		if ds := wd.Value(); ds != nil {
			out = append(out, reflect.ValueOf(ds).Pointer())
		}
	}
	return out
}

// DocCounts reports the documents the page holds on purpose: those of
// its current frame tree, and those of its back/forward cache (and the
// number of cache entries). Loop goroutine (Page.Do).
func (d *Doc) DocCounts() (current, cached, entries int) {
	if d == nil || d.ds == nil {
		return 0, 0, 0
	}
	p := d.ds.p
	current = len(p.allDocs())
	for _, be := range p.bf.entries {
		cached += len(bfTree(be.ds))
	}
	return current, cached, len(p.bf.entries)
}

// LiveCounts reports the pages and documents created and not yet freed
// by the garbage collector.
func LiveCounts() (pages, docs int64) {
	return pagesMade.Load() - pagesFreed.Load(), docsMade.Load() - docsFreed.Load()
}

func init() {
	memstats.Register("engine/pages-live", func() (int64, int64) {
		p, _ := LiveCounts()
		return 0, p
	})
	memstats.Register("engine/docs-live", func() (int64, int64) {
		_, d := LiveCounts()
		return 0, d
	})
	memstats.Register("engine/images-decoded", func() (int64, int64) { return procImageBytes.Load(), 0 })
	memstats.Register("engine/webfonts", func() (int64, int64) { return procFontBytes.Load(), 0 })
	memstats.Register("engine/bfcache", func() (int64, int64) { return bfProcBytes.Load(), 0 })
	memstats.Register("engine/decodes", func() (int64, int64) {
		n, b := decodeStats()
		return b, int64(n)
	})
	memstats.Register("dom/budget", func() (int64, int64) { return dom.ProcessBudgetUsage(), 0 })
}
