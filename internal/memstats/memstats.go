// Package memstats is a process-wide registry of memory gauges: the
// caches and pools that outlive a single page (glyph and shaping caches,
// the JS code cache, decoded images, the back/forward cache, live page
// and document counts). Packages register a gauge from init; developer
// tools (cmd/soak) and diagnostics read them all with Snapshot.
//
// A gauge must be cheap and safe from any goroutine: it reads atomics
// or takes a short lock, never waits on a page's event loop.
package memstats

import (
	"sort"
	"sync"
)

// Stat is one gauge reading. Bytes is the memory held (estimate, 0 if
// not known); Count the number of entries (objects, pages, documents).
type Stat struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Count int64  `json:"count"`
}

// Gauge reports a cache's size.
type Gauge func() (bytes, count int64)

var (
	mu     sync.Mutex
	gauges = map[string]Gauge{}
)

// maxGauges bounds the registry (gauges are registered from init, so a
// handful per package).
const maxGauges = 1024

// Register adds (or replaces) the gauge called name, conventionally
// "package/what" (e.g. "js/codecache").
func Register(name string, g Gauge) {
	if g == nil || name == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := gauges[name]; !ok && len(gauges) >= maxGauges {
		return
	}
	gauges[name] = g
}

// Snapshot reads every gauge, sorted by name.
func Snapshot() []Stat {
	mu.Lock()
	names := make([]string, 0, len(gauges))
	gs := make([]Gauge, 0, len(gauges))
	for n := range gauges {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		gs = append(gs, gauges[n])
	}
	mu.Unlock()
	out := make([]Stat, len(names))
	for i, n := range names {
		b, c := gs[i]()
		out[i] = Stat{Name: n, Bytes: b, Count: c}
	}
	return out
}
