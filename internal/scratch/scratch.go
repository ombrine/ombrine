// Package scratch recycles short-lived work buffers (frame- and
// pass-scoped: layer pixels, rasterizer accumulators, blur rows, diff
// tables) through one mechanism instead of a sync.Pool per site.
//
// A Pool keeps freed slices in power-of-two size classes. Unlike
// sync.Pool it is not emptied by every garbage collection, which dropped
// most pooled buffers on allocation-heavy pages (one cycle every few
// hundred ms) and turned the pools into allocators: buffers survive as
// long as they are reused. After each GC cycle a pool drops the buffers
// of a class that sat unused through the whole cycle (the class's low
// water mark), so a page that stops painting gives its scratch back
// within two cycles; Drop empties every pool (the process went quiet:
// internal/gctune calls it before returning memory to the OS). A pool
// holds at most MaxBytes and MaxPerClass buffers per class; larger
// requests are plain allocations.
//
// Get returns a zeroed slice. Put hands a slice back: nothing may use it
// afterwards, and a slice of a pointer type is cleared so that the pool
// keeps nothing alive. Pools are safe for concurrent use.
package scratch

import (
	"math/bits"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
)

const (
	minShift = 6  // 64 elements
	maxShift = 30 // never reached: MaxBytes bounds a class first
)

// Pool is a size-classed free list of []T. The zero value is not usable:
// declare pools with New.
type Pool[T any] struct {
	maxBytes   int64
	perClass   int
	elem       int64
	mu         sync.Mutex
	free       [maxShift + 1][][]T
	low        [maxShift + 1]int // fewest free buffers of the class since the last trim
	bytes      int64
	hits, miss atomic.Int64
}

// Stats is the activity of a pool since it was created.
type Stats struct {
	Hits, Misses int64
	Bytes        int64 // currently held
}

type trimmer interface {
	trim(all bool)
}

var (
	regMu    sync.Mutex
	registry []trimmer
	armOnce  sync.Once
)

// New returns a pool that holds at most maxBytes of free buffers and
// perClass buffers per size class.
func New[T any](maxBytes int64, perClass int) *Pool[T] {
	var z T
	p := &Pool[T]{maxBytes: maxBytes, perClass: max(perClass, 1), elem: max(int64(unsafe.Sizeof(z)), 1)}
	regMu.Lock()
	registry = append(registry, p)
	regMu.Unlock()
	armOnce.Do(arm)
	return p
}

func class(n int) int {
	return max(bits.Len(uint(n-1)), minShift)
}

// Get returns a zeroed slice of length n (capacity a power of two when
// it came from or may go to the pool).
func (p *Pool[T]) Get(n int) []T {
	if n <= 0 {
		return nil
	}
	k := class(n)
	if k > maxShift || int64(1)<<k*p.elem > p.maxBytes {
		return make([]T, n)
	}
	p.mu.Lock()
	if l := len(p.free[k]); l > 0 {
		b := p.free[k][l-1]
		p.free[k][l-1] = nil
		p.free[k] = p.free[k][:l-1]
		if l-1 < p.low[k] {
			p.low[k] = l - 1
		}
		p.bytes -= int64(cap(b)) * p.elem
		p.mu.Unlock()
		p.hits.Add(1)
		b = b[:n]
		clear(b)
		return b
	}
	p.low[k] = 0
	p.mu.Unlock()
	p.miss.Add(1)
	return make([]T, n, 1<<k)
}

// Put returns b to the pool (nothing may use it afterwards). Slices that
// did not come from Get with a pooled size are dropped.
func (p *Pool[T]) Put(b []T) {
	c := cap(b)
	if c < 1<<minShift || c&(c-1) != 0 {
		return
	}
	k := bits.Len(uint(c - 1))
	sz := int64(c) * p.elem
	if k > maxShift || sz > p.maxBytes {
		return
	}
	b = b[:c]
	if hasPointers[T]() {
		clear(b)
	}
	p.mu.Lock()
	if len(p.free[k]) < p.perClass && p.bytes+sz <= p.maxBytes {
		p.free[k] = append(p.free[k], b)
		p.bytes += sz
	}
	p.mu.Unlock()
}

// Stats returns the pool's counters.
func (p *Pool[T]) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Stats{Hits: p.hits.Load(), Misses: p.miss.Load(), Bytes: p.bytes}
}

// trim drops the buffers of each class that stayed unused since the last
// trim (all: every buffer).
func (p *Pool[T]) trim(all bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := range p.free {
		n := p.low[k]
		if all {
			n = len(p.free[k])
		}
		n = min(n, len(p.free[k]))
		for i := 0; i < n; i++ {
			b := p.free[k][i]
			p.bytes -= int64(cap(b)) * p.elem
			p.free[k][i] = nil
		}
		p.free[k] = append(p.free[k][:0], p.free[k][n:]...)
		clear(p.free[k][len(p.free[k]):cap(p.free[k])])
		p.low[k] = len(p.free[k])
	}
}

// Drop empties every pool.
func Drop() { trimAll(true) }

func trimAll(all bool) {
	regMu.Lock()
	rs := append([]trimmer(nil), registry...)
	regMu.Unlock()
	for _, r := range rs {
		r.trim(all)
	}
}

// sentinel is allocated per GC cycle; its cleanup trims the pools after
// the cycle that found it unreachable and re-arms the next one.
type sentinel struct{ _ [16]byte }

func arm() {
	s := &sentinel{}
	runtime.AddCleanup(s, func(struct{}) {
		trimAll(false)
		arm()
	}, struct{}{})
}

// hasPointers reports whether T holds pointers (its slices must be
// cleared before they are pooled).
func hasPointers[T any]() bool {
	var z T
	switch any(z).(type) {
	case uint8, int8, uint16, int16, uint32, int32, uint64, int64, uint, int, float32, float64, uintptr, bool:
		return false
	}
	return true
}
