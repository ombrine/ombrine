package gctune

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The flag follows quiet/busy transitions, once per change, and the
// policy stands down when the kernel refuses.
func TestTHPFollowsQuiet(t *testing.T) {
	calls, ok := fakeTHP(t)
	thpManaged.Store(false)

	thpQuiet(true) // not managed: nothing
	if len(*calls) != 0 {
		t.Fatalf("flag changed while not managed: %v", *calls)
	}
	thpManaged.Store(true)
	thpQuiet(false) // already on
	thpQuiet(true)
	thpQuiet(true)
	thpQuiet(false)
	thpQuiet(false)
	thpQuiet(true)
	if want := []bool{true, false, true}; !slices.Equal(*calls, want) {
		t.Fatalf("calls %v, want %v", *calls, want)
	}
	if m, off, n := THPState(); !m || !off || n != 3 {
		t.Fatalf("state managed=%v off=%v toggles=%d, want true true 3", m, off, n)
	}
	// busy again, then the kernel refuses the next change
	thpQuiet(false)
	*ok = false
	thpQuiet(true)
	if m, off, _ := THPState(); m || off {
		t.Fatalf("after a refused change: managed=%v off=%v, want false false", m, off)
	}
	n := len(*calls)
	thpQuiet(false)
	thpQuiet(true)
	if len(*calls) != n {
		t.Fatalf("flag changed after the policy stood down")
	}
}

// The quiet state starts only thpQuietAfter after the last activity and
// ends with the next one.
func TestTHPQuietAfterDelay(t *testing.T) {
	calls, _ := fakeTHP(t)
	thpBusy()
	now := time.Now()
	thpIdle(now.Add(thpQuietAfter - time.Second))
	if _, off, _ := THPState(); off {
		t.Fatal("huge pages off before the delay")
	}
	thpIdle(now.Add(thpQuietAfter + time.Second))
	thpIdle(now.Add(thpQuietAfter + 2*time.Second))
	if _, off, _ := THPState(); !off {
		t.Fatal("huge pages still on after the delay")
	}
	thpBusy() // input, a navigation or allocation
	if _, off, _ := THPState(); off {
		t.Fatal("huge pages still off after activity")
	}
	thpIdle(time.Now().Add(time.Second))
	if _, off, _ := THPState(); off {
		t.Fatal("huge pages off one second after activity")
	}
	if want := []bool{true, false}; !slices.Equal(*calls, want) {
		t.Fatalf("flag changes %v, want %v", *calls, want)
	}
}

// fakeTHP replaces the prctl by a recorder for the test, with the policy
// active and every state cleared; *ok is what the fake kernel answers.
func fakeTHP(t *testing.T) (calls *[]bool, ok *bool) {
	savedSet, savedManaged, savedOff, savedN := thpSet, thpManaged.Load(), thpOff.Load(), thpToggles.Load()
	savedQuiet, savedShrunk := thpIsQuiet.Load(), thpShrunk.Load()
	savedBusy, savedHold := thpBusyAt.Load(), thpHold.Load()
	t.Cleanup(func() {
		thpBusyAt.Store(savedBusy)
		thpHold.Store(savedHold)
		thpSet = savedSet
		thpManaged.Store(savedManaged)
		thpOff.Store(savedOff)
		thpToggles.Store(savedN)
		thpIsQuiet.Store(savedQuiet)
		thpShrunk.Store(savedShrunk)
	})
	calls, ok = new([]bool), new(bool)
	*ok = true
	thpSet = func(off bool) bool { *calls = append(*calls, off); return *ok }
	thpManaged.Store(true)
	thpOff.Store(false)
	thpToggles.Store(0)
	thpIsQuiet.Store(false)
	thpShrunk.Store(false)
	thpHold.Store(0)
	return calls, ok
}

// In the shrunk state a page load or the user's input brings huge pages
// back for as long as it holds; other activity does not.
func TestTHPShrunkYieldsToUser(t *testing.T) {
	calls, _ := fakeTHP(t)
	const M = uint64(1) << 20
	thpHeap(300*M, 2000*M)
	if _, off, _ := THPState(); !off {
		t.Fatal("shrunk heap: huge pages still on")
	}
	thpBusy() // a background page allocates
	if _, off, _ := THPState(); !off {
		t.Fatal("shrunk heap: allocation brought huge pages back")
	}
	thpBusyFor(time.Hour) // input, or a navigation
	if _, off, _ := THPState(); off {
		t.Fatal("shrunk heap: huge pages off while the user is active")
	}
	thpHeap(300*M, 2000*M)  // (a tick: still held)
	thpBusyFor(time.Second) // (a shorter hold does not cut the longer one)
	if _, off, _ := THPState(); off {
		t.Fatal("shrunk heap: huge pages off during the hold")
	}
	thpHold.Store(time.Now().UnixNano() - 1) // the hold has run out
	thpHeap(300*M, 2000*M)                   // the next tick
	if _, off, _ := THPState(); !off {
		t.Fatal("shrunk heap: huge pages still on after the hold")
	}
	thpHeap(1500*M, 1500*M) // grown back
	if _, off, _ := THPState(); off {
		t.Fatal("huge pages off after the heap grew back")
	}
	if want := []bool{true, false, true, false}; !slices.Equal(*calls, want) {
		t.Fatalf("flag changes %v, want %v", *calls, want)
	}
}

// Huge pages also go off while the heap is far smaller than the memory
// it has returned (tabs closed), whether the process is quiet or not,
// and come back when the heap has grown into that space again.
func TestTHPShrunkHeap(t *testing.T) {
	calls, _ := fakeTHP(t)
	const M = uint64(1) << 20
	steps := []struct {
		heap, released uint64
		quiet          int // 1: goes quiet, -1: busy again, 0: no change
		off            bool
	}{
		{400 * M, 300 * M, 0, false},  // one tab after its load
		{1800 * M, 900 * M, 0, false}, // ten tabs
		{600 * M, 1100 * M, 0, false}, // some closed: under 2x
		{500 * M, 2500 * M, 0, true},  // most closed: shrunk
		{500 * M, 2500 * M, 1, true},  // and quiet
		{520 * M, 2500 * M, -1, true}, // busy again: still shrunk
		{900 * M, 2100 * M, 0, true},  // growing back: over 1.5x still
		{1500 * M, 1500 * M, 0, false},
		{1500 * M, 1500 * M, 1, true}, // quiet alone
		{1500 * M, 1500 * M, -1, false},
		{100 * M, 450 * M, 0, false}, // small heaps never count as shrunk
		{100 * M, 600 * M, 0, true},
		{100 * M, 380 * M, 0, false}, // under 3/4 of the minimum
	}
	for i, s := range steps {
		if s.quiet != 0 {
			thpQuiet(s.quiet > 0)
		}
		thpHeap(s.heap, s.released)
		if _, off, _ := THPState(); off != s.off {
			t.Fatalf("step %d (heap %d MB, released %d MB): off=%v, want %v", i, s.heap/M, s.released/M, off, s.off)
		}
	}
	if want := []bool{true, false, true, false, true, false}; !slices.Equal(*calls, want) {
		t.Fatalf("flag changes %v, want %v", *calls, want)
	}
}

// On a system with huge pages for all memory, the real flag is
// process-wide and visible in /proc/self/status.
func TestTHPFlagReal(t *testing.T) {
	if !thpAlways() {
		t.Skip("transparent huge pages are not 'always' here")
	}
	read := func() string {
		b, err := os.ReadFile("/proc/self/status")
		if err != nil {
			t.Skip(err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "THP_enabled:"); ok {
				return strings.TrimSpace(v)
			}
		}
		t.Skip("no THP_enabled line in /proc/self/status")
		return ""
	}
	before := read()
	if !prctlTHPDisable(true) {
		t.Skip("prctl(PR_SET_THP_DISABLE) refused")
	}
	off := read()
	if !prctlTHPDisable(before != "1") || read() != before {
		t.Errorf("flag not restored: %q, was %q", read(), before)
	}
	if off != "0" {
		t.Errorf("THP_enabled = %q with the flag set, want 0", off)
	}
}
