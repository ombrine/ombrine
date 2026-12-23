package engine

import (
	"testing"
	"time"

	"browser/js"
)

// TestBFCacheMeasuresBeforeBudgetEviction: a document whose JS heap
// estimate (everything charged since the last measurement, garbage
// included) is over the byte budget is measured before it is evicted, and
// stays cached when what it really holds fits (amazon.fr results: 330 MB
// charged, 90 MB reachable, evicted by a 384 MB budget once the product
// page was opened); one that does not fit is still evicted.
func TestBFCacheMeasuresBeforeBudgetEviction(t *testing.T) {
	oldBudget, oldWait := bfProcBudget, bfMeasureWait
	bfMeasureWait = 10 * time.Millisecond
	t.Cleanup(func() { bfProcBudget, bfMeasureWait = oldBudget, oldWait })
	// garbage: about 20 MB of short-lived arrays and objects charged
	garbage := `<script>for (var i = 0; i < 60000; i++) { var o = {a: i, b: [i, i, i, i, i, i, i, i]}; }</script>`
	for _, fits := range []bool{true, false} {
		name := "fits"
		if !fits {
			name = "too-large"
		}
		t.Run(name, func(t *testing.T) {
			s := newBFServer(t, bfPages(garbage))
			tp := newWebPage(t)
			tp.load(s.URL + "/a")
			var est int64
			tp.do(func(d *Doc) {
				if r, ok := d.ds.win.(interface{ Runtime() *js.Runtime }); ok {
					est = r.Runtime().MemoryUsage()
				}
			})
			if est < 8<<20 {
				t.Fatalf("JS estimate %d bytes: the garbage was not charged", est)
			}
			// over the budget by the estimate (with DOM and images), not
			// by the reachable heap (bfProcBytes: what other tests left)
			bfProcBudget = bfProcBytes.Load() + est/2
			if !fits {
				bfProcBudget = bfProcBytes.Load() + 64<<10
			}
			tp.load(s.URL + "/b")
			tp.waitFor("measured", func(d *Doc) bool {
				return !d.ds.p.bf.measuring && (len(d.ds.p.bf.entries) == 0 || d.ds.p.bf.entries[0].measured)
			})
			n := bfLen(tp)
			if fits && n != 1 || !fits && n != 0 {
				t.Fatalf("entries after measuring = %d (budget %d, estimate %d)", n, bfProcBudget, est)
			}
			tp.goBackTo("/a")
			if fits {
				if got := s.hit("/a"); got != 1 {
					t.Errorf("/a fetched %d times, want 1 (restored)", got)
				}
			} else if got := notRestored(tp); got != `"cache-limit"` {
				t.Errorf("notRestoredReasons = %s, want cache-limit", got)
			}
		})
	}
}

// TestBFCacheMeasureOffLoop: the heap walk of a cached document runs off
// the event loop (input and rendering are not held up for it), a restore
// waits for a walk in progress before the runtime runs script again, and
// an eviction during a walk waits for it too.
func TestBFCacheMeasureOffLoop(t *testing.T) {
	oldBudget, oldWait, oldHook := bfProcBudget, bfMeasureWait, bfWalkHook
	bfMeasureWait = 10 * time.Millisecond
	release := make(chan struct{})
	walking := make(chan struct{}, 4)
	bfWalkHook = func() {
		walking <- struct{}{}
		<-release
	}
	t.Cleanup(func() { bfProcBudget, bfMeasureWait, bfWalkHook = oldBudget, oldWait, oldHook })
	garbage := `<script>for (var i = 0; i < 60000; i++) { var o = {a: i, b: [i, i, i, i, i, i, i, i]}; }</script>`
	s := newBFServer(t, bfPages(garbage))
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	var est int64
	tp.do(func(d *Doc) {
		if r, ok := d.ds.win.(interface{ Runtime() *js.Runtime }); ok {
			est = r.Runtime().MemoryUsage()
		}
	})
	bfProcBudget = bfProcBytes.Load() + est/2
	tp.load(s.URL + "/b")
	select {
	case <-walking:
	case <-time.After(testTimeout):
		t.Fatal("no measurement started")
	}
	// the walk is in progress (blocked): the loop still runs tasks
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		tp.do(func(d *Doc) {
			if len(d.ds.p.bf.entries) != 1 || d.ds.p.bf.entries[0].walk == nil {
				t.Errorf("entries %d, walk in progress %v", len(d.ds.p.bf.entries), len(d.ds.p.bf.entries) == 1 && d.ds.p.bf.entries[0].walk != nil)
			}
		})
		if d := time.Since(t0); d > 250*time.Millisecond {
			t.Errorf("a task took %v during the walk", d)
		}
	}
	// Back during the walk: the restore waits for it, then the document
	// runs script normally
	go func() { time.Sleep(100 * time.Millisecond); close(release) }()
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 1 {
		t.Errorf("/a fetched %d times, want 1 (restored)", got)
	}
	if got := evalJS(tp, `1 + 1`); got != `2` {
		t.Errorf("script after the restore: %s", got)
	}
	// an eviction during a walk waits for it
	release2 := make(chan struct{})
	bfWalkHook = func() {
		walking <- struct{}{}
		<-release2
	}
	tp.Eval(`for (var i = 0; i < 60000; i++) { var o = {a: i, b: [i, i, i, i, i, i, i, i]}; }`)
	tp.idle()
	tp.load(s.URL + "/c")
	select {
	case <-walking:
	case <-time.After(testTimeout):
		t.Fatal("no second measurement started")
	}
	tp.do(func(d *Doc) {
		p := d.ds.p
		if len(p.bf.entries) != 1 {
			t.Fatalf("entries = %d", len(p.bf.entries))
		}
		be := p.bf.entries[0]
		go func() { time.Sleep(50 * time.Millisecond); close(release2) }()
		p.bfFlush("cache-flushed")
		if be.walk != nil {
			t.Error("evicted with a walk in progress")
		}
	})
}
