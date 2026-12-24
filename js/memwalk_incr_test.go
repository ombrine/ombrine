package js

import (
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// Tight loops that throw and catch must still stop at the time limit, in
// every shape the catch can take.
func TestTimeLimitStopsThrowCatchLoops(t *testing.T) {
	cases := map[string]string{
		"throw-catch":    `for (;;) { try { throw 1 } catch (e) {} }`,
		"throw-error":    `for (;;) { try { throw new Error("x") } catch {} }`,
		"native-error":   `for (;;) { try { null.x } catch (e) {} }`,
		"finally":        `for (;;) { try { try { throw 1 } finally {} } catch (e) {} }`,
		"recursive":      `function f() { try { f() } catch (e) { f() } } f()`,
		"catch-rethrow":  `for (;;) { try { try { throw 1 } catch (e) { throw e } } catch (e) {} }`,
		"promise-reject": `for (;;) { try { Promise.reject(1).catch(function () {}) ; throw 1 } catch (e) {} }`,
		"microtask-loop": `(function f() { Promise.reject(1).catch(function () { try { throw 2 } catch (e) {} f() }) })()`,
		"async-loop":     `(async function f() { for (;;) { try { await Promise.reject(1) } catch (e) {} } })()`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			rt := New()
			rt.SetTimeLimit(300 * time.Millisecond)
			rt.SetMemoryLimit(256 << 20)
			start := time.Now()
			_, err := rt.RunScript(name+".js", src)
			if err == nil {
				err = rt.RunJobsErr() // (microtask loops)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Fatalf("stopped only after %v", d)
			}
			if !isInterrupted(err) {
				t.Fatalf("want termination, got %v", err)
			}
		})
	}
}

// A big process heap that is not this Runtime's (layout, images, other
// tabs) must not make it walk its graph again and again; an allocation
// bomb in it must still be stopped.
func TestMemForeignHeapNoWalksBombStopped(t *testing.T) {
	ballast := make([][]byte, 0, 64)
	for i := 0; i < 48; i++ {
		ballast = append(ballast, make([]byte, 4<<20)) // ~192 MB of foreign heap
	}
	rt := New()
	rt.SetMemoryLimit(64 << 20)
	rt.SetTimeLimit(60 * time.Second)
	if _, err := rt.RunScript("keep.js", `var keep = []; for (var i = 0; i < 100000; i++) keep.push({i: i})`); err != nil {
		t.Fatal(err)
	}
	walks := rt.mem.walks
	// a benign script runs while the foreign heap keeps growing
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 24; i++ {
			ballast = append(ballast, make([]byte, 4<<20))
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if _, err := rt.RunScript("spin.js", `var t = 0; for (var i = 0; i < 3e7; i++) t += i & 3; t`); err != nil {
		t.Fatal(err)
	}
	<-done
	if n := rt.mem.walks - walks; n > 1 {
		t.Errorf("%d walks for foreign heap growth", n)
	}
	_, err := rt.RunScript("bomb.js", `var a = []; for (;;) a.push({x: a.length, s: "y" + a.length, arr: [1, 2, 3]})`)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("bomb: want termination for memory, got %v", err)
	}
	if u := rt.MeasureMemory(); u > 64<<20+64<<20 {
		t.Errorf("bomb stopped at %d MB, limit 64 MB", u>>20)
	}
	runtime.KeepAlive(ballast)
}

// The walk of a big Runtime is done in slices: each stops shortly after
// its deadline, and the slices add up to the same figure as a full walk.
func TestMemWalkIncremental(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rt := New()
	if _, err := rt.RunScript("keep.js", `var keep = []; for (var i = 0; i < 600000; i++) keep.push({i: i, s: "k" + i, a: [i]})`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	full := rt.MeasureMemory()
	fullDur := time.Since(start)
	t.Logf("full walk: %d MB in %v", full>>20, fullDur)
	if fullDur < 20*walkSlice {
		t.Skipf("walk too fast here (%v) to show slicing", fullDur)
	}
	w := newMemWalker(rt)
	var durs []time.Duration
	var n int64
	for {
		s := time.Now()
		got, done, ok := w.run(s.Add(walkSlice))
		durs = append(durs, time.Since(s))
		if !ok {
			t.Fatal("walk aborted")
		}
		if done {
			n = got
			break
		}
		if len(durs) > 100000 {
			t.Fatal("walk never finished")
		}
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	med := durs[len(durs)/2]
	t.Logf("%d slices, median %v, longest %v, measured %d MB", len(durs), med, durs[len(durs)-1], n>>20)
	if len(durs) < 5 {
		t.Errorf("walk of %v done in %d slices", fullDur, len(durs))
	}
	if med > 4*walkSlice {
		t.Errorf("median slice %v (slice budget %v)", med, walkSlice)
	}
	if d := n - full; d > full/20 || d < -full/20 {
		t.Errorf("incremental %d vs full %d", n, full)
	}

	// through memCheck: a limit the Runtime is under, below the process
	// heap so that the walk cannot be skipped; the first check leaves a
	// walk pending, and the Runtime passes once it completes
	rt.SetMemoryLimit(full + full/4)
	if heapObjectBytes() <= rt.memLimit {
		t.Skip("process heap too small next to the runtime")
	}
	if !rt.memCheck(0) {
		t.Fatal("memCheck failed under the limit")
	}
	if rt.mem.pw == nil && heapObjectBytes() > rt.memLimit {
		t.Error("no walk pending after one slice of a big runtime")
	}
	for i := 0; rt.mem.pw != nil; i++ {
		if !rt.memCheck(0) {
			t.Fatal("memCheck failed under the limit")
		}
		if i > 100000 {
			t.Fatal("walk never finished")
		}
		time.Sleep(walkSlice) // (slices are spaced: see pwNext)
	}
}

// Large buffers are charged up front (reservations): a script keeping
// them must still be stopped near its limit, and one that drops them must
// not be.
func TestMemReservationBomb(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(128 << 20)
	rt.SetTimeLimit(60 * time.Second)
	if _, err := rt.RunScript("churn.js", `for (var i = 0; i < 200; i++) { var b = new ArrayBuffer(16 << 20); new Uint8Array(b)[0] = 1 }`); err != nil {
		t.Fatalf("dropped buffers: %v", err)
	}
	_, err := rt.RunScript("bomb.js", `var keep = []; for (;;) keep.push(new ArrayBuffer(16 << 20))`)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("buffer bomb: want termination for memory, got %v", err)
	}
	if u := rt.MeasureMemory(); u > 128<<20+32<<20 {
		t.Errorf("buffer bomb stopped at %d MB, limit 128 MB", u>>20)
	}
}
