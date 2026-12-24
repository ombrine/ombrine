package webapi

import (
	"math"
	"sync"
	"time"

	"browser/js"
)

// performance.memory (Chromium's MemoryInfo, windows only): the script
// heap's size as Chromium reports it without --enable-precise-memory-info.
// The sizes are rounded to one of 100 buckets of three significant digits
// between 10 MB and 4 GB and refreshed at most every twenty minutes, so
// they say little about the page; the limit is Chromium's 64-bit desktop
// value.

// jsHeapSizeLimit is Chromium 156's limit on 64-bit desktop systems.
const jsHeapSizeLimit = 4395630592

// memoryInfoRefresh is how long Chromium keeps bucketized sizes.
const memoryInfoRefresh = 20 * time.Minute

// memoryInfoCache holds the owning window's quantized heap measurement so
// performance.memory never leaks measurements across windows, origins, or
// profiles.
type memoryInfoCache struct {
	at          time.Time
	used, total int64
}

type memoryInfo struct{ used, total int64 }

// Stub: totalJSHeapSize is the used size plus a quarter (the runtime has
// no separate committed-heap figure); see webapi/TODO.md.
func (w *Window) installMemoryInfo(perf *Class) {
	mi := w.HiddenClass("MemoryInfo", "")
	get := func(c *Call) *memoryInfo { return HostAs[*memoryInfo](c) }
	mi.Getter("totalJSHeapSize", func(c *Call) js.Value { return Num(float64(get(c).total)) })
	mi.Getter("usedJSHeapSize", func(c *Call) js.Value { return Num(float64(get(c).used)) })
	mi.Getter("jsHeapSizeLimit", func(c *Call) js.Value { get(c); return Num(jsHeapSizeLimit) })
	perf.Getter("memory", func(c *Call) js.Value {
		used, total := w.heapSizes()
		return w.rt.NewHostObject(mi.JS, &memoryInfo{used: used, total: total}).Value()
	})
}

// heapSizes returns the bucketized used and total heap sizes for this
// window's runtime, refreshed at most every memoryInfoRefresh.
func (w *Window) heapSizes() (used, total int64) {
	if w.closed {
		m := quantizeMemorySize(0)
		return m, m
	}
	now := w.host.Now()
	cache := &w.perf.memInfo
	if cache.used == 0 || now.Sub(cache.at) >= memoryInfoRefresh || now.Before(cache.at) {
		u := w.rt.MemoryUsage()
		cache.used = quantizeMemorySize(u)
		cache.total = quantizeMemorySize(u + u/4)
		cache.at = now
	}
	return cache.used, cache.total
}

// clearMemoryInfo drops the cached measurement when the window closes.
func (w *Window) clearMemoryInfo() {
	w.perf.memInfo = memoryInfoCache{}
}

var memoryBuckets = sync.OnceValue(func() []int64 {
	// Blink's QuantizeMemorySize table (memory_info.cc), with its float
	// arithmetic
	const n = 100
	b := make([]int64, n)
	next := float32(10000000.0)
	const largest = float32(4000000000.0)
	scale := float32(math.Exp(math.Log(float64(largest/next)) / n))
	pow10 := int64(math.Pow(10, math.Floor(math.Log10(float64(next)))+1) + 0.5)
	gran := pow10 / 1000
	for i := range b {
		cur := int64(next)
		b[i] = cur - cur%gran
		next *= scale
		if int64(next) >= pow10 {
			pow10 *= 10
			gran *= 10
		}
		if i > 0 && b[i] < b[i-1] {
			b[i] = math.MaxInt64
		}
	}
	return b
})

// quantizeMemorySize is the smallest bucket holding size.
func quantizeMemorySize(size int64) int64 {
	b := memoryBuckets()
	for _, s := range b {
		if size <= s {
			return s
		}
	}
	return b[len(b)-1]
}
