package sharedmem

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewAndGrow(t *testing.T) {
	if _, err := New(-1, 0, false); err == nil {
		t.Fatal("negative length accepted")
	}
	if _, err := New(8, 4, true); err == nil {
		t.Fatal("length > max accepted")
	}
	b, err := New(8, 64, true)
	if err != nil {
		t.Fatal(err)
	}
	if b.Len() != 8 || b.Max() != 64 || len(b.Bytes()) != 8 || cap(b.Bytes()) != 8 {
		t.Fatalf("len %d max %d", b.Len(), b.Max())
	}
	old := b.Bytes()
	old[3] = 7
	if !b.GrowTo(16) || b.Len() != 16 || b.Bytes()[3] != 7 {
		t.Fatal("grow")
	}
	if b.GrowTo(8) || b.GrowTo(65) {
		t.Fatal("shrink or overgrow accepted")
	}
	if !b.GrowTo(16) {
		t.Fatal("grow to same length")
	}
	if o, ok := b.GrowBy(48); !ok || o != 16 || b.Len() != 64 {
		t.Fatal("GrowBy")
	}
	if _, ok := b.GrowBy(1); ok {
		t.Fatal("GrowBy past max")
	}
	f, _ := New(4, 100, false)
	if f.Max() != 4 || f.GrowTo(5) {
		t.Fatal("fixed buffer grew")
	}
	z, _ := New(0, 0, false)
	if z.Load(0, 4) != 0 || len(z.Bytes()) != 0 {
		t.Fatal("empty buffer")
	}
}

func TestAtomicsBasics(t *testing.T) {
	b, _ := New(16, 0, false)
	for _, size := range []int{1, 2, 4, 8} {
		m := mask(size)
		off := 8
		b.Store(off, size, 0)
		b.Store(off, size, ^uint64(0))
		if got := b.Load(off, size); got != m {
			t.Fatalf("size %d: store/load %x", size, got)
		}
		if old := b.RMW(off, size, OpAdd, 2); old != m {
			t.Fatalf("size %d: add old %x", size, old)
		}
		if got := b.Load(off, size); got != 1 {
			t.Fatalf("size %d: add wrap %x", size, got)
		}
		b.RMW(off, size, OpSub, 3)
		if got := b.Load(off, size); got != m-1 {
			t.Fatalf("size %d: sub %x", size, got)
		}
		b.RMW(off, size, OpAnd, 0xf0)
		b.RMW(off, size, OpOr, 0x01)
		b.RMW(off, size, OpXor, 0x10)
		if got := b.Load(off, size); got != 0xe1 {
			t.Fatalf("size %d: bitops %x", size, got)
		}
		if old := b.RMW(off, size, OpXchg, 5); old != 0xe1 {
			t.Fatalf("size %d: xchg %x", size, old)
		}
		if old := b.CompareExchange(off, size, 4, 9); old != 5 || b.Load(off, size) != 5 {
			t.Fatalf("size %d: failed cmpxchg changed value", size)
		}
		if old := b.CompareExchange(off, size, 5|^m, 9); old != 5 || b.Load(off, size) != 9 {
			t.Fatalf("size %d: cmpxchg", size)
		}
		b.Store(off, size, 0)
	}
	// sub-word operations leave neighbours alone
	b.Store(0, 8, 0)
	b.Store(1, 1, 0xab)
	b.Store(2, 2, 0x1234)
	raw := b.Bytes()
	if raw[0] != 0 || raw[1] != 0xab || b.Load(4, 4) != 0 || (le && (raw[2] != 0x34 || raw[3] != 0x12)) {
		t.Fatalf("neighbours: % x", raw[:8])
	}
	if b.Load(1, 1) != 0xab || b.Load(2, 2) != 0x1234 {
		t.Fatal("sub-word load")
	}
	// invalid accesses are no-ops
	for _, c := range [][2]int{{1, 4}, {-4, 4}, {16, 4}, {12, 8}, {3, 2}, {0, 3}} {
		b.Store(c[0], c[1], 1)
		if b.Load(c[0], c[1]) != 0 || b.RMW(c[0], c[1], OpAdd, 1) != 0 || b.CompareExchange(c[0], c[1], 0, 1) != 0 {
			t.Fatalf("invalid access %v not a no-op", c)
		}
	}
}

func TestAtomicsConcurrent(t *testing.T) {
	b, _ := New(64, 0, false)
	const g, n = 8, 2000
	var wg sync.WaitGroup
	for i := 0; i < g; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < n; j++ {
				b.RMW(0, 1, OpAdd, 1)
				b.RMW(2, 2, OpAdd, 1)
				b.RMW(4, 4, OpAdd, 1)
				b.RMW(8, 8, OpAdd, 1)
				b.RMW(1, 1, OpXor, 1)
				for {
					old := b.Load(16, 4)
					if b.CompareExchange(16, 4, old, old+1) == old {
						break
					}
				}
			}
		}()
	}
	wg.Wait()
	if b.Load(0, 1) != (g*n)&0xff || b.Load(2, 2) != g*n || b.Load(4, 4) != g*n || b.Load(8, 8) != g*n || b.Load(16, 4) != g*n {
		t.Fatalf("counters %d %d %d %d %d", b.Load(0, 1), b.Load(2, 2), b.Load(4, 4), b.Load(8, 8), b.Load(16, 4))
	}
	if b.Load(1, 1) != 0 { // g*n xors of 1: even count
		t.Fatalf("xor byte %d", b.Load(1, 1))
	}
}

func TestWaitNotify(t *testing.T) {
	b, _ := New(16, 0, false)
	a := NewAgent(true)
	if r := b.Wait(a, 0, 4, 1, Forever); r != WaitNotEqual {
		t.Fatalf("not-equal: %v", r)
	}
	if r := b.Wait(a, 0, 4, 0, 0); r != WaitTimedOut {
		t.Fatalf("zero timeout: %v", r)
	}
	if r := b.Wait(a, 0, 4, 0, 5*time.Millisecond); r != WaitTimedOut {
		t.Fatalf("timeout: %v", r)
	}
	if r := b.Wait(a, 2, 4, 0, Forever); r != WaitInvalid {
		t.Fatalf("misaligned: %v", r)
	}
	res := make(chan WaitResult, 3)
	for i := 0; i < 3; i++ {
		go func() { res <- b.Wait(NewAgent(true), 8, 8, 0, Forever) }()
	}
	waitFor(t, func() bool { return b.Waiters(8) == 3 })
	if n := b.Notify(8, 2); n != 2 {
		t.Fatalf("notify 2 woke %d", n)
	}
	for i := 0; i < 2; i++ {
		if r := <-res; r != WaitOK {
			t.Fatalf("woken: %v", r)
		}
	}
	if n := b.Notify(8, -1); n != 1 {
		t.Fatalf("notify all woke %d", n)
	}
	if r := <-res; r != WaitOK {
		t.Fatalf("woken: %v", r)
	}
	if b.Notify(8, -1) != 0 || b.Waiters(8) != 0 || len(b.waiters) != 0 {
		t.Fatal("waiters left")
	}
}

func TestWaitInterrupt(t *testing.T) {
	b, _ := New(8, 0, false)
	a := NewAgent(true)
	var blocked atomic.Int32
	a.SetBlockHook(func(on bool) {
		if on {
			blocked.Add(1)
		} else {
			blocked.Add(-1)
		}
	})
	res := make(chan WaitResult)
	go func() { res <- b.Wait(a, 0, 4, 0, Forever) }()
	waitFor(t, func() bool { return b.Waiters(0) == 1 && blocked.Load() == 1 })
	a.Interrupt()
	if r := <-res; r != WaitInterrupted {
		t.Fatalf("interrupt: %v", r)
	}
	if blocked.Load() != 0 || b.Waiters(0) != 0 {
		t.Fatal("hook or waiter left over")
	}
	if r := b.Wait(a, 0, 4, 0, Forever); r != WaitInterrupted {
		t.Fatalf("interrupted agent waited: %v", r)
	}
	a.ClearInterrupt()
	if r := b.Wait(a, 0, 4, 0, time.Millisecond); r != WaitTimedOut {
		t.Fatalf("after clear: %v", r)
	}
}

func TestWaitAsync(t *testing.T) {
	b, _ := New(8, 0, false)
	got := make(chan WaitResult, 4)
	done := func(r WaitResult) { got <- r }
	if r, _ := b.WaitAsync(0, 4, 1, Forever, done); r != WaitNotEqual {
		t.Fatalf("not-equal: %v", r)
	}
	if r, _ := b.WaitAsync(0, 4, 0, 0, done); r != WaitTimedOut {
		t.Fatalf("zero timeout: %v", r)
	}
	r, _ := b.WaitAsync(0, 4, 0, Forever, done)
	if r != WaitPending {
		t.Fatalf("pending: %v", r)
	}
	go func() { _ = b.Wait(NewAgent(true), 0, 4, 0, Forever) }()
	waitFor(t, func() bool { return b.Waiters(0) == 2 })
	if n := b.Notify(0, 1); n != 1 { // FIFO: the async waiter first
		t.Fatalf("woke %d", n)
	}
	if r := <-got; r != WaitOK {
		t.Fatalf("async: %v", r)
	}
	b.Notify(0, -1)
	if r, _ := b.WaitAsync(0, 4, 0, 2*time.Millisecond, done); r != WaitPending {
		t.Fatal("pending with timeout")
	}
	if r := <-got; r != WaitTimedOut {
		t.Fatalf("async timeout: %v", r)
	}
	_, aw := b.WaitAsync(0, 4, 0, time.Millisecond, done)
	if !aw.Cancel() || aw.Cancel() {
		t.Fatal("cancel")
	}
	time.Sleep(5 * time.Millisecond)
	select {
	case r := <-got:
		t.Fatalf("cancelled waiter called: %v", r)
	default:
	}
	if b.Waiters(0) != 0 || b.nasync != 0 {
		t.Fatal("waiters left")
	}
}

func TestTimeoutFromMillis(t *testing.T) {
	nan := 0.0
	nan = nan / nan
	for _, c := range []struct {
		ms   float64
		want time.Duration
	}{{nan, Forever}, {-1, 0}, {0, 0}, {1, time.Millisecond}, {1e-9, 1}, {1e300, Forever}} {
		if got := TimeoutFromMillis(c.ms); got != c.want {
			t.Errorf("%v: %v want %v", c.ms, got, c.want)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}
