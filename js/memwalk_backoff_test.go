package js

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// buildLargeGraph creates a Runtime holding roughly targetMB MiB of
// reachable JS objects (in a global array named `keep`) and returns the
// Runtime along with its measured live size and the duration of one full
// reachability walk.
func buildLargeGraph(t *testing.T, objects int) (rt *Runtime, measured int64, walkDur time.Duration) {
	t.Helper()
	rt = New()
	rt.SetMemoryLimit(0) // setup without triggering walks
	rt.SetTimeLimit(60 * time.Second)
	_, err := rt.RunScript("setup.js", `var keep = [];
		for (var i = 0; i < `+strconv.Itoa(objects)+`; i++) {
			keep.push({i: i, s: "item-" + i, a: [i, i + 1]});
		}
		keep.length`)
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	t0 := time.Now()
	measured = rt.MeasureMemory()
	walkDur = time.Since(t0)
	return rt, measured, walkDur
}

// Synthetic workload: a large live JS object graph (hundreds of MB) where
// the process heap exceeds the JS memory limit (foreign heap / GC headroom)
// and scripts keep allocating short-lived objects. Walker CPU share must
// stay bounded and the benign workload must not be terminated.
func TestMemWalkHugeHeapChurnCPUShare(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~250 MB graph")
	}
	rt, live, oneWalk := buildLargeGraph(t, 450000)
	t.Logf("setup: live=%d MiB, single full walk=%v", live>>20, oneWalk)
	if oneWalk < 15*walkSlice {
		t.Skipf("walk too fast here (%v) to measure CPU share", oneWalk)
	}

	// Foreign ballast keeps heapObjectBytes() well above rt.memLimit even
	// after GC, just like DOM/images/other tabs or gcboost headroom.
	ballast := make([][]byte, 64)
	for i := range ballast {
		ballast[i] = make([]byte, 4<<20) // 256 MiB
	}
	defer runtime.KeepAlive(ballast)

	limit := live + 96<<20
	rt.SetMemoryLimit(limit)
	rt.SetTimeLimit(60 * time.Second)

	walksBefore := rt.mem.walks
	start := time.Now()
	var walkCPUSum time.Duration
	lastWalks := walksBefore
	// Run ~6 seconds of allocating tasks (simulating a long busy page task
	// that churns hundreds of MB of short-lived objects).
	iters := 0
	for time.Since(start) < 6*time.Second {
		_, err := rt.RunScript("churn.js", `
			var sum = 0;
			for (var i = 0; i < 40000; i++) {
				var o = {a: i, b: "tmp-" + i, c: [i, i + 1]};
				sum += o.c[0];
			}
			sum`)
		if err != nil {
			t.Fatalf("benign churn terminated at iter %d: %v", iters, err)
		}
		if rt.mem.walks > lastWalks {
			walkCPUSum += time.Duration(rt.mem.walks-lastWalks) * rt.mem.lastDur
			lastWalks = rt.mem.walks
		}
		iters++
	}
	wall := time.Since(start)

	if rt.mem.pw != nil {
		walkCPUSum += rt.mem.pwCPU
	}
	walksDone := rt.mem.walks - walksBefore
	share := float64(walkCPUSum) / float64(wall)
	t.Logf("churn: %d iters in %v, walks=%d, walkCPU=%v (%.1f%% of wall), pending=%v, pwCPU=%v",
		iters, wall.Round(time.Millisecond), walksDone, walkCPUSum.Round(time.Millisecond),
		share*100, rt.mem.pw != nil, rt.mem.pwCPU.Round(time.Millisecond))

	// With the 5% CPU cap and exponential backoff on a steady graph, walker
	// CPU must be a small share of wall time. The ballast counts as growth
	// of the process's marked live heap, which may finish one walk at once
	// (on a slow machine or under -race that walk alone can exceed the
	// share): allow one full walk on top of 12% of the wall time, and
	// check that the walks did not repeat (19 walks before backoff).
	if budget := oneWalk*5/4 + wall*12/100; walkCPUSum > budget {
		t.Errorf("walker CPU %v exceeds one walk + 12%% of wall (%v; wall=%v, walks=%d)",
			walkCPUSum, budget, wall, walksDone)
	}
	if walksDone > 2 {
		t.Errorf("%d full walks during steady churn (want <= 2)", walksDone)
	}
}

// When a Runtime is already over its memory limit, repeated allocating
// tasks must still be stopped, but the walker must back off exponentially
// and reuse the last over-limit result instead of re-walking the entire
// heap on every task.
func TestMemWalkOverLimitBackoffAndReuse(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~220 MB graph")
	}
	rt, live, oneWalk := buildLargeGraph(t, 400000)
	t.Logf("setup: live=%d MiB, single full walk=%v", live>>20, oneWalk)
	if oneWalk < 15*walkSlice {
		t.Skipf("walk too fast here (%v)", oneWalk)
	}

	// Set the limit below the already-retained graph so the Runtime is over
	// its limit.
	limit := live - 32<<20
	if limit < 64<<20 {
		limit = 64 << 20
	}
	rt.SetMemoryLimit(limit)
	rt.SetTimeLimit(30 * time.Second)

	// First task allocates until the limit is discovered and terminates it.
	t0 := time.Now()
	_, err := rt.RunScript("over1.js", `var tmp = []; for (var i = 0; i < 2000000; i++) tmp.push({a: i, s: "x" + i})`)
	firstStop := time.Since(t0)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("first over-limit task: want memory termination, got %v", err)
	}
	t.Logf("first over-limit stop in %v (walks=%d, lastDur=%v)", firstStop.Round(time.Millisecond), rt.mem.walks, rt.mem.lastDur)

	// Now simulate repeated subsequent tasks (timers, event handlers) on
	// the same still-over-limit page. Each must still be stopped, but
	// backoff + decision reuse must prevent walking the graph over and over.
	walksBefore := rt.mem.walks
	burstStart := time.Now()
	var walkCPUSum time.Duration
	lastWalks := walksBefore
	const tasks = 20
	for i := 0; i < tasks; i++ {
		_, err := rt.RunScript("over_next.js", `var tmp = []; for (var j = 0; j < 2000000; j++) tmp.push({a: j, s: "y" + j})`)
		if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
			t.Fatalf("task %d: want memory termination, got %v", i, err)
		}
		if rt.mem.walks > lastWalks {
			walkCPUSum += time.Duration(rt.mem.walks-lastWalks) * rt.mem.lastDur
			lastWalks = rt.mem.walks
		}
	}
	burstWall := time.Since(burstStart)
	if rt.mem.pw != nil {
		walkCPUSum += rt.mem.pwCPU
	}
	walksInBurst := rt.mem.walks - walksBefore
	t.Logf("burst of %d over-limit tasks: wall=%v, walks=%d, walkCPU=%v",
		tasks, burstWall.Round(time.Millisecond), walksInBurst, walkCPUSum.Round(time.Millisecond))

	if walksInBurst > 2 {
		t.Errorf("%d full walks during %d over-limit tasks in %v (want <= 2 via backoff/reuse)",
			walksInBurst, tasks, burstWall)
	}
	if burstWall > 3*oneWalk+2*time.Second {
		t.Errorf("burst of %d over-limit tasks took %v (too slow: re-walking instead of reusing decision)",
			tasks, burstWall)
	}

	// Recovery: once the page drops its graph and GC reclaims it, normal
	// scripts succeed again.
	if _, err := rt.RunScript("free.js", `keep = null`); err != nil {
		t.Fatalf("cleanup script failed: %v", err)
	}
	runtime.GC()
	runtime.GC()
	if _, err := rt.RunScript("after_free.js", `var s = 0; for (var i = 0; i < 50000; i++) s += ({x: i}).x; s`); err != nil {
		t.Fatalf("script after freeing graph failed: %v", err)
	}
}

// Incremental walk CPU must be capped per second (time-sliced), not
// consuming 33%+ of the thread while walking a huge heap.
func TestMemWalkCPUCapTimeSlice(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~250 MB graph")
	}
	rt, live, oneWalk := buildLargeGraph(t, 450000)
	t.Logf("setup: live=%d MiB, single full walk=%v", live>>20, oneWalk)
	if oneWalk < 100*time.Millisecond {
		t.Skipf("walk too fast here (%v) to verify per-second CPU cap", oneWalk)
	}

	ballast := make([][]byte, 64)
	for i := range ballast {
		ballast[i] = make([]byte, 4<<20) // 256 MiB
	}
	defer runtime.KeepAlive(ballast)

	rt.SetMemoryLimit(live + live/4)
	if heapObjectBytes() <= rt.memLimit {
		t.Skip("process heap under limit")
	}

	start := time.Now()
	if !rt.memCheck(0) {
		t.Fatal("memCheck failed under limit")
	}
	if rt.mem.pw == nil {
		t.Fatal("expected incremental walk to be pending")
	}
	for i := 0; rt.mem.pw != nil; i++ {
		if !rt.memCheck(0) {
			t.Fatal("memCheck failed under limit")
		}
		if i > 100000 {
			t.Fatal("incremental walk never finished")
		}
		time.Sleep(2 * time.Millisecond)
	}
	wall := time.Since(start)
	cpu := rt.mem.lastDur
	share := float64(cpu) / float64(wall)
	t.Logf("incremental walk: cpu=%v, wall=%v, share=%.1f%%",
		cpu.Round(time.Millisecond), wall.Round(time.Millisecond), share*100)

	// At 50 ms/s (5% CPU cap), a ~250ms walk must be spread over several
	// seconds so its share stays <= 10% (before: ~33%).
	if share > 0.12 {
		t.Errorf("incremental walk CPU share %.1f%% exceeds 12%% (cpu=%v, wall=%v)",
			share*100, cpu, wall)
	}
}

// A runaway page starting from an already-large graph (even after steady
// churn has engaged backoff) must still be stopped promptly and within
// bounded memory.
func TestMemWalkRunawayStoppedFromLargeHeap(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~180 MB graph")
	}
	rt, live, oneWalk := buildLargeGraph(t, 320000)
	t.Logf("setup: live=%d MiB, single full walk=%v", live>>20, oneWalk)

	ballast := make([][]byte, 48)
	for i := range ballast {
		ballast[i] = make([]byte, 4<<20) // 192 MiB
	}
	defer runtime.KeepAlive(ballast)

	limit := live + 80<<20
	rt.SetMemoryLimit(limit)
	rt.SetTimeLimit(30 * time.Second)

	// Run a brief churning phase first so normal steady-state accounting
	// and backoff are active.
	for i := 0; i < 6; i++ {
		if _, err := rt.RunScript("steady.js", `var s = 0; for (var j = 0; j < 20000; j++) s += ({a: j, s: "k" + j}).a; s`); err != nil {
			t.Fatalf("steady phase iter %d failed: %v", i, err)
		}
	}

	// Now turn runaway: retain objects in a tight loop.
	start := time.Now()
	_, err := rt.RunScript("bomb.js", `for (;;) keep.push({x: keep.length, s: "bomb-" + keep.length, a: [1, 2, 3]})`)
	stopDur := time.Since(start)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("runaway bomb: want memory termination, got %v", err)
	}
	final := rt.MeasureMemory()
	t.Logf("runaway stopped in %v: live=%d MiB (limit=%d MiB)",
		stopDur.Round(time.Millisecond), final>>20, limit>>20)
	if stopDur > 10*time.Second {
		t.Errorf("runaway bomb took too long to stop: %v", stopDur)
	}
	if final > 2*limit+64<<20 {
		t.Errorf("runaway bomb grew to %d MiB (limit %d MiB)", final>>20, limit>>20)
	}
}

// Normal pages (small heaps under the limit, and fresh small-limit
// runaway scripts) remain unaffected.
func TestMemWalkNormalPageUnaffected(t *testing.T) {
	runtime.GC()
	h := heapObjectBytes()
	rt := New()
	rt.SetMemoryLimit(h + 512<<20)
	rt.SetTimeLimit(30 * time.Second)
	start := time.Now()
	if _, err := rt.RunScript("normal.js", `
		var keep = [];
		for (var i = 0; i < 20000; i++) keep.push({i: i, s: "n" + i});
		var t = 0;
		for (var i = 0; i < 200000; i++) t += ({a: i}).a;
		t`); err != nil {
		t.Fatalf("normal page failed: %v", err)
	}
	normalDur := time.Since(start)
	if rt.mem.walks != 0 {
		t.Errorf("normal page did %d walks while heap was under limit", rt.mem.walks)
	}

	bomb := New()
	bomb.SetMemoryLimit(48 << 20)
	bomb.SetTimeLimit(30 * time.Second)
	bStart := time.Now()
	_, err := bomb.RunScript("bomb.js", `var a = []; for (;;) a.push({x: a.length, s: "b" + a.length, a: [1, 2, 3]})`)
	bDur := time.Since(bStart)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("small bomb: want memory termination, got %v", err)
	}
	t.Logf("normal page: %v (0 walks); small 48 MiB bomb stopped in %v", normalDur.Round(time.Millisecond), bDur.Round(time.Millisecond))
}

// Deterministic verification of exponential backoff progression, cap,
// decision reuse during backoff, and recovery via post-backoff re-walk
// even when foreign heap keeps heapObjectBytes() above the limit.
func TestMemWalkExponentialBackoffDoubles(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	oldNow := memNow
	memNow = func() time.Time { return now }
	t.Cleanup(func() { memNow = oldNow })

	ballast := make([]byte, 32<<20) // keeps process heap > 4 MiB even after keep = null
	defer runtime.KeepAlive(ballast)

	rt := New()
	rt.SetMemoryLimit(0)
	if _, err := rt.RunScript("setup.js", `var keep = []; for (var i = 0; i < 40000; i++) keep.push({i: i, s: "x" + i}); keep.length`); err != nil {
		t.Fatal(err)
	}
	rt.SetMemoryLimit(4 << 20)

	runCheckToDone := func() bool {
		for i := 0; i < 10000; i++ {
			if next := rt.mem.pwNext; now.Before(next) {
				now = next // the CPU cap defers the walk (slow machine, -race)
			}
			ok := rt.memCheck(0)
			if rt.mem.pw == nil {
				return ok
			}
			now = now.Add(walkCPUWindow)
		}
		t.Fatal("walk did not finish")
		return false
	}

	// First check walks and discovers the Runtime is over its 4 MiB limit.
	w0 := rt.mem.walks
	if runCheckToDone() {
		t.Fatal("expected over-limit failure")
	}
	if rt.mem.walks != w0+1 {
		t.Fatalf("walks=%d, want %d", rt.mem.walks, w0+1)
	}
	if !rt.mem.overLimit {
		t.Fatal("overLimit not set")
	}
	b1 := rt.mem.backoff
	if b1 < walkBackoffMin {
		t.Fatalf("initial backoff %v < %v", b1, walkBackoffMin)
	}

	// Inside the backoff window: memCheck must reuse the over-limit
	// decision in O(1) without starting a walk.
	reused0 := rt.mem.reused
	now = now.Add(b1 / 2)
	for i := 0; i < 5; i++ {
		if rt.memCheck(0) {
			t.Fatalf("reuse #%d returned true while over limit", i)
		}
	}
	if rt.mem.walks != w0+1 {
		t.Fatalf("started %d walks during backoff window", rt.mem.walks-(w0+1))
	}
	if rt.mem.reused != reused0+5 {
		t.Fatalf("reused=%d, want %d", rt.mem.reused, reused0+5)
	}

	// Advance past nextWalk repeatedly and confirm exponential doubling up
	// to walkBackoffMax.
	prev := b1
	hitCap := false
	for step := 0; step < 12; step++ {
		now = rt.mem.nextWalk.Add(time.Millisecond)
		wBefore := rt.mem.walks
		if runCheckToDone() {
			t.Fatalf("step %d: expected still over limit", step)
		}
		if rt.mem.walks != wBefore+1 {
			t.Fatalf("step %d: expected exactly 1 re-walk after backoff expiry, got %d", step, rt.mem.walks-wBefore)
		}
		cur := rt.mem.backoff
		if prev < walkBackoffMax && cur < min(2*prev, walkBackoffMax) {
			t.Fatalf("step %d: backoff did not double: prev=%v cur=%v", step, prev, cur)
		}
		if cur > walkBackoffMax {
			t.Fatalf("step %d: backoff %v exceeded cap %v", step, cur, walkBackoffMax)
		}
		if cur == walkBackoffMax {
			hitCap = true
			break
		}
		prev = cur
	}
	if !hitCap {
		t.Fatalf("backoff never reached walkBackoffMax (%v); last=%v", walkBackoffMax, rt.mem.backoff)
	}

	// Recovery with foreign heap still above the limit: free keep, advance
	// past nextWalk, and verify the post-backoff re-walk clears overLimit
	// and backoff.
	if _, err := rt.RunScript("free.js", `keep = null`); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	now = rt.mem.nextWalk.Add(time.Millisecond)
	if !runCheckToDone() {
		t.Fatal("expected recovery after dropping graph and re-walking")
	}
	if rt.mem.overLimit || rt.mem.backoff != 0 {
		t.Fatalf("after recovery: overLimit=%v backoff=%v, want false/0", rt.mem.overLimit, rt.mem.backoff)
	}
}

// If an already-over-limit Runtime begins a post-backoff re-check walk and
// keeps piling on allocations instead of freeing memory, it must stop
// immediately and extend the backoff.
func TestMemWalkOverLimitRewalkStopsPilingOn(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~120 MB graph")
	}
	now := time.Unix(1_700_000_000, 0)
	oldNow := memNow
	memNow = func() time.Time { return now }
	t.Cleanup(func() { memNow = oldNow })

	rt, live, oneWalk := buildLargeGraph(t, 220000)
	if oneWalk < 15*walkSlice {
		t.Skipf("walk too fast here (%v)", oneWalk)
	}
	limit := live - 16<<20
	rt.SetMemoryLimit(limit)

	// Simulate having already finished an over-limit walk whose backoff
	// just expired.
	rt.mem.overLimit = true
	rt.mem.walked = live
	rt.mem.live = live
	rt.mem.backoff = time.Second
	rt.mem.nextWalk = now
	// Ensure the re-check walk uses incremental walkSlice steps even on a
	// faster CPU where oneWalk is between 15*walkSlice and walkShort.
	rt.mem.lastDur = max(oneWalk, walkShort)

	// Start the post-backoff incremental re-check walk.
	if !rt.memCheck(0) {
		t.Fatal("expected incremental re-check walk to start")
	}
	if rt.mem.pw == nil {
		t.Fatal("expected pending incremental walk")
	}

	// Simulate the script piling on >= limit/4 new allocations while the
	// re-check walk is pending.
	rt.mem.alloc = rt.mem.pwBase + limit/4
	now = now.Add(time.Millisecond)
	if rt.memCheck(0) {
		t.Fatal("expected over-limit Runtime piling on allocations to be stopped")
	}
	if rt.mem.pw != nil {
		t.Fatal("expected pending walk to be dropped on over-limit pile-on")
	}
	if rt.mem.backoff < 2*time.Second {
		t.Fatalf("expected backoff to double from 1s, got %v", rt.mem.backoff)
	}
}

// Large steady heap under the limit: consecutive unchanged walks double
// backoff, reuse the under-limit decision during backoff, and break out
// immediately for a large upfront reservation that does not fit.
func TestMemWalkUnderLimitSteadyBackoffAndReservationBreakout(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~80 MB graph")
	}
	now := time.Unix(1_700_000_000, 0)
	oldNow := memNow
	memNow = func() time.Time { return now }
	t.Cleanup(func() { memNow = oldNow })

	rt, live, _ := buildLargeGraph(t, 160000) // > walkSmall (64 MiB)
	ballast := make([]byte, 96<<20)
	defer runtime.KeepAlive(ballast)

	limit := live + 32<<20
	rt.SetMemoryLimit(limit)
	if heapObjectBytes() <= limit {
		t.Skip("process heap under limit")
	}

	runWalk := func() bool {
		for i := 0; i < 10000; i++ {
			if next := rt.mem.pwNext; now.Before(next) {
				now = next // the CPU cap defers the walk (slow machine, -race)
			}
			ok := rt.memCheck(0)
			if rt.mem.pw == nil {
				return ok
			}
			now = now.Add(walkCPUWindow)
		}
		t.Fatal("walk did not finish")
		return false
	}

	// Walk 1 measures the same live size as MeasureMemory -> flat -> backoff starts.
	if !runWalk() {
		t.Fatal("walk 1 failed under limit")
	}
	b1 := rt.mem.backoff
	if b1 < walkBackoffMin {
		t.Fatalf("walk 1 backoff %v < %v", b1, walkBackoffMin)
	}

	// Inside backoff: memCheck(0) reuses the under-limit decision without walking.
	w1 := rt.mem.walks
	reused0 := rt.mem.reused
	now = now.Add(b1 / 2)
	if !rt.memCheck(0) {
		t.Fatal("reused under-limit check failed")
	}
	if rt.mem.walks != w1 || rt.mem.reused != reused0+1 {
		t.Fatalf("expected reuse without walk: walks=%d (want %d), reused=%d (want %d)",
			rt.mem.walks, w1, rt.mem.reused, reused0+1)
	}

	// After backoff expires: Walk 2 is still flat -> backoff doubles.
	now = rt.mem.nextWalk.Add(time.Millisecond)
	if !runWalk() {
		t.Fatal("walk 2 failed under limit")
	}
	b2 := rt.mem.backoff
	if b2 < 2*b1 {
		t.Fatalf("steady under-limit backoff did not double: b1=%v b2=%v", b1, b2)
	}

	// Inside the doubled backoff: a large upfront reservation that exceeds
	// the limit must break out of backoff immediately and be refused.
	now = now.Add(b2 / 4)
	w2 := rt.mem.walks
	if rt.memCheck(48 << 20) {
		t.Fatal("oversized reservation succeeded during under-limit backoff")
	}
	if rt.mem.walks <= w2 {
		t.Fatal("oversized reservation did not break out of backoff to walk")
	}
}

// Even when under-limit exponential backoff is actively engaged, a
// runaway script that starts retaining objects must break out of backoff
// and be stopped for memory.
func TestMemWalkRunawayBreaksOutOfActiveBackoff(t *testing.T) {
	if testing.Short() {
		t.Skip("builds ~80 MB graph")
	}
	rt, live, _ := buildLargeGraph(t, 160000)
	ballast := make([]byte, 96<<20)
	defer runtime.KeepAlive(ballast)

	limit := live + 48<<20
	rt.SetMemoryLimit(limit)
	rt.SetTimeLimit(30 * time.Second)

	// Put the Runtime into a long active under-limit backoff window.
	now := time.Now()
	rt.mem.backoff = 30 * time.Second
	rt.mem.nextWalk = now.Add(30 * time.Second)

	start := time.Now()
	_, err := rt.RunScript("bomb.js", `for (;;) keep.push({x: keep.length, s: "b" + keep.length, a: [1, 2, 3]})`)
	dur := time.Since(start)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("runaway during active 30s backoff: want memory termination, got %v", err)
	}
	if dur > 10*time.Second {
		t.Fatalf("runaway did not break out of 30s backoff promptly: took %v", dur)
	}
	t.Logf("runaway broke out of 30s backoff and stopped in %v (live=%d MiB, limit=%d MiB)",
		dur.Round(time.Millisecond), rt.MeasureMemory()>>20, limit>>20)
}

// A small Runtime in an under-limit backoff (a slow machine, where even a
// small walk takes walkShort) next to a big foreign heap: the process-wide
// live-heap and heap-spike signals lag by a GC cycle of the foreign heap,
// so a bomb must break out on its own charges and stop near the limit.
func TestMemWalkSmallRuntimeBackoffForeignHeapBomb(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates ~200 MB of foreign heap")
	}
	ballast := make([][]byte, 0, 48)
	for i := 0; i < 48; i++ {
		ballast = append(ballast, make([]byte, 4<<20))
	}
	defer runtime.KeepAlive(ballast)
	rt := New()
	limit := int64(64 << 20)
	rt.SetMemoryLimit(limit)
	rt.SetTimeLimit(30 * time.Second)
	if _, err := rt.RunScript("keep.js", `var keep = []; for (var i = 0; i < 100000; i++) keep.push({i: i})`); err != nil {
		t.Fatal(err)
	}
	rt.MeasureMemory()
	// the state a flat walk on a slow machine leaves: a long backoff
	now := time.Now()
	rt.mem.overLimit = false
	rt.mem.backoff = 30 * time.Second
	rt.mem.nextWalk = now.Add(30 * time.Second)
	rt.mem.lastWalkHeap = heapObjectBytes()
	rt.mem.lastWalkLive = liveHeapBytes()

	_, err := rt.RunScript("bomb.js", `var a = []; for (;;) a.push({x: a.length, s: "y" + a.length, arr: [1, 2, 3]})`)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("bomb: want termination for memory, got %v", err)
	}
	if u := rt.MeasureMemory(); u > 2*limit {
		t.Errorf("bomb stopped at %d MiB during backoff, limit %d MiB", u>>20, limit>>20)
	}
}

// Deterministic version of TestMemWalkSmallRuntimeBackoffForeignHeapBomb:
// explicitly sets lastDur >= walkShort so the test always exercises the
// slow/loaded-machine path (even on an idle fast CPU) where fastSmall is
// inactive and a big foreign heap delays Go GC.
func TestMemWalkSmallRuntimeSlowWalkBackoffForeignHeapBomb(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates ~200 MB of foreign heap")
	}
	ballast := make([][]byte, 0, 48)
	for i := 0; i < 48; i++ {
		ballast = append(ballast, make([]byte, 4<<20))
	}
	defer runtime.KeepAlive(ballast)
	rt := New()
	limit := int64(64 << 20)
	rt.SetMemoryLimit(limit)
	rt.SetTimeLimit(30 * time.Second)
	if _, err := rt.RunScript("keep.js", `var keep = []; for (var i = 0; i < 100000; i++) keep.push({i: i})`); err != nil {
		t.Fatal(err)
	}
	rt.MeasureMemory()
	now := time.Now()
	rt.mem.overLimit = false
	rt.mem.backoff = 30 * time.Second
	rt.mem.nextWalk = now.Add(30 * time.Second)
	rt.mem.lastDur = 2 * walkShort
	rt.mem.lastWalkHeap = heapObjectBytes()
	rt.mem.lastWalkLive = liveHeapBytes()

	_, err := rt.RunScript("bomb.js", `var a = []; for (;;) a.push({x: a.length, s: "y" + a.length, arr: [1, 2, 3]})`)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("bomb: want termination for memory, got %v", err)
	}
	if u := rt.MeasureMemory(); u > 2*limit {
		t.Errorf("bomb stopped at %d MiB during slow-walk backoff, limit %d MiB", u>>20, limit>>20)
	}
}
