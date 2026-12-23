package layout

import (
	"image"
	"math"
	"runtime"
	"testing"
	"time"

	"browser/internal/geom"
)

// TestPaintCacheProcessBudget: every document has its own shadow/filter
// cache; together they stay within paintCacheProcBudget (a page of frames
// used to keep 32 MiB per frame), entries are charged their overhead and
// capped in number, and the bytes of a collected cache are returned.
func TestPaintCacheProcessBudget(t *testing.T) {
	oldP, oldE := paintCacheProcBudget, paintCacheMaxEntries
	defer func() { paintCacheProcBudget, paintCacheMaxEntries = oldP, oldE }()
	base := paintCaches.bytes.Load()
	paintCacheProcBudget = base + 200000
	mk := func(n int) *image.Alpha { return image.NewAlpha(image.Rect(0, 0, n, 1)) }
	caches := make([]*paintCacheT, 12)
	for i := range caches {
		caches[i] = new(paintCacheT)
		for j := 0; j < 40; j++ {
			caches[i].put(shadowKey{w: float64(j)}, mk(1000), 1000)
			if got := paintCaches.bytes.Load(); got > paintCacheProcBudget {
				t.Fatalf("cache %d entry %d: process total %d over the budget %d", i, j, got, paintCacheProcBudget)
			}
		}
		if caches[i].get(shadowKey{w: 39}) == nil {
			t.Fatalf("cache %d: newest entry not kept", i)
		}
	}

	// tiny entries: overhead charged, count capped
	paintCacheProcBudget = 1 << 40
	paintCacheMaxEntries = 500
	c := new(paintCacheT)
	for i := 0; i < 3000; i++ {
		c.put(shadowKey{w: float64(i)}, mk(1), 1)
	}
	if c.lru.Len() > paintCacheMaxEntries || c.bytes != c.lru.Len()*(1+paintCacheEntryOverhead) {
		t.Fatalf("tiny entries: %d entries, %d bytes", c.lru.Len(), c.bytes)
	}
	// a NaN key could never be evicted: not stored
	c.put(filterKey{base: geom.Matrix{A: math.NaN()}}, mk(1), 1)
	if c.lru.Len() != len(c.m) {
		t.Fatalf("NaN key stored: %d entries, %d map slots", c.lru.Len(), len(c.m))
	}

	// collected caches give their bytes back
	held := paintCaches.bytes.Load() - base
	caches, c = nil, nil
	deadline := time.Now().Add(5 * time.Second)
	for paintCaches.bytes.Load()-base > 0 && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if left := paintCaches.bytes.Load() - base; left > 0 {
		t.Fatalf("%d of %d bytes still accounted after the caches were collected", left, held)
	}
}
