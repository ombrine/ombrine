package filter

import (
	"runtime"
	"sync"

	"browser/internal/scratch"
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

// u16Pool recycles the uint16 work buffers of blurs (a page blurs many
// box shadows per frame), across GC cycles (internal/scratch).
var u16Pool = scratch.New[uint16](64<<20, 8)

// getU16 returns a zeroed buffer of length n.
func getU16(n int) []uint16 { return u16Pool.Get(n) }

// putU16 returns a getU16 buffer (nothing may use it after).
func putU16(b []uint16) { u16Pool.Put(b) }

// u8Pool recycles uint8 work buffers (drop-shadow alpha masks).
var u8Pool = scratch.New[uint8](32<<20, 8)

// getU8 returns a zeroed buffer of length n.
func getU8(n int) []uint8 { return u8Pool.Get(n) }

// putU8 returns a getU8 buffer (nothing may use it after).
func putU8(b []uint8) { u8Pool.Put(b) }
