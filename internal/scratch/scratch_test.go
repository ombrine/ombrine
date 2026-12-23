package scratch

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestGetPut(t *testing.T) {
	p := New[uint8](1<<20, 4)
	b := p.Get(100)
	if len(b) != 100 || cap(b) != 128 {
		t.Fatalf("Get(100): len %d cap %d", len(b), cap(b))
	}
	for i := range b {
		b[i] = 7
	}
	p.Put(b)
	c := p.Get(120)
	if &c[0] != &b[0] {
		t.Fatalf("Get after Put did not reuse the buffer")
	}
	for i, v := range c {
		if v != 0 {
			t.Fatalf("reused buffer not zeroed at %d", i)
		}
	}
	if st := p.Stats(); st.Hits != 1 || st.Misses != 1 {
		t.Fatalf("stats %+v", st)
	}
	if p.Get(0) != nil {
		t.Fatalf("Get(0) != nil")
	}
	big := p.Get(2 << 20) // over MaxBytes: plain allocation, not pooled
	p.Put(big)
	if st := p.Stats(); st.Bytes != 0 {
		t.Fatalf("oversized buffer pooled: %+v", st)
	}
	p.Put(make([]uint8, 100)) // not a pool size
	if st := p.Stats(); st.Bytes != 0 {
		t.Fatalf("odd-sized buffer pooled: %+v", st)
	}
}

func TestBounds(t *testing.T) {
	p := New[uint32](4096, 2) // 4 KiB: 4 buffers of 256 elements at most by size
	for i := 0; i < 5; i++ {
		p.Put(make([]uint32, 64))
	}
	if st := p.Stats(); st.Bytes != 2*64*4 {
		t.Fatalf("per-class bound: %+v", st)
	}
	for i := 0; i < 4; i++ {
		p.Put(make([]uint32, 512)) // 2 KiB each
	}
	if st := p.Stats(); st.Bytes > 4096 {
		t.Fatalf("byte bound: %+v", st)
	}
}

func TestPointersCleared(t *testing.T) {
	p := New[*int](1<<20, 4)
	b := p.Get(64)
	x := 1
	b[3] = &x
	p.Put(b)
	p.mu.Lock()
	held := p.free[class(64)][0]
	p.mu.Unlock()
	if held[3] != nil {
		t.Fatalf("pooled pointer slice not cleared")
	}
}

func TestTrim(t *testing.T) {
	p := New[uint8](1<<20, 8)
	for i := 0; i < 3; i++ {
		p.Put(make([]uint8, 1024))
	}
	p.trim(false) // low water 0: nothing dropped, low = 3
	if st := p.Stats(); st.Bytes != 3*1024 {
		t.Fatalf("first trim dropped buffers: %+v", st)
	}
	p.Put(p.Get(1000)) // one in use for a while: low water 2
	p.trim(false)
	if st := p.Stats(); st.Bytes != 1024 {
		t.Fatalf("after trim: %+v, want one buffer", st)
	}
	p.trim(false)
	if st := p.Stats(); st.Bytes != 0 {
		t.Fatalf("unused buffer kept: %+v", st)
	}
	p.Put(make([]uint8, 64))
	Drop()
	if st := p.Stats(); st.Bytes != 0 {
		t.Fatalf("Drop left %+v", st)
	}
}

// GC cycles trim idle pools on their own.
func TestGCTrims(t *testing.T) {
	p := New[uint8](1<<20, 8)
	p.Put(make([]uint8, 4096))
	for i := 0; i < 4 && p.Stats().Bytes > 0; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if st := p.Stats(); st.Bytes != 0 {
		t.Fatalf("idle pool not trimmed by GC: %+v", st)
	}
}

func TestConcurrent(t *testing.T) {
	p := New[float32](1<<22, 16)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				b := p.Get(100 + (i*g)%5000)
				b[0] = 1
				p.Put(b)
			}
		}(g)
	}
	wg.Wait()
	if st := p.Stats(); st.Bytes > 1<<22 || st.Hits == 0 {
		t.Fatalf("stats %+v", st)
	}
}
