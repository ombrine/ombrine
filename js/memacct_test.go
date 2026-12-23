package js

import (
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMemMeasureBasics(t *testing.T) {
	rt := New()
	start := time.Now()
	base := rt.MeasureMemory()
	t.Logf("fresh runtime: %d KB (walk %v)", base>>10, time.Since(start))
	if base <= 0 || base > 16<<20 {
		t.Fatalf("fresh runtime measured %d bytes", base)
	}
	if _, err := rt.RunScript("a.js", `var keep = []; for (var i = 0; i < 100000; i++) keep.push({a: i, b: "s" + i});`); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	full := rt.MeasureMemory()
	t.Logf("with 100k objects: %d KB (walk %v)", full>>10, time.Since(start))
	if full-base < 100000*200 {
		t.Fatalf("100k objects only measured %d bytes", full-base)
	}
	if _, err := rt.RunScript("b.js", `keep = null`); err != nil {
		t.Fatal(err)
	}
	after := rt.MeasureMemory()
	if after > base+1<<20 {
		t.Fatalf("dropped objects still counted: %d vs base %d", after, base)
	}
	// a large string and substrings sharing it are counted once
	if _, err := rt.RunScript("c.js", `var big = "x".repeat(1 << 24); var parts = []; for (var i = 0; i < 20; i++) parts.push(big.slice(i));`); err != nil {
		t.Fatal(err)
	}
	withStr := rt.MeasureMemory()
	if withStr-after < 1<<24 || withStr-after > 3<<24 {
		t.Fatalf("16 MB string with 20 shared slices measured %d bytes", withStr-after)
	}
}

// One hostile runtime must not get a benign runtime running in parallel
// terminated.
func TestMemHostileDoesNotKillNeighbour(t *testing.T) {
	var wg sync.WaitGroup
	var hostileErr, benignErr error
	var benignResult string
	stop := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		rt := New()
		rt.SetMemoryLimit(256 << 20)
		rt.SetTimeLimit(60 * time.Second)
		_, hostileErr = rt.RunScript("hostile.js", `var a = []; for (;;) a.push({x: a.length, s: "y" + a.length, arr: [1, 2, 3]})`)
		close(stop)
	}()
	go func() {
		defer wg.Done()
		rt := New()
		rt.SetMemoryLimit(256 << 20)
		rt.SetTimeLimit(60 * time.Second)
		// keeps ~40 MB live and churns garbage until the hostile one is done
		if _, err := rt.RunScript("setup.js", `var keep = []; for (var i = 0; i < 200000; i++) keep.push({i: i, s: "k" + i});
			function step() { var t = 0; for (var i = 0; i < 20000; i++) { var o = {a: i, b: [i]}; t += o.b[0] } return t }`); err != nil {
			benignErr = err
			return
		}
		for {
			select {
			case <-stop:
				v, err := rt.RunScript("final.js", `keep.length + ":" + step()`)
				benignErr = err
				if err == nil {
					benignResult = v.StringValue()
				}
				return
			default:
			}
			if _, err := rt.RunScript("tick.js", `step()`); err != nil {
				benignErr = err
				close(make(chan struct{}))
				return
			}
		}
	}()
	wg.Wait()
	if !isInterrupted(hostileErr) || !strings.Contains(hostileErr.Error(), "memory") {
		t.Fatalf("hostile runtime: want termination for memory, got %v", hostileErr)
	}
	if benignErr != nil {
		t.Fatalf("benign runtime was hurt: %v", benignErr)
	}
	if benignResult != "200000:199990000" {
		t.Fatalf("benign result %q", benignResult)
	}
}

// Garbage must not count: millions of short-lived objects under a 256 MB
// limit are fine.
func TestMemChurnNotTerminated(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rt := New()
	rt.SetMemoryLimit(256 << 20)
	if reviewRace {
		rt.SetTimeLimit(600 * time.Second) // hang guard; ~10x slower under -race
	} else {
		rt.SetTimeLimit(120 * time.Second)
	}
	start := time.Now()
	v, err := rt.RunScript("churn.js", `var keep = []; for (var i = 0; i < 1e5; i++) keep.push({i: i});
		var n = 0; for (var i = 0; i < 1e7; i++) { var o = {a: i, b: "x", c: [i]}; n += o.c.length } n`)
	if err != nil {
		t.Fatalf("churn terminated: %v", err)
	}
	if v.Float() != 1e7 {
		t.Fatalf("result %v", v)
	}
	t.Logf("10M objects in %v, %d walks, last %v", time.Since(start), rt.mem.walks, rt.mem.lastDur)
}

// While the whole process heap is under a runtime's limit, memCheck skips
// the reflection walk (it could not find more); the limit still holds once
// the heap grows past it.
func TestMemCheckSkipsWalkUnderHeap(t *testing.T) {
	runtime.GC()
	h := heapObjectBytes()
	rt := New()
	rt.SetMemoryLimit(h + 512<<20)
	rt.SetTimeLimit(60 * time.Second)
	if _, err := rt.RunScript("keep.js", `var keep = []; for (var i = 0; i < 200000; i++) keep.push({i: i, s: "k" + i}); keep.length`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if !rt.memCheck(0) {
			t.Fatal("memCheck failed far under the limit")
		}
	}
	if rt.mem.walks != 0 {
		t.Errorf("%d walks while the heap was under the limit", rt.mem.walks)
	}
	if u := rt.MemoryUsage(); u <= 0 || u > heapObjectBytes()+1<<20 {
		t.Errorf("usage %d not bounded by the heap", u)
	}
	small := New()
	small.SetMemoryLimit(16 << 20)
	small.SetTimeLimit(60 * time.Second)
	_, err := small.RunScript("grow.js", `var a = []; for (;;) a.push({x: [1, 2, 3], s: "v" + a.length})`)
	if !IsInterrupted(err) {
		t.Fatalf("growth past a small limit: %v", err)
	}
}

// A long-running page holding a lot near its limit keeps working.
func TestMemLongRunningBenign(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(128 << 20)
	if _, err := rt.RunScript("setup.js", `var keep = []; for (var i = 0; i < 300000; i++) keep.push({i: i, s: "k" + i})`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := rt.RunScript("tick.js", `var s = ""; for (var j = 0; j < 20000; j++) { s = "v" + j; var tmp = [s, {s: s}] } s`); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
	}
}

func TestMemUnchargedGrowthCaught(t *testing.T) {
	// flattening ropes is not charged directly; the watcher catches it
	rt := New()
	rt.SetMemoryLimit(64 << 20)
	rt.SetTimeLimit(30 * time.Second)
	_, err := rt.RunScript("flat.js", `var a = []; for (var i = 0;; i++) { var s = "abcdefghijklmnop".repeat(50) + i; s.charCodeAt(3); a.push(s) }`)
	if !isInterrupted(err) {
		t.Fatalf("want termination, got %v", err)
	}
}

func TestMemMeasureGenerators(t *testing.T) {
	rt := New()
	base := rt.MeasureMemory()
	if _, err := rt.RunScript("g.js", `var a = []; function* g() { yield 1; yield 2 } for (var i = 0; i < 10000; i++) { var it = g(); it.next(); a.push(it) }`); err != nil {
		t.Fatal(err)
	}
	n := rt.MeasureMemory() - base
	t.Logf("10000 generators: %d bytes (%d each)", n, n/10000)
	if n < 10000*300 {
		t.Fatalf("generators undercounted: %d", n)
	}
}
