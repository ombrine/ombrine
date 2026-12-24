package remote

import (
	"sort"
	"sync"
)

// arena is the helper's allocator for frames in shared memory
// (hw.FrameAllocator): first fit over page-aligned spans. When it is full
// NewFrame falls back to the heap and the frame is copied into the
// request's channel instead.
type arena struct {
	base []byte
	mu   sync.Mutex
	free []span // sorted by offset, coalesced
	live int
}

type span struct{ off, n int }

const maxArenaFrames = 1024

func newArena(b []byte) *arena {
	a := &arena{base: b}
	if len(b) > 0 {
		a.free = []span{{0, len(b)}}
	}
	return a
}

// Alloc implements hw.FrameAllocator.
func (a *arena) Alloc(n int) ([]byte, func(), bool) {
	if n <= 0 {
		return nil, nil, false
	}
	n = (n + arenaAlign - 1) &^ (arenaAlign - 1)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.live >= maxArenaFrames {
		return nil, nil, false
	}
	for i, s := range a.free {
		if s.n < n {
			continue
		}
		off := s.off
		if s.n == n {
			a.free = append(a.free[:i], a.free[i+1:]...)
		} else {
			a.free[i] = span{s.off + n, s.n - n}
		}
		a.live++
		var once sync.Once
		return a.base[off : off+n : off+n], func() { once.Do(func() { a.put(off, n) }) }, true
	}
	return nil, nil, false
}

func (a *arena) put(off, n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.live--
	i := sort.Search(len(a.free), func(i int) bool { return a.free[i].off > off })
	a.free = append(a.free, span{})
	copy(a.free[i+1:], a.free[i:])
	a.free[i] = span{off, n}
	// Coalesce with the neighbours.
	if i+1 < len(a.free) && a.free[i].off+a.free[i].n == a.free[i+1].off {
		a.free[i].n += a.free[i+1].n
		a.free = append(a.free[:i+1], a.free[i+2:]...)
	}
	if i > 0 && a.free[i-1].off+a.free[i-1].n == a.free[i].off {
		a.free[i-1].n += a.free[i].n
		a.free = append(a.free[:i], a.free[i+1:]...)
	}
}

// inUse reports the bytes allocated (tests).
func (a *arena) inUse() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.base)
	for _, s := range a.free {
		n -= s.n
	}
	return n
}
