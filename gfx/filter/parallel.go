package filter

import (
	"runtime"
	"sync"
)

// Large blurs split independent rows or columns between goroutines. Each
// part is computed exactly as it would be sequentially, so the result does
// not depend on the split.

const (
	parallelMin  = 64 << 10 // elements below which work stays on one goroutine
	parallelCols = 64       // smallest column group of a vertical pass
)

// Workers bounds the goroutines of one filter operation (<= 1: none).
var Workers = runtime.GOMAXPROCS(0)

// parallelFor calls fn on consecutive ranges [lo, hi) covering [0, n),
// each at least minChunk long, on up to Workers goroutines, and waits.
func parallelFor(n, minChunk int, fn func(lo, hi int)) {
	k := min(Workers, n/max(minChunk, 1))
	if k <= 1 {
		fn(0, n)
		return
	}
	var wg sync.WaitGroup
	var perr any
	var mu sync.Mutex
	for i := 0; i < k; i++ {
		lo, hi := n*i/k, n*(i+1)/k
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if e := recover(); e != nil {
					mu.Lock()
					perr = e
					mu.Unlock()
				}
			}()
			fn(lo, hi)
		}()
	}
	wg.Wait()
	if perr != nil {
		panic(perr) // re-raised on the caller's goroutine
	}
}

// u16Pools recycles the uint16 work buffers of blurs by power-of-two
// capacity (a page blurs many box shadows per frame).
var u16Pools [27]sync.Pool

// getU16 returns a zeroed buffer of length n.
func getU16(n int) []uint16 {
	k := 0
	for 1<<k < n {
		k++
	}
	if n <= 0 || k >= len(u16Pools) {
		return make([]uint16, n)
	}
	if v, ok := u16Pools[k].Get().(*[]uint16); ok {
		b := (*v)[:n]
		clear(b)
		return b
	}
	return make([]uint16, n, 1<<k)
}

func putU16(b []uint16) {
	c := cap(b)
	if c == 0 || c&(c-1) != 0 {
		return
	}
	k := 0
	for 1<<k < c {
		k++
	}
	if k >= len(u16Pools) {
		return
	}
	b = b[:c]
	u16Pools[k].Put(&b)
}
