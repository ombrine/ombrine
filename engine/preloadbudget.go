package engine

import (
	"strings"
	"time"
)

// Memory of unconsumed preloads.
//
// A speculative fetch (preload scanner, <link rel=preload>) waits in the
// preload cache (scripts.go: ds.preloads, ds.corsPreloads) for the
// consumer of the same URL and destination. Nothing else ever took an
// unconsumed entry out, so a page of <link rel=preload as=fetch> to
// distinct URLs of one cacheable 8 MiB response held all those bodies
// for the document's lifetime (100 links of a 4 KB page: 800 MiB; 200:
// out of memory). Now:
//
//   - the bodies of completed unconsumed preloads are counted (pl.held),
//     at most maxPreloadHeldBytes and maxPreloadHeld entries per
//     document; past them the oldest completed entries are evicted;
//   - after the load event, an entry still unconsumed preloadUnusedAfter
//     after its response arrived is dropped, and a <link rel=preload>
//     one logs Chromium's "preloaded ... but not used" warning;
//   - preload keys ignore the URL fragment, as Chromium's (its memory
//     cache and preload matching strip it): href=/big#1 and /big#2 are
//     one fetch.
//
// A consumer arriving after its entry was dropped fetches again (the
// HTTP cache usually has it). The bytes every fetch of the document
// received are capped by fetch.go docBytes.

const (
	maxPreloadHeldBytes = 64 << 20
	maxPreloadHeld      = 512
)

// preloadUnusedAfter is how long a preload may stay unconsumed after the
// load event (Chromium warns about unused preloads 3 s after load).
// A variable so tests can shorten it.
var preloadUnusedAfter = 3 * time.Second

// preloadMem is a document's unconsumed-preload accounting (ds.pl, loop
// goroutine only).
type preloadMem struct {
	ents  map[*future]*preloadEnt
	order []*future // completed entries, oldest first (may hold stale ones)
	held  int64     // body bytes of completed unconsumed entries
	nDone int       // completed unconsumed entries
	sweep bool      // a sweep is scheduled
	warns int       // unused-preload warnings logged
}

type preloadEnt struct {
	evict func() // removes the entry from its preload map
	size  int64
	done  time.Time // response arrived (zero while in flight)
	link  bool      // started by <link rel=preload>
	url   string
}

// preloadKeyURL is the preload cache key of a URL: without its fragment.
func preloadKeyURL(u interface{ String() string }) string {
	s := u.String()
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	return s
}

// trackPreload starts accounting for a preload entry; evict removes it
// from its map.
func (ds *docState) trackPreload(f *future, evict func()) {
	if f == nil {
		return
	}
	if ds.pl.ents == nil {
		ds.pl.ents = map[*future]*preloadEnt{}
	}
	e := &preloadEnt{evict: evict, url: f.url}
	ds.pl.ents[f] = e
	ds.onDone(f, "networking", func() {
		if ds.pl.ents[f] != e {
			return // consumed or dropped meanwhile
		}
		if f.resp != nil {
			e.size = int64(len(f.resp.Body))
		}
		e.done = time.Now()
		ds.pl.held += e.size
		ds.pl.nDone++
		ds.pl.order = append(ds.pl.order, f)
		ds.trimPreloads()
		if ds.loadFired {
			ds.schedulePreloadSweep()
		}
	})
}

// markLinkPreload records that f serves a <link rel=preload>.
func (ds *docState) markLinkPreload(f *future) {
	if e := ds.pl.ents[f]; e != nil {
		e.link = true
	}
}

// untrackPreload ends the accounting of an entry its consumer took.
func (ds *docState) untrackPreload(f *future) {
	e := ds.pl.ents[f]
	if e == nil {
		return
	}
	delete(ds.pl.ents, f)
	if !e.done.IsZero() {
		ds.pl.held -= e.size
		ds.pl.nDone--
		// a completed entry is in pl.order: forget it there too, or the
		// consumed response (a script's or a font's whole body) stays
		// alive until the next compaction, which may never come
		for i, o := range ds.pl.order {
			if o == f {
				ds.pl.order[i] = nil
				break
			}
		}
	}
}

// dropPreload removes an unconsumed entry from the preload cache.
func (ds *docState) dropPreload(f *future) {
	e := ds.pl.ents[f]
	if e == nil {
		return
	}
	ds.untrackPreload(f)
	e.evict()
}

// trimPreloads evicts the oldest completed entries while the document
// holds more than its budget.
func (ds *docState) trimPreloads() {
	pl := &ds.pl
	for (pl.held > maxPreloadHeldBytes || pl.nDone > maxPreloadHeld) && len(pl.order) > 0 {
		f := pl.order[0]
		pl.order[0] = nil
		pl.order = pl.order[1:]
		if e := pl.ents[f]; e != nil && !e.done.IsZero() {
			ds.dropPreload(f)
		}
	}
	ds.compactPreloadOrder()
}

// compactPreloadOrder drops stale entries from pl.order once they
// dominate it, so consumed entries do not accumulate there.
func (ds *docState) compactPreloadOrder() {
	pl := &ds.pl
	if len(pl.order) <= 2*pl.nDone+16 {
		return
	}
	keep := make([]*future, 0, pl.nDone)
	for _, f := range pl.order {
		if e := pl.ents[f]; e != nil && !e.done.IsZero() {
			keep = append(keep, f)
		}
	}
	pl.order = keep
}

// schedulePreloadSweep arranges for sweepPreloads to run once the oldest
// completed entry is due (after the load event).
func (ds *docState) schedulePreloadSweep() {
	if ds.pl.sweep || len(ds.pl.ents) == 0 || ds.unloaded {
		return
	}
	ds.pl.sweep = true
	time.AfterFunc(preloadUnusedAfter, func() {
		ds.post("networking", ds.sweepPreloads)
	})
}

// sweepPreloads drops the entries unconsumed preloadUnusedAfter after
// their response arrived (the load event has fired), with Chromium's
// console warning for <link rel=preload> ones, and reschedules itself
// while entries remain.
func (ds *docState) sweepPreloads() {
	ds.pl.sweep = false
	if ds.unloaded {
		return
	}
	now := time.Now()
	for _, f := range append([]*future(nil), ds.pl.order...) {
		e := ds.pl.ents[f]
		if e == nil || e.done.IsZero() || now.Sub(e.done) < preloadUnusedAfter {
			continue
		}
		ds.dropPreload(f)
		if e.link && ds.pl.warns < 32 {
			ds.pl.warns++
			ds.p.console("warn", "The resource "+redactRaw(e.url)+" was preloaded using link preload but not used within a few seconds from the window's load event. Please make sure it has an appropriate `as` value and it is preloaded intentionally.")
		}
	}
	ds.compactPreloadOrder()
	ds.schedulePreloadSweep()
}
